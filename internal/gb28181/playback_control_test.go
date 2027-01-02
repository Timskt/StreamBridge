package gb28181

import (
	"bytes"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

func playbackSelection(target status.Target) PlaybackTarget {
	return PlaybackTarget{ID: target.ID, DeviceID: target.DeviceID, Revision: target.PlaybackRevision}
}

func setTestPlayback(t *testing.T, m *Manager, action string, index int) PlaybackTargetState {
	t.Helper()
	source := m.Snapshot().Sources[0]
	selected := playbackSelection(source.Targets[index])
	result, err := m.SetPlayback(PlaybackCommand{Source: source.ID, Action: action, Targets: []PlaybackTarget{selected}})
	if err != nil || len(result) != 1 || result[0].GBPlaybackPolicy != m.Snapshot().Sources[0].Targets[index].GBPlaybackPolicy {
		t.Fatalf("%s did not publish the selected policy: %v", action, err)
	}
	return result[0]
}

func TestGBPlaybackValidatesWholeBatch(t *testing.T) {
	m := NewLocalManager(nil)
	m.ready = true
	for _, target := range []config.Platform{
		{ID: "primary", DeviceID: "a"}, {ID: "primary", DeviceID: "b", PlaybackPaused: true},
		{ID: "conflict", DeviceID: "c", Server: "one:5060"}, {ID: "conflict", DeviceID: "c", Server: "two:5060"},
	} {
		m.AddTarget("cam#detail", target, nil)
	}
	m.AddTarget("cam", config.Platform{ID: "primary", DeviceID: "a"}, nil)
	original := m.Snapshot().Sources
	a, b, ambiguous := playbackSelection(original[0].Targets[0]), playbackSelection(original[0].Targets[1]), playbackSelection(original[0].Targets[2])
	missing := b
	missing.Revision = 0
	for _, tc := range []struct {
		targets []PlaybackTarget
		err     error
	}{
		{nil, ErrPlaybackCommand},
		{make([]PlaybackTarget, 65), ErrPlaybackCommand},
		{[]PlaybackTarget{a, a}, ErrPlaybackCommand},
		{[]PlaybackTarget{a, missing}, ErrPlaybackCommand},
		{[]PlaybackTarget{a, {ID: "x", DeviceID: "b", Revision: b.Revision}}, ErrPlaybackTarget},
		{[]PlaybackTarget{a, ambiguous}, ErrPlaybackTarget},
		{[]PlaybackTarget{a, {ID: b.ID, DeviceID: b.DeviceID, Revision: a.Revision}}, ErrPlaybackRevision},
	} {
		if _, err := m.SetPlayback(PlaybackCommand{Source: "cam#detail", Action: "pause", Targets: tc.targets}); err != tc.err {
			t.Fatalf("expected %v, got %v", tc.err, err)
		}
	}
	cmd := PlaybackCommand{Source: "cam#detail", Action: "pause", Targets: []PlaybackTarget{b, a}}
	result, err := m.SetPlayback(cmd)
	if err != nil || len(result) != 2 || !result[0].PlaybackPaused || !result[1].PlaybackPaused || result[0].DeviceID != b.DeviceID || result[1].DeviceID != a.DeviceID {
		t.Fatalf("failed whole-batch commit after invalid attempts: %v, %+v", err, result)
	}
	if _, err := m.SetPlayback(cmd); err != ErrPlaybackRevision {
		t.Fatal("stale revision accepted")
	}
	if current := m.Snapshot().Sources[1].Targets[0]; current.GBPlaybackPolicy != original[1].Targets[0].GBPlaybackPolicy {
		t.Fatal("virtual command reached the parent source")
	}
	if reset := setTestPlayback(t, m, "reset", 0); reset.PlaybackPaused || reset.PlaybackOverride != "" {
		t.Fatal("reset did not restore allowed default")
	}
	if reset := setTestPlayback(t, m, "reset", 1); !reset.PlaybackPaused || reset.PlaybackOverride != "" {
		t.Fatal("reset did not restore paused default")
	}
	if setTestPlayback(t, m, "resume", 1).PlaybackPaused {
		t.Fatal("resume did not override paused default")
	}
	setTestPlayback(t, m, "reset", 1)
	cmd = PlaybackCommand{Source: "cam#detail", Action: "pause", Targets: []PlaybackTarget{playbackSelection(m.Snapshot().Sources[0].Targets[0])}}
	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := m.SetPlayback(cmd); results <- err }()
	}
	first, second := <-results, <-results
	if !(first == nil && second == ErrPlaybackRevision || second == nil && first == ErrPlaybackRevision) {
		t.Fatalf("two editors could both commit against one revision: %v, %v", first, second)
	}
}

func TestGBPlaybackPausesSharedAndPendingDialogsOnWire(t *testing.T) {
	main, detail := media.NewFanout(4), media.NewFanout(4)
	target := config.Platform{ID: "platform", DeviceID: "device", ChannelID: "channel", RegistrationID: "aor", ServerID: "server", Domain: "domain", RegisterExpires: 60, KeepaliveSeconds: 60, VirtualChannels: []string{"crop"}}
	channels := map[string]Channel{"crop": {ID: "detail-id", Fanout: detail}}
	p := startPlatformWithChannels(t, time.Second, main, target, channels)
	p.register(t)
	m := p.manager
	waitScheduledTargetState(t, m, "registered")
	before := m.targets[0]
	receiver := listenUDPAt(t, 0)
	defer receiver.Close()
	request := func(method sip.RequestMethod, local string, seq uint32) *sip.Request {
		req := p.request(method, "detail", local, sip.GenerateBranch(), seq)
		to := req.To()
		to.Address.User = "detail-id"
		req.RemoveHeader("To")
		req.AppendHeader(to)
		return req
	}
	invite := request(sip.INVITE, "", 42)
	invite.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d RTP/AVP 96\r\na=recvonly\r\ny=0100000011\r\n", receiver.LocalAddr().(*net.UDPAddr).Port)))
	p.send(t, invite)
	p.expect(t, sip.INVITE, 100)
	detailTag, _ := p.expect(t, sip.INVITE, 200).To().Params.Get("tag")
	p.send(t, request(sip.ACK, detailTag, 42))
	publishTestKeyframe(t, detail)
	assertPSRTP(t, receiver, 100000011)
	p.invite(t, "waiting", sip.GenerateBranch(), receiver)
	pendingTag, _ := p.expect(t, sip.INVITE, 200).To().Params.Get("tag")
	setTestPlayback(t, m, "pause", 0)
	got := m.Snapshot().Sources[0].Targets[0]
	if got.State != "registered" || got.PendingACKs != 0 || got.Sessions != 0 || main.Active() || detail.Active() {
		t.Fatal("pause did not retire all sessions and keep the registration")
	}
	for _, call := range m.Snapshot().Playbacks {
		if call.Stage != "closed" || call.Reason != "playback_paused" {
			t.Fatalf("unexpected playback timeline: %s %s", call.Stage, call.Reason)
		}
	}
	p.send(t, p.request(sip.ACK, "waiting", pendingTag, sip.GenerateBranch(), 42))
	p.send(t, p.request(sip.BYE, "waiting", pendingTag, sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 481)
	p.send(t, request(sip.BYE, detailTag, 43))
	p.expect(t, sip.BYE, 481)
	p.send(t, request(sip.INVITE, "", 44))
	p.expect(t, sip.INVITE, 480)
	catalog := exchangePlatformMessage(t, p, "<Query><CmdType>Catalog</CmdType><SN>1</SN><DeviceID>device</DeviceID></Query>", 1)
	if !bytes.Contains(catalog, []byte("<DeviceID>detail-id</DeviceID>")) {
		t.Fatal("paused registration did not advertise its shared channel")
	}
	setTestPlayback(t, m, "resume", 0)
	p.invite(t, "again", sip.GenerateBranch(), receiver)
	newTag, _ := p.expect(t, sip.INVITE, 200).To().Params.Get("tag")
	p.send(t, p.request(sip.ACK, "again", newTag, sip.GenerateBranch(), 42))
	publishTestKeyframe(t, main)
	assertPSRTP(t, receiver, 100000011)
	binding := Binding{ID: "camera", Targets: []config.Platform{before.cfg}, Fanout: main, Channels: channels, Control: m.controller("camera")}
	for _, paused := range []bool{true, false} {
		binding.Targets[0].PlaybackPaused = paused
		if err := m.ReplaceBindings([]Binding{binding}); err != nil {
			t.Fatal(err)
		}
		state := m.Snapshot().Sources[0].Targets[0]
		if m.targets[0] != before || state.State != "registered" || state.PlaybackPaused != paused || state.PlaybackPausedDefault != paused || state.PlaybackOverride != "" || main.Active() {
			t.Fatalf("applying a saved default did not take effect in place: %+v", state)
		}
	}
	p.cancel()
	p.register(t)
}

func TestGBPlaybackPausedRenewsAndSendsKeepaliveOnWire(t *testing.T) {
	p := startPlatform(t, 1)
	initial := p.read(t).(*sip.Request)
	setTestPlayback(t, p.manager, "pause", 0)
	response := sip.NewResponseFromRequest(initial, 200, "OK", nil)
	response.AppendHeader(sip.NewHeader("Expires", "2"))
	p.send(t, response)
	heartbeat := p.read(t).(*sip.Request)
	if heartbeat.Method != sip.MESSAGE || !bytes.Contains(heartbeat.Body(), []byte("Keepalive")) {
		t.Fatal("missing Keepalive while playback is paused")
	}
	p.send(t, sip.NewResponseFromRequest(heartbeat, 200, "OK", nil))
	renewal := p.read(t).(*sip.Request)
	if renewal.Method != sip.REGISTER || renewal.CallID().Value() != initial.CallID().Value() || renewal.CSeq().SeqNo != initial.CSeq().SeqNo+1 || headerValue(renewal, "Expires") != "2" {
		t.Fatal("pause altered the registration lifetime or sequence")
	}
	p.send(t, sip.NewResponseFromRequest(renewal, 200, "OK", nil))
	p.cancel()
	p.register(t)
}
