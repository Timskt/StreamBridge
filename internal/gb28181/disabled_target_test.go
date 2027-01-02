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
)

func TestDisableTargetRetainsOtherLiveDialogAndRegistration(t *testing.T) {
	p := startPlatformWithAckTimeout(t, 60, 2*time.Second)
	firstReg := p.read(t).(*sip.Request)
	p.send(t, sip.NewResponseFromRequest(firstReg, 200, "OK", nil))
	waitScheduledTargetState(t, p.manager, "registered")
	m := p.manager
	first := m.targets[0]
	second := first.cfg
	second.ID, second.DeviceID, second.ChannelID, second.RegistrationID = "second", "second-device", "second-channel", "second-aor"
	binding := Binding{ID: "camera", Fanout: p.fanout, Control: m.controller("camera"), Targets: []config.Platform{first.cfg, second}}
	if err := m.ReplaceBindings([]Binding{binding}); err != nil {
		t.Fatal(err)
	}
	secondReg := p.read(t).(*sip.Request)
	if secondReg.Method != sip.REGISTER || secondReg.To().Address.User != "second-aor" {
		t.Fatal("adding a target did not preserve the first registration")
	}
	p.send(t, sip.NewResponseFromRequest(secondReg, 200, "OK", nil))

	request := func(target config.Platform, method sip.RequestMethod, local string, seq uint32) *sip.Request {
		req := p.request(method, target.ID, local, sip.GenerateBranch(), seq)
		req.Recipient.User = target.RegistrationID
		req.To().Address.User = target.ChannelID
		to := req.To()
		req.RemoveHeader("To")
		req.AppendHeader(to)
		return req
	}
	invite := func(target config.Platform, receiver *net.UDPConn) string {
		t.Helper()
		req := request(target, sip.INVITE, "", 42)
		req.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d RTP/AVP 96\r\na=recvonly\r\ny=0100000011\r\n", receiver.LocalAddr().(*net.UDPAddr).Port)))
		p.send(t, req)
		p.expect(t, sip.INVITE, 100)
		res := p.expect(t, sip.INVITE, 200)
		tag, _ := res.To().Params.Get("tag")
		p.send(t, request(target, sip.ACK, tag, 42))
		return tag
	}
	firstReceiver, secondReceiver := listenUDPAt(t, 0), listenUDPAt(t, 0)
	defer firstReceiver.Close()
	defer secondReceiver.Close()
	firstTag := invite(first.cfg, firstReceiver)
	secondTag := invite(second, secondReceiver)
	mux, err := media.NewProgramMuxer(media.CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	publish := func(frame int) {
		t.Helper()
		pts := int64(frame+1) * 3600
		unit := media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x65, byte(frame + 1)}}, Random: true, PTS90k: pts, DTS90k: pts}
		if err := mux.MuxAndPublish(unit, p.fanout); err != nil {
			t.Fatal(err)
		}
	}
	expectFrame := func(receiver *net.UDPConn, seq, frame int) {
		t.Helper()
		if err := receiver.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		packet := readPlaybackPacket(t, receiver, false)
		if packet.SSRC != 100000011 || packet.Timestamp != uint32(frame+1)*3600 || packet.SequenceNumber != uint16(seq) || !bytes.HasSuffix(packet.Payload, []byte{0x65, byte(frame + 1)}) {
			t.Fatalf("RTP timeline or content changed after target toggle: %+v", packet.Header)
		}
	}
	publish(0)
	expectFrame(firstReceiver, 0, 0)
	expectFrame(secondReceiver, 0, 0)
	// An operator can stop the first registration's media independently of
	// its schedule, without advancing either registration's CSeq.
	policy := setTestPlayback(t, m, "pause", 0)
	if !policy.PlaybackPaused || policy.PlaybackPausedDefault || policy.PlaybackOverride != "pause" {
		t.Fatal("the operator pause did not override the saved policy")
	}
	p.send(t, request(first.cfg, sip.BYE, firstTag, 43))
	p.expect(t, sip.BYE, 481)
	p.send(t, request(first.cfg, sip.INVITE, "", 44))
	p.expect(t, sip.INVITE, 480)
	publish(1)
	expectFrame(secondReceiver, 1, 1)
	if err := m.ReplaceBindings([]Binding{binding}); err != nil {
		t.Fatal(err)
	}
	if got := m.Snapshot().Sources[0].Targets[0]; got.State != "registered" || got.Sessions != 0 || got.GBPlaybackPolicy != policy.GBPlaybackPolicy {
		t.Fatal("unrelated reload lost the media override or registration")
	}
	setTestPlayback(t, m, "resume", 0)
	firstTag = invite(first.cfg, firstReceiver)
	publish(2)
	expectFrame(firstReceiver, 0, 2)
	expectFrame(secondReceiver, 2, 2)

	disabled := binding
	disabled.Targets = []config.Platform{first.cfg, second}
	disabled.Targets[0].Disabled = true
	stopped := make(chan error, 1)
	go func() { stopped <- m.ReplaceBindings([]Binding{disabled}) }()
	unregister := p.read(t).(*sip.Request)
	if unregister.Method != sip.REGISTER || unregister.To().Address.User != "aor" || headerValue(unregister, "Expires") != "0" || unregister.CallID().Value() != firstReg.CallID().Value() || unregister.CSeq().SeqNo != 2 {
		t.Fatal("disable did not send the old binding's next REGISTER with Expires 0")
	}
	resumed := make(chan error, 1)
	go func() { resumed <- m.ReplaceBindings([]Binding{binding}) }()
	// Keep the unregister pending. Other SIP transactions and media must
	// still complete, while enable waits on the preceding reload.
	p.send(t, request(first.cfg, sip.INVITE, "", 43))
	p.expect(t, sip.INVITE, 404)
	p.send(t, request(first.cfg, sip.BYE, firstTag, 43))
	p.expect(t, sip.BYE, 481)
	p.send(t, request(second, sip.OPTIONS, "", 43))
	p.expect(t, sip.OPTIONS, 200)
	publish(3)
	expectFrame(secondReceiver, 3, 3)
	select {
	case err := <-resumed:
		t.Fatalf("enable finished while unregister was unacknowledged: %v", err)
	default:
	}
	p.send(t, sip.NewResponseFromRequest(unregister, 200, "OK", nil))
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	again := p.read(t).(*sip.Request)
	if again.Method != sip.REGISTER || again.To().Address.User != "aor" || headerValue(again, "Expires") != "60" || again.CallID().Value() != firstReg.CallID().Value() || again.CSeq().SeqNo != 3 {
		t.Fatal("re-enable failed to resume the prior registration sequence")
	}
	p.send(t, sip.NewResponseFromRequest(again, 200, "OK", nil))
	if err := <-resumed; err != nil {
		t.Fatal(err)
	}
	waitScheduledTargetState(t, m, "registered")
	if m.targets[0] != first {
		t.Fatal("toggling the target replaced its identity")
	}
	closed := false
	for _, call := range m.Snapshot().Playbacks {
		if call.Target == "platform" && call.VideoFrames == 1 && call.Reason == "target_disabled" && call.Stage == "closed" {
			closed = true
			break
		}
	}
	if !closed {
		t.Fatal("disabled dialog did not record media teardown")
	}
	firstTag = invite(first.cfg, firstReceiver)
	publish(4)
	expectFrame(firstReceiver, 0, 4)
	expectFrame(secondReceiver, 4, 4)
	p.send(t, request(first.cfg, sip.BYE, firstTag, 43))
	p.expect(t, sip.BYE, 200)
	p.send(t, request(second, sip.BYE, secondTag, 44))
	p.expect(t, sip.BYE, 200)
	if p.fanout.Active() {
		t.Fatal("closing the remaining dialogs did not return their subscriptions")
	}
	p.cancel()
	p.register(t)
	p.register(t)
}

func TestDisabledTargetDefersRegistrationUntilEnabledWindow(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)
	start := now.Add(10 * time.Minute)
	day := []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}[start.Weekday()]
	window := &config.Schedule{TimeZone: "UTC", Days: []string{day}, Start: start.Format("15:04"), End: start.Add(time.Minute).Format("15:04")}
	configured := config.Platform{ID: "platform", ServerID: "server", Domain: "domain", DeviceID: "device", ChannelID: "channel", RegistrationID: "aor", RegisterExpires: 60, KeepaliveSeconds: 60, Schedule: window, Disabled: true}
	p := startPlatformWithTarget(t, time.Second, nil, configured)
	select {
	case <-p.manager.Started():
	case <-time.After(time.Second):
		t.Fatal("SIP manager did not start")
	}
	m := p.manager
	target := m.targets[0]
	m.reconcileSchedules(t.Context(), start)
	if target.active.Load() || target.workerStarted || m.scheduleCancel != nil || m.Snapshot().Sources[0].Targets[0].State != "disabled" {
		t.Fatal("the schedule overrode explicit disable")
	}
	p.send(t, p.request(sip.OPTIONS, "probe", "", sip.GenerateBranch(), 1))
	p.expect(t, sip.OPTIONS, 403)
	controller := &pendingControl{closed: make(chan struct{})}
	binding := Binding{ID: "camera", Control: controller, Targets: []config.Platform{target.cfg}}
	if err := m.ReplaceBindings([]Binding{binding}); err != nil || m.sourceMessages[binding.ID] != nil || m.targets[0] != target {
		t.Fatalf("disabled config without media did not remain idle: %v", err)
	}
	binding.Fanout = media.NewFanout(8)
	binding.Targets[0].Disabled = false
	if err := m.ReplaceBindings([]Binding{binding}); err != nil {
		t.Fatal(err)
	}
	if target.active.Load() || target.workerStarted || m.scheduleCancel == nil || m.Snapshot().Sources[0].Targets[0].State != "scheduled" {
		t.Fatal("reenabling outside the window activated the target")
	}
	p.send(t, p.request(sip.OPTIONS, "probe", "", sip.GenerateBranch(), 2))
	p.expect(t, sip.OPTIONS, 403)
	m.reconcileSchedules(t.Context(), start)
	reg := p.read(t).(*sip.Request)
	if reg.Method != sip.REGISTER || reg.CSeq().SeqNo != 1 || headerValue(reg, "Expires") != "60" {
		t.Fatal("first allowed registration did not start in the opened window")
	}
	// Disable before the REGISTER gets a response. A registrar could already
	// have applied it, so the worker must send the next CSeq with Expires 0.
	binding.Targets[0].Disabled = true
	binding.Fanout = nil
	done := make(chan error, 1)
	go func() { done <- m.ReplaceBindings([]Binding{binding}) }()
	cleanup := p.read(t).(*sip.Request)
	if cleanup.Method != sip.REGISTER || cleanup.CSeq().SeqNo != 2 || cleanup.CallID().Value() != reg.CallID().Value() || headerValue(cleanup, "Expires") != "0" {
		t.Fatal("stopping an unconfirmed registration did not clear its potential lease")
	}
	p.send(t, sip.NewResponseFromRequest(reg, 200, "OK", nil))
	p.send(t, sip.NewResponseFromRequest(cleanup, 200, "OK", nil))
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if target.workerStarted || m.scheduleCancel != nil || m.sourceMessages[binding.ID] != nil || m.Snapshot().Sources[0].Targets[0].State != "disabled" {
		t.Fatal("disabling the last target retained a registration, schedule or MESSAGE worker")
	}
	if m.controller(binding.ID) != controller {
		t.Fatal("disabling a target lost its source's unchanged controller")
	}
	select {
	case <-controller.closed:
		t.Fatal("disabling a target closed its source's unchanged controller")
	default:
	}
	if err := p.SetReadDeadline(time.Now().Add(60 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.ReadFromUDP(make([]byte, 2048)); err == nil {
		t.Fatal("disabled target sent a further SIP request")
	} else if netErr, ok := err.(net.Error); !ok || !netErr.Timeout() {
		t.Fatal(err)
	}
}
