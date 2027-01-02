//go:build !lite && !liteweb

package virtualsource

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func programWithLiveItems(t *testing.T) *Source {
	t.Helper()
	spec := config.VirtualSource{Clock: "resume", BackupFile: "card.png", Playlist: []config.VirtualItem{
		{Source: "main", DurationMS: 1500}, {Source: "alert", DurationMS: 600},
	}}
	s := New(config.Source{ID: "test", VirtualSource: &spec}, 1, media.NewFanout(8), nil)
	p, err := s.program(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s.setProgram(p)
	s.state.Store(streaming)
	return s
}

func testProgramOperator(id string) ProgramOperator {
	return ProgramOperator{Credential: sha256.Sum256([]byte(id))}
}

func checkControl(t *testing.T, source *Source, cmd ProgramCommand, want error) ProgramResult {
	t.Helper()
	result, err := source.Command(cmd)
	if !errors.Is(err, want) {
		t.Fatalf("%s: got %v, want %v", cmd.Action, err, want)
	}
	return result
}

func TestProgramLeaseContentionAndLifecycle(t *testing.T) {
	source := programWithLiveItems(t)
	initial := source.Snapshot().VirtualProgram.ControlRevision
	owner, other := testProgramOperator("edit-a"), testProgramOperator("edit-b")
	checkControl(t, source, ProgramCommand{Action: "lock", Operator: owner}, ErrProgramConflict)
	checkControl(t, source, ProgramCommand{Action: "lock", ControlRevision: initial}, ErrProgramCommand)
	issued := checkControl(t, source, ProgramCommand{Action: "lock", ControlRevision: initial, Operator: owner}, nil)
	if issued.LeaseToken == "" || issued.ControlLock == nil || !issued.ControlLock.Owned || issued.ControlRevision == initial || source.Starts() != 0 || source.output.Active() {
		t.Fatal("idle channel failed to grant an isolated lease")
	}
	owner.LeaseToken = issued.LeaseToken
	copyOfOwner := other
	copyOfOwner.LeaseToken = owner.LeaseToken
	checkControl(t, source, ProgramCommand{Action: "renew_lock", ControlRevision: issued.ControlRevision, Operator: copyOfOwner}, ErrProgramLeaseLost)
	checkControl(t, source, ProgramCommand{Action: "restart", ControlRevision: issued.ControlRevision, Operator: testProgramOperator("edit-a")}, ErrProgramLocked)
	_, spectator := source.ProgramStatus(other)
	_, owned := source.ProgramStatus(owner)
	if owned.ControlLock == nil || !owned.ControlLock.Owned || spectator.ControlLock == nil || spectator.ControlLock.Owned || owned.ControlLock.ExpiresAt != issued.ControlLock.ExpiresAt {
		t.Fatal("status changed deadline or showed ownership without the token")
	}
	// Move the deadline deterministically to exercise renewal and expiry
	// without a timing dependency on the test machine or two-minute waits.
	source.control.mu.Lock()
	source.control.access.until = time.Now().Add(20 * time.Second)
	source.control.mu.Unlock()
	renewed := checkControl(t, source, ProgramCommand{Action: "renew_lock", ControlRevision: issued.ControlRevision, Operator: owner}, nil)
	if renewed.ControlRevision != issued.ControlRevision || renewed.LeaseToken != "" || renewed.ControlLock == nil || renewed.ControlLock.RemainingMS < 110000 {
		t.Fatal("renewal changed control revision, reissued token or failed to extend lease")
	}
	checkControl(t, source, ProgramCommand{Action: "takeover", ControlRevision: initial, Operator: other}, ErrProgramConflict)
	newOwner := checkControl(t, source, ProgramCommand{Action: "takeover", ControlRevision: renewed.ControlRevision, Operator: other}, nil)
	if newOwner.LeaseToken == "" || newOwner.LeaseToken == owner.LeaseToken || newOwner.ControlRevision == renewed.ControlRevision {
		t.Fatal("takeover failed to replace the lease")
	}
	other.LeaseToken = newOwner.LeaseToken
	checkControl(t, source, ProgramCommand{Action: "unlock", ControlRevision: newOwner.ControlRevision, Operator: owner}, ErrProgramLeaseLost)
	replacement := programWithLiveItems(t)
	checkControl(t, replacement, ProgramCommand{Action: "restart", Operator: other}, ErrProgramLeaseLost)
	source.control.mu.Lock()
	source.control.access.until = time.Now().Add(-time.Millisecond)
	source.control.mu.Unlock()
	_, expired := source.ProgramStatus(other)
	if expired.ControlLock != nil || expired.ControlRevision == newOwner.ControlRevision {
		t.Fatal("status did not expire the lease and its revision")
	}
	checkControl(t, source, ProgramCommand{Action: "restart", Operator: other}, ErrProgramLeaseLost)
	owner.LeaseToken = ""
	last := checkControl(t, source, ProgramCommand{Action: "lock", ControlRevision: expired.ControlRevision, Operator: owner}, nil)
	owner.LeaseToken = last.LeaseToken
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := source.Run(ctx); err != context.Canceled {
		t.Fatal(err)
	}
	_, closed := source.ProgramStatus(owner)
	if closed.ControlLock != nil || closed.ControlRevision != "" {
		t.Fatal("stopped source retained a controller")
	}
}

func TestProgramLeaseCommandRaces(t *testing.T) {
	source := programWithLiveItems(t)
	compete := func(first, second ProgramCommand) (ProgramResult, int) {
		t.Helper()
		var results [2]ProgramResult
		var errs [2]error
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, command := range []ProgramCommand{first, second} {
			wg.Go(func() {
				<-start
				results[i], errs[i] = source.Command(command)
			})
		}
		close(start)
		wg.Wait()
		winner := 0
		if errs[0] != nil {
			winner = 1
		}
		if errs[winner] != nil || !errors.Is(errs[1-winner], ErrProgramConflict) && !errors.Is(errs[1-winner], ErrProgramLocked) {
			t.Fatalf("expected exactly one winner and one conflict: %v", errs)
		}
		return results[winner], winner
	}
	initial := source.Snapshot().VirtualProgram.ControlRevision
	operators := []ProgramOperator{testProgramOperator("edit-a"), testProgramOperator("edit-b")}
	granted, winner := compete(ProgramCommand{Action: "lock", ControlRevision: initial, Operator: operators[0]},
		ProgramCommand{Action: "lock", ControlRevision: initial, Operator: operators[1]})
	owner, challenger := operators[winner], operators[1-winner]
	owner.LeaseToken = granted.LeaseToken
	checkControl(t, source, ProgramCommand{Action: "backup", Takeover: true, ControlRevision: granted.ControlRevision, Operator: challenger}, ErrProgramUnavailable)
	_, state := source.ProgramStatus(owner)
	if state.ControlRevision != granted.ControlRevision || state.ControlLock == nil || !state.ControlLock.Owned {
		t.Fatal("unavailable emergency command stole the lock")
	}
	sub, ok := source.output.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	moved, _ := compete(ProgramCommand{Action: "jump", ItemIndex: 2, ControlRevision: granted.ControlRevision, Operator: owner},
		ProgramCommand{Action: "restart", ControlRevision: granted.ControlRevision, Operator: owner})
	if !moved.Pending || moved.ControlRevision == granted.ControlRevision {
		t.Fatal("operator command did not publish a new revision")
	}
	inserted := checkControl(t, source, ProgramCommand{Action: "insert", ItemIndex: 2, ControlRevision: moved.ControlRevision, Operator: owner}, nil)
	first := source.beginPlayback()
	source.finishInsertion(&first)
	_, complete := source.ProgramStatus(owner)
	if complete.Inserting || complete.ControlRevision == inserted.ControlRevision {
		t.Fatal("automatic end did not invalidate the previous insertion revision")
	}
	again := checkControl(t, source, ProgramCommand{Action: "insert", ItemIndex: 2, ControlRevision: complete.ControlRevision, Operator: owner}, nil)
	checkControl(t, source, ProgramCommand{Action: "cancel_insert", ControlRevision: inserted.ControlRevision, Operator: owner}, ErrProgramConflict)
	_, current := source.ProgramStatus(owner)
	if !current.Inserting || current.ControlRevision != again.ControlRevision || current.ControlLock == nil || !current.ControlLock.Owned {
		t.Fatal("stale cancel changed the new insertion or lease")
	}
	emergency := checkControl(t, source, ProgramCommand{Action: "backup", Takeover: true, ControlRevision: again.ControlRevision, Operator: challenger}, nil)
	if !emergency.Backup || emergency.Inserting || emergency.LeaseToken == "" || emergency.ControlLock == nil || !emergency.ControlLock.Owned {
		t.Fatal("emergency command did not acquire control and alter playback atomically")
	}
	checkControl(t, source, ProgramCommand{Action: "restore", ControlRevision: emergency.ControlRevision, Operator: owner}, ErrProgramLeaseLost)
	challenger.LeaseToken = emergency.LeaseToken
	restored := checkControl(t, source, ProgramCommand{Action: "restore", ControlRevision: emergency.ControlRevision, Operator: challenger}, nil)
	if restored.Backup || !restored.Pending {
		t.Fatal("owner could not restore the playlist")
	}
	released := checkControl(t, source, ProgramCommand{Action: "unlock", ControlRevision: restored.ControlRevision, Operator: challenger}, nil)
	if released.ControlLock != nil || !released.Pending || released.ControlRevision == restored.ControlRevision {
		t.Fatal("unlock changed media intent or left a stale control revision")
	}
}

func TestProgramLeaseKeepsDecodingAndWorker(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "nullsrc=s=80x48:r=10:d=5,geq=lum=40+2*N:cb=128:cr=128",
		"-c:v", "libx264", "-threads", "1", "-g", "10", "-crf", "12", "-bf", "2", filepath.Join(directory, "moving.mp4"))
	liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "color=c=yellow:s=80x48",
		"-frames:v", "1", "-threads", "1", filepath.Join(directory, "card.png"))
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		Playlist: []config.VirtualItem{{File: "moving.mp4", DurationMS: 4900}}, BackupFile: "card.png",
		Clock: "resume", Width: 80, Height: 48, FPS: 10, BitrateKbps: 210,
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	var data bytes.Buffer
	var previous time.Time
	var pts int64 = -1
	var uninterrupted, total time.Duration
	take := func(count int, boundary bool) {
		t.Helper()
		for i := 0; i < count; {
			unit := nextProgramVideo(t, ctx, sub)
			if boundary && i == 0 && !unit.Discontinuity {
				continue
			}
			if unit.PTS90k <= pts || unit.PTS90k != unit.DTS90k || unit.Discontinuity != (boundary && i == 0) || unit.Discontinuity && !unit.DecodableKeyframe() {
				t.Fatal("unexpected time or keyframe at transport boundary")
			}
			if !previous.IsZero() {
				gap := unit.Received.Sub(previous)
				total = max(gap, total)
				if !unit.Discontinuity {
					uninterrupted = max(gap, uninterrupted)
				}
			}
			pts, previous = unit.PTS90k, unit.Received
			data.Write(unit.AnnexB())
			i++
		}
	}
	take(3, true)
	pid, starts := source.PID(), source.Starts()
	owner, challenger := testProgramOperator("editor-a"), testProgramOperator("editor-b")
	granted := checkControl(t, source, ProgramCommand{Action: "lock", ControlRevision: source.Snapshot().VirtualProgram.ControlRevision, Operator: owner}, nil)
	owner.LeaseToken = granted.LeaseToken
	take(3, false)
	checkControl(t, source, ProgramCommand{Action: "restart", ControlRevision: granted.ControlRevision, Operator: challenger}, ErrProgramLocked)
	checkControl(t, source, ProgramCommand{Action: "renew_lock", ControlRevision: granted.ControlRevision, Operator: owner}, nil)
	take(4, false)
	if pid == 0 || source.PID() != pid || source.Starts() != starts || uninterrupted > 350*time.Millisecond {
		t.Fatalf("lease churn restarted or stalled the encoder, longest interval %s", uninterrupted)
	}
	emergency := checkControl(t, source, ProgramCommand{Action: "backup", ControlRevision: granted.ControlRevision, Operator: challenger, Takeover: true}, nil)
	challenger.LeaseToken = emergency.LeaseToken
	take(3, true)
	checkControl(t, source, ProgramCommand{Action: "restore", ControlRevision: emergency.ControlRevision, Operator: owner}, ErrProgramLeaseLost)
	restored := checkControl(t, source, ProgramCommand{Action: "restore", ControlRevision: emergency.ControlRevision, Operator: challenger}, nil)
	take(4, true)
	reset := checkControl(t, source, ProgramCommand{Action: "restart", ControlRevision: restored.ControlRevision, Operator: challenger}, nil)
	if reset.ControlLock == nil || !reset.ControlLock.Owned || reset.LeaseToken != "" {
		t.Fatal("media restart replaced or removed the lease")
	}
	take(3, true)
	if total > time.Second || source.Snapshot().Retries != 0 {
		t.Fatalf("long transition or retry: %s", total)
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
	pictures := decodeProgram(t, ff, &data, 80, 48, 20)
	for i := 0; i < 10; i++ {
		if got, want := int(pictures[i][0]), 40+2*i; got < want-1 || got > want+1 {
			t.Fatalf("original frame %d stopped or advanced unexpectedly: %d want %d", i, got, want)
		}
	}
	for i := 10; i < 13; i++ {
		if pictures[i][0] < 180 {
			t.Fatalf("missing emergency image at frame %d", i)
		}
	}
	if pictures[13][0] < pictures[9][0] || pictures[16][0] <= pictures[13][0] || pixelDistance(pictures[17], pictures[0]) > 1 {
		t.Fatal("main program did not resume at the held cursor or restart from its first picture")
	}
	t.Logf("20 decoded frames, lock/renewal/conflict max interval %s, including transitions %s", uninterrupted, total)
}
