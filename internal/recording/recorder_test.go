//go:build !lite && !liteweb

package recording

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"streambridge/internal/media"
)

func TestEventCapturesPreAndPostAndReleasesSubscriber(t *testing.T) {
	// Keep the 120 ms post-roll independent of host scheduling and disk latency.
	synctest.Test(t, testEventExtension)
}

func testEventExtension(t *testing.T) {
	dir := t.TempDir()
	input := media.NewFanout(64)
	r, err := Start(context.Background(), input, Config{
		Directory: dir, PreEventDuration: 5 * time.Second, EventPostDuration: 120 * time.Millisecond,
		RingBytes: 1 << 20, MaxBytes: 8 << 20, MaxFiles: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	waitUnits(t, input, true)

	publishVideo(input, 0, true, time.Now())
	publishVideo(input, 3600, false, time.Now())
	waitFor(t, func() bool { return r.Stats().RingBytes > 0 })
	if err := r.Trigger(); err != nil {
		t.Fatal(err)
	}
	for i := int64(2); i < 5; i++ {
		time.Sleep(20 * time.Millisecond)
		publishVideo(input, i*3600, false, time.Now())
	}
	if err := r.Trigger(); err != nil {
		t.Fatal(err)
	}
	for i := int64(5); i < 9; i++ {
		time.Sleep(20 * time.Millisecond)
		publishVideo(input, i*3600, false, time.Now())
	}
	// At 140 ms the original deadline has passed. The second trigger at
	// 60 ms must keep this same event open until exactly 180 ms.
	synctest.Wait()
	if r.Stats().EventFiles != 0 {
		t.Fatal("event closed before the extended deadline")
	}
	time.Sleep(40 * time.Millisecond)
	synctest.Wait()
	if r.Stats().EventFiles != 1 {
		t.Fatalf("event not finalized at the extended deadline: %+v", r.Stats())
	}

	files := recordingFiles(t, dir)
	if len(files) != 1 {
		t.Fatalf("event files = %d, want 1", len(files))
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if count := bytes.Count(data, []byte{0, 0, 1, 0xe0}); count != 9 {
		t.Fatalf("event PS has %d video PES packets, want all 9 pre-roll and post-roll packets", count)
	}
	info, err := os.Stat(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("recording permissions = %o, want 600", info.Mode().Perm())
	}
	r.Close()
	waitUnits(t, input, false)
}

// Hold the consumer until both triggers and a frame at the exclusive end
// of the extended window have queued. This reproduces a stalled writer
// without relying on filesystem latency or host scheduler timing.
func TestBackloggedEventUsesArrivalOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		lock, err := acquireDirectoryLock(dir)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		input := media.NewFanout(64)
		sub, ok := input.SubscribeUnits(ctx)
		if !ok {
			t.Fatal("subscribe")
		}
		r := &Recorder{ctx: ctx, cancel: cancel, done: make(chan struct{}), triggers: make(chan time.Time, 16),
			errors: make(chan error, 16), input: input, lock: lock,
			cfg: Config{Directory: dir, PreEventDuration: time.Second, EventPostDuration: 100 * time.Millisecond,
				RingBytes: 1 << 20, MaxBytes: 8 << 20, MaxFiles: 8}}
		publishVideo(input, 0, true, time.Now())
		for i := 1; i <= 10; i++ {
			time.Sleep(20 * time.Millisecond)
			if i == 1 || i == 4 {
				if err := r.Trigger(); err != nil {
					t.Fatal(err)
				}
			}
			publishVideo(input, int64(i)*1800, false, time.Now())
		}
		go r.run(sub)
		defer r.Close()
		synctest.Wait()
		if stats := r.Stats(); stats.EventFiles != 1 || stats.ErrorCount != 0 {
			t.Fatalf("after draining backlog: %+v", stats)
		}
		files := recordingFiles(t, dir)
		if len(files) != 1 {
			t.Fatalf("got %d recordings", len(files))
		}
		data, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		// Capture 0..160 ms. The frames at 180 and 200 ms are outside.
		if count := bytes.Count(data, []byte{0, 0, 1, 0xe0}); count != 9 {
			t.Fatalf("got %d video PES packets, want 9", count)
		}
	})
}

func TestTriggerAfterRenditionFlushRejectsOldPreRoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		input := media.NewFanout(8)
		r, err := Start(t.Context(), input, Config{
			Directory: dir, PreEventDuration: time.Second, EventPostDuration: 100 * time.Millisecond,
			RingBytes: 1 << 20, MaxBytes: 4 << 20, MaxFiles: 4,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		waitUnits(t, input, true)
		publishVideo(input, 0, true, time.Now())
		synctest.Wait()
		if r.Stats().RingBytes == 0 {
			t.Fatal("initial keyframe did not enter pre-roll")
		}
		input.Flush()
		if err := r.Trigger(); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if stats := r.Stats(); stats.RingBytes != 0 || stats.EventFiles != 0 || stats.BytesOnDisk != 0 {
			t.Fatalf("flushed pre-roll used before a new keyframe: %+v", stats)
		}
		time.Sleep(20 * time.Millisecond)
		const newNAL = "\x65\x90\x92\x94"
		input.PublishUnit(media.AccessUnit{Codec: media.CodecH264, PTS90k: 1800, DTS90k: 1800, Random: true, Received: time.Now(),
			NALUs: [][]byte{{0x67, 0x42, 0x00, 0x1e}, {0x68, 0xce, 0x06}, []byte(newNAL)}})
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		if stats := r.Stats(); stats.EventFiles != 1 || stats.FailedEvents != 0 || stats.ErrorCount != 0 {
			t.Fatalf("new rendition event did not complete cleanly: %+v", stats)
		}
		files := recordingFiles(t, dir)
		if len(files) != 1 {
			t.Fatalf("got %d recordings, want 1", len(files))
		}
		data, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(data, []byte(newNAL)) || bytes.Contains(data, []byte{0x65, 0x88, 0x84}) {
			t.Fatal("event did not contain exclusively the new rendition")
		}
	})
}

func TestRebindDuringSegmentFinalizationDropsSupersededKeyframe(t *testing.T) {
	testBlockedSegmentFinalization(t, false)
}

func TestKeyframeExpiresDuringSegmentFinalization(t *testing.T) {
	testBlockedSegmentFinalization(t, true)
}

func testBlockedSegmentFinalization(t *testing.T, expire bool) {
	limits := media.Limits{QueueSize: 8}
	if expire {
		limits.MaxAge = 250 * time.Millisecond
	}
	input := media.NewLimitedFanout(limits)
	sub, ok := input.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	r := &Recorder{input: input, cfg: Config{
		Directory: t.TempDir(), SegmentDuration: time.Minute, MaxBytes: 4 << 20, MaxFiles: 4,
		EventPostDuration: time.Second, RingBytes: 1 << 20,
	}}
	state, err := newRunState(r)
	if err != nil {
		t.Fatal(err)
	}
	defer state.close()
	push := func() {
		frame := <-sub.C
		state.push(sub, frame, time.Now())
		frame.Release()
	}
	publishVideo(input, 0, true, time.Now())
	push()
	if state.loopFile == nil {
		t.Fatal("first segment did not start")
	}
	first := state.loopFile.final
	input.Flush()
	epoch := input.KeyframeEpoch()
	at := time.Now()
	publishVideo(input, 9000, true, at)
	// Hold the worker inside finishLoop after Rename, before countFinished.
	// A second flush or expiry must invalidate a frame already held by push.
	func() {
		done := make(chan struct{})
		r.statsMu.Lock()
		go func() {
			defer close(done)
			push()
		}()
		defer func() {
			r.statsMu.Unlock()
			<-done
		}()
		waitFor(t, func() bool {
			_, err := os.Stat(first)
			return err == nil
		})
		if expire {
			time.Sleep(time.Until(at.Add(limits.MaxAge)))
		} else {
			input.Flush()
		}
	}()
	if state.loopFile != nil || r.Stats().RingBytes != 0 {
		t.Fatal("superseded rendition started a segment or entered pre-roll")
	}
	if expire {
		if sub.QueueStats().ExpiredFrames != 1 || r.Stats().QueueOverflows != 1 || input.KeyframeEpoch() != epoch+1 {
			t.Fatalf("missing queue recovery: %+v %+v", sub.QueueStats(), r.Stats())
		}
		publishVideo(input, 13500, false, time.Now())
		push()
		if state.loopFile != nil || r.Stats().RingBytes != 0 || !state.recovering {
			t.Fatal("predicted frame admitted before a fresh keyframe")
		}
	}
	publishVideo(input, 18000, true, time.Now())
	push()
	if state.recovering || state.loopFile == nil || r.Stats().RingBytes == 0 || r.Stats().LoopSegments != 1 {
		t.Fatalf("latest rendition did not resume: %+v", r.Stats())
	}
}

func TestLoopRotationEvictsOldestAtFileQuotaAndCloseFinalizes(t *testing.T) {
	dir := t.TempDir()
	input := media.NewFanout(64)
	r, err := Start(context.Background(), input, Config{
		Directory: dir, SegmentDuration: 50 * time.Millisecond, MaxBytes: 8 << 20, MaxFiles: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitUnits(t, input, true)
	publishVideo(input, 0, true, time.Now())
	time.Sleep(70 * time.Millisecond)
	publishVideo(input, 3600, true, time.Now())
	waitFor(t, func() bool { return r.Stats().LoopSegments == 1 })
	publishVideo(input, 7200, false, time.Now())
	r.Close()
	waitUnits(t, input, false)

	files := recordingFiles(t, dir)
	if len(files) != 1 {
		t.Fatalf("files remaining at max_files=1: %d", len(files))
	}
	if got := r.Stats().LoopSegments; got != 2 {
		t.Fatalf("completed loop segments = %d, want 2", got)
	}
	info, err := os.Stat(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() == 0 {
		t.Fatal("finalized loop segment is empty")
	}
}

func TestH265AndG711RemainInEventPS(t *testing.T) {
	dir := t.TempDir()
	input := media.NewFanout(64)
	input.SetAudioFormat(media.CodecG711A, 8000, 1)
	r, err := Start(context.Background(), input, Config{
		Directory: dir, EventPostDuration: 90 * time.Millisecond, PreEventDuration: time.Second,
		RingBytes: 1 << 20, MaxBytes: 8 << 20, MaxFiles: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitUnits(t, input, true)
	publishH265(input, 0, time.Now())
	publishAudio(input, 800, time.Now())
	publishH265(input, 3600, time.Now())
	time.Sleep(30 * time.Millisecond)
	if err := r.Trigger(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond)
	waitFor(t, func() bool { return r.Stats().EventFiles == 1 })
	files := recordingFiles(t, dir)
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte{0, 0, 1, 0xe0}) {
		t.Fatal("H.265 video PES missing")
	}
	if !bytes.Contains(data, []byte{0, 0, 1, 0xc0}) {
		t.Fatal("G.711 audio PES missing")
	}
	r.Close()
}

func TestRecorderExpiredAudioKeepsPredictiveVideo(t *testing.T) {
	input := media.NewLimitedFanout(media.Limits{QueueSize: 8, MaxAge: time.Second})
	input.SetAudioFormat(media.CodecG711A, 8000, 1)
	r, err := Start(t.Context(), input, Config{
		Directory: t.TempDir(), EventPostDuration: time.Second, PreEventDuration: time.Second,
		RingBytes: 1 << 20, MaxBytes: 8 << 20, MaxFiles: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	waitUnits(t, input, true)
	publishVideo(input, 0, true, time.Now())
	waitFor(t, func() bool { return r.Stats().RingBytes > 0 })
	before, keyRequests := r.Stats().RingBytes, input.KeyframeEpoch()
	publishAudio(input, 1800, time.Now().Add(-2*time.Second))
	waitFor(t, func() bool { return input.AUQueueStats().ExpiredFrames == 1 })
	publishVideo(input, 3600, false, time.Now())
	waitFor(t, func() bool { return r.Stats().RingBytes > before })
	if input.KeyframeEpoch() != keyRequests || r.Stats().QueueOverflows != 0 || input.AUQueueStats().RecoveryEvents != 0 {
		t.Fatalf("expired audio broke recording continuity: %+v", input.AUQueueStats())
	}
}

func TestRingByteBoundAndOversizedUnitReport(t *testing.T) {
	r := &Recorder{cfg: Config{EventPostDuration: time.Second, RingBytes: 10}}
	s := &runState{recorder: r}
	s.appendRing(chunk{at: time.Now(), keyframe: true, data: []byte("123456")})
	s.appendRing(chunk{at: time.Now(), data: []byte("abcdef")})
	if s.ringBytes > 10 {
		t.Fatalf("ring used %d bytes, bound is 10", s.ringBytes)
	}
	s.appendRing(chunk{at: time.Now(), keyframe: true, data: []byte("01234567890")})
	if s.ringBytes != 0 || r.Stats().RingOverflows != 1 {
		t.Fatalf("oversize handling: ring=%d stats=%+v", s.ringBytes, r.Stats())
	}
}

func TestDirectoryLockAndCrashPartialRecovery(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "recordings")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	partial := filepath.Join(dir, "loop-crashed.ps.partial")
	if err := os.WriteFile(partial, []byte("incomplete"), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := Start(context.Background(), media.NewFanout(8), Config{Directory: dir, SegmentDuration: time.Second, MaxBytes: 1 << 20, MaxFiles: 4})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(partial); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale partial still exists: %v", err)
	}
	_, err = Start(context.Background(), media.NewFanout(8), Config{Directory: dir, SegmentDuration: time.Second, MaxBytes: 1 << 20, MaxFiles: 4})
	if err == nil {
		t.Fatal("second recorder acquired a live directory")
	}
	first.Close()
	second, err := Start(context.Background(), media.NewFanout(8), Config{Directory: dir, SegmentDuration: time.Second, MaxBytes: 1 << 20, MaxFiles: 4})
	if err != nil {
		t.Fatalf("restart after close failed: %v", err)
	}
	second.Close()
}

func TestRecorderRejectsInvalidAndUnsafeDirectory(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, err := Start(context.Background(), media.NewFanout(8), Config{Directory: link, SegmentDuration: time.Second, MaxBytes: 1 << 20, MaxFiles: 4})
	if err == nil {
		t.Fatal("accepted symlink recording directory")
	}
}

func publishVideo(input *media.Fanout, pts int64, key bool, at time.Time) {
	unit := media.AccessUnit{Codec: media.CodecH264, PTS90k: pts, DTS90k: pts, Random: key, Received: at}
	if key {
		unit.NALUs = [][]byte{{0x67, 0x42, 0x00, 0x1e}, {0x68, 0xce, 0x06}, {0x65, 0x88, 0x84}}
	} else {
		unit.NALUs = [][]byte{{0x41, 0x9a, 0x20}}
	}
	input.PublishUnit(unit)
}

func publishH265(input *media.Fanout, pts int64, at time.Time) {
	input.PublishUnit(media.AccessUnit{Codec: media.CodecH265, PTS90k: pts, DTS90k: pts, Random: true, Received: at,
		NALUs: [][]byte{{0x40, 0x01}, {0x42, 0x01}, {0x44, 0x01}, {0x26, 0x01}}})
}

func publishAudio(input *media.Fanout, pts int64, at time.Time) {
	input.PublishUnit(media.AccessUnit{Codec: media.CodecG711A, PTS90k: pts, DTS90k: pts, Received: at, Payload: bytes.Repeat([]byte{0xd5}, 160)})
}

func waitUnits(t *testing.T, input *media.Fanout, active bool) {
	t.Helper()
	waitFor(t, func() bool { return input.UnitsActive() == active })
}

func waitFor(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for recording state")
}

func recordingFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".ps" {
			files = append(files, filepath.Join(dir, entry.Name()))
		}
	}
	return files
}
