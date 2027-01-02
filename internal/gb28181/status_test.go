package gb28181

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

func TestSnapshotSourceAndTargetOrder(t *testing.T) {
	m := &Manager{dialogs: newDialogRegistry()}
	m.AddTarget("b", config.Platform{ID: "first", DeviceID: "d1"}, nil)
	m.AddTarget("a", config.Platform{ID: "second", DeviceID: "d2"}, nil)
	m.AddTarget("b", config.Platform{ID: "third", DeviceID: "d3"}, nil)
	if m.Snapshot().Running {
		t.Fatal("manager running before startup")
	}
	m.ctx = t.Context()
	reads := 0
	m.AddSourceStatus("b", func() status.Source {
		if !m.mu.TryLock() {
			t.Fatal("source reader called under manager lock")
		}
		m.mu.Unlock()
		reads++
		return status.Source{State: "streaming", Retries: 2, LostPackets: 3, LastFrameSeconds: 4, Overflows: 5}
	})
	for _, target := range m.targets {
		invite := &pendingInvite{id: inviteID{target: target, callID: "same-call", remoteTag: "remote"}, sequence: 42}
		entry := &dialogEntry{id: dialogID{inviteID: invite.id, localTag: "local"}, inviteCSeq: invite.sequence, acked: make(chan struct{})}
		if !m.dialogs.begin(invite) || !m.dialogs.finish(invite, entry) {
			t.Fatal("could not establish dialog")
		}
		if target.sourceID == "a" {
			continue // This invite is still waiting for ACK.
		}
		if err := m.dialogs.Ack(makeDialogRequest(sip.ACK, "same-call", "local", "remote", 42), target); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := m.Snapshot()
	if !snapshot.Running || reads != 1 || len(snapshot.Sources) != 2 {
		t.Fatalf("unexpected snapshot %+v, reader calls %d", snapshot, reads)
	}
	b, a := snapshot.Sources[0], snapshot.Sources[1]
	if b.ID != "b" || b.State != "streaming" || b.Retries != 2 || b.LostPackets != 3 || b.LastFrameSeconds != 4 || b.Overflows != 5 || b.Sessions != 2 {
		t.Fatalf("unexpected source status %+v", b)
	}
	if len(b.Targets) != 2 || b.Targets[0].ID != "first" || b.Targets[1].ID != "third" || b.Targets[0].Sessions != 1 || b.Targets[1].Sessions != 1 {
		t.Fatalf("unexpected target order or session counts %+v", b.Targets)
	}
	if a.ID != "a" || a.State != "idle" || a.LastFrameSeconds != -1 || a.Sessions != 0 || len(a.Targets) != 1 || a.Targets[0].ID != "second" {
		t.Fatalf("unexpected idle source %+v", a)
	}
	if _, err := m.dialogs.Close(makeDialogRequest(sip.BYE, "same-call", "local", "remote", 43), m.targets[0]); err != nil {
		t.Fatal(err)
	}
	if got := m.Snapshot().Sources[0]; got.Sessions != 1 || got.Targets[0].Sessions != 0 || got.Targets[1].Sessions != 1 {
		t.Fatalf("unexpected session counts after BYE %+v", got)
	}
	m.stopping = true
	if m.Snapshot().Running {
		t.Fatal("manager running during shutdown")
	}
}

func BenchmarkTargetSignaling(b *testing.B) {
	target := &targetState{}
	target.signaling.Store(&status.GBSignaling{Registrations: 1})
	b.Run("acknowledge", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			target.updateSignaling(func(s *status.GBSignaling) {
				s.Keepalives++
				s.LastKeepaliveUnix = time.Now().Unix()
			})
		}
	})
	b.Run("snapshot", func(b *testing.B) {
		now := time.Now()
		b.ReportAllocs()
		for b.Loop() {
			target.snapshot(now, 0)
		}
	})
}

func TestSnapshotJSON(t *testing.T) {
	m := &Manager{ctx: t.Context()}
	m.AddTarget("cam", config.Platform{ID: "gb", DeviceID: "d", Username: "private", Password: "fixture"}, nil)
	data, err := json.Marshal(m.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	policy := m.targets[0].playbackPolicy.Load()
	if policy.PlaybackRevision == 0 || policy.PlaybackRevision >= 1<<53 {
		t.Fatal("invalid revision for browser playback commands")
	}
	want := fmt.Sprintf(`{"running":true,"sources":[{"id":"cam","state":"idle","retries":0,"lost_packets":0,"last_frame_seconds":-1,"sessions":0,"overflows":0,"targets":[{"playback_revision":%d,"playback_paused_default":false,"playback_paused":false,"id":"gb","device_id":"d","state":"registering","expires_in":0,"sessions":0}]}]}`, policy.PlaybackRevision)
	if string(data) != want {
		t.Fatalf("unexpected status JSON %s", data)
	}
}

func TestSnapshotTracksPlaybackTimingPerSession(t *testing.T) {
	m := &Manager{ctx: t.Context(), dialogs: newDialogRegistry()}
	m.AddTarget("cam", config.Platform{ID: "gb", DeviceID: "d"}, nil)
	output := func() status.Target { return m.Snapshot().Sources[0].Targets[0] }
	add := func(tag string, start time.Time) *dialogEntry {
		id := dialogID{inviteID: inviteID{target: m.targets[0], callID: tag}}
		entry := &dialogEntry{id: id, confirmed: start, acked: make(chan struct{}), session: &outputSession{}}
		close(entry.acked)
		m.dialogs.entries[id] = entry
		return entry
	}
	now := time.Now()
	first := add("first", now.Add(-10*time.Second))
	if got := output(); got.FirstFrameWait < 10 || got.VideoGap != 0 {
		t.Fatalf("missing initial wait %+v", got)
	}
	first.session.recordVideo(first.confirmed.Add(725 * time.Millisecond))
	first.session.recordVideo(first.confirmed.Add(1260 * time.Millisecond))
	first.session.recordVideo(first.confirmed.Add(1300 * time.Millisecond))
	second := add("second", now.Add(-4*time.Second))
	if got := output(); got.MaxVideoGapMS != 535 || got.FirstVideoMS != 725 || got.VideoGap < 8 || got.FirstFrameWait < 4 {
		t.Fatalf("lost first-frame or gap timing across sessions %+v", got)
	}
	m.dialogs.remove(first, false)
	second.session.recordVideo(now)
	if got := output(); got.MaxVideoGapMS != 0 || got.FirstVideoMS != 4000 || got.VideoGap != 0 || got.FirstFrameWait != 0 {
		t.Fatalf("retired session affected active timing %+v", got)
	}
}

func TestSnapshotRegistrationExpiry(t *testing.T) {
	now := time.Now()
	target := &targetState{}
	target.registration.Store(&registrationStatus{expires: now.Add(time.Second)})
	if got := target.snapshot(now.Add(time.Millisecond), 0); got.State != "registered" || got.ExpiresIn != 1 {
		t.Fatalf("valid lease reported as expired %+v", got)
	}
	if got := target.snapshot(now.Add(time.Second), 0); got.State != "retrying" || got.ExpiresIn != 0 {
		t.Fatalf("expired lease reported as active %+v", got)
	}
	target.registration.Store(&registrationStatus{expires: now.Add(10 * time.Second), retrying: true})
	if got := target.snapshot(now, 0); got.State != "retrying" || got.ExpiresIn != 10 {
		t.Fatalf("retry lost the previous lease %+v", got)
	}
}

func TestSnapshotOutputRateTracksOnlyStableConfirmedDialogs(t *testing.T) {
	m := &Manager{ctx: t.Context(), dialogs: newDialogRegistry()}
	m.AddTarget("cam", config.Platform{ID: "gb", DeviceID: "d"}, nil)
	target := m.targets[0]
	now := time.Now()
	monitor := status.NewMonitor(now, 5, nil)
	invite := func(id string) *playbackCall {
		t.Helper()
		call := m.playbacks.begin(target, now)
		pending := &pendingInvite{id: inviteID{target: target, callID: id, remoteTag: "remote"}, sequence: 42}
		entry := &dialogEntry{id: dialogID{inviteID: pending.id, localTag: "local"}, inviteCSeq: 42,
			acked: make(chan struct{}), session: &outputSession{playback: call}}
		if !m.dialogs.begin(pending) || !m.dialogs.finish(pending, entry) {
			t.Fatal("unable to establish dialog")
		}
		return call
	}
	ack := func(id string) {
		t.Helper()
		if err := m.dialogs.Ack(makeDialogRequest(sip.ACK, id, "local", "remote", 42), target); err != nil {
			t.Fatal(err)
		}
	}
	video := func(call *playbackCall, frames int) {
		frame := media.PSFrame{Marker: true, Payload: make([]byte, 1000)}
		for i := range frames {
			call.sent(frame, now.Add(time.Duration(i)*40*time.Millisecond))
		}
	}
	check := func(sessions int, sampled bool, fps float64) {
		t.Helper()
		now = now.Add(time.Second)
		monitor.Record(now, m.Snapshot())
		output := monitor.Current().Sources[0].Targets[0]
		if output.Sessions != sessions || output.RateSampled != sampled || output.FPS != fps || output.Kbps != fps*8 {
			t.Fatalf("want %d sessions, sampled=%t, %.1f fps, got %+v", sessions, sampled, fps, output)
		}
	}
	first := invite("one")
	check(0, false, 0)
	ack("one")
	check(1, false, 0)
	check(1, false, 0)
	video(first, 8)
	check(1, false, 0) // Partial initial second, still waiting for a full interval.
	video(first, 25)
	check(1, true, 25)
	check(1, true, 0)
	second := invite("two")
	video(first, 25)
	check(1, true, 25) // A pending INVITE contributes no counters.
	ack("two")
	video(first, 25)
	video(second, 1)
	check(2, false, 0)
	ack("two") // A retransmission must not reset the stable set.
	video(first, 25)
	video(second, 25)
	check(2, true, 50)
	if _, err := m.dialogs.Close(makeDialogRequest(sip.BYE, "two", "local", "remote", 43), target); err != nil {
		t.Fatal(err)
	}
	third := invite("three")
	ack("three")
	video(first, 25)
	video(third, 10)
	check(2, false, 0) // The session count alone cannot detect replacement.
	video(first, 25)
	video(third, 25)
	check(2, true, 50)
}

func TestSnapshotDuringRegistration(t *testing.T) {
	p := startPlatform(t, 60)
	request := p.read(t).(*sip.Request)
	if got := p.manager.Snapshot().Sources[0].Targets[0]; got.State != "registering" || got.ExpiresIn != 0 {
		t.Fatalf("unexpected initial registration %+v", got)
	}
	p.send(t, sip.NewResponseFromRequest(request, 503, "Unavailable", nil))
	waitState := func(want string) status.Target {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for {
			target := p.manager.Snapshot().Sources[0].Targets[0]
			if target.State == want {
				return target
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected %s, got %+v", want, target)
			}
			time.Sleep(time.Millisecond)
		}
	}
	waitState("retrying")
	retry := p.read(t).(*sip.Request)
	response := sip.NewResponseFromRequest(retry, 200, "OK", nil)
	response.AppendHeader(sip.NewHeader("Expires", "30"))
	p.send(t, response)
	if got := waitState("registered"); got.ExpiresIn < 1 || got.ExpiresIn > 30 {
		t.Fatalf("expected granted lifetime, got %+v", got)
	}
	p.cancel()
	p.register(t)
	<-p.done
	if p.manager.Snapshot().Running {
		t.Fatal("stopped manager reported running")
	}
}
