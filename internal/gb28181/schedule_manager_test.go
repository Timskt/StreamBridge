package gb28181

import (
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestScheduledTargetRegistrationPlaybackCleanupAndReentry(t *testing.T) {
	windowStart := time.Now().UTC().Add(2 * time.Minute).Truncate(time.Minute)
	windowEnd := windowStart.Add(time.Minute)
	schedule := &config.Schedule{
		TimeZone: "UTC", Start: windowStart.Format("15:04"), End: windowEnd.Format("15:04"),
		Days: []string{[]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}[int(windowStart.Weekday())]},
	}
	target := config.Platform{
		ID: "platform", ServerID: "server", Domain: "domain", DeviceID: "device", ChannelID: "channel",
		RegistrationID: "aor", Username: "auth", Password: "fixture", RegisterExpires: 60, KeepaliveSeconds: 60,
		Schedule: schedule,
	}
	fanout := media.NewFanout(8)
	p := startPlatformWithTarget(t, 350*time.Millisecond, fanout, target)
	select {
	case <-p.manager.Started():
	case <-time.After(time.Second):
		t.Fatal("SIP manager did not become ready")
	}
	if got := p.manager.Snapshot().Sources[0].Targets[0].State; got != "scheduled" {
		t.Fatalf("inactive target state = %q, want scheduled", got)
	}
	if !p.manager.Snapshot().Healthy() {
		t.Fatal("an intentional schedule pause marked the gateway unhealthy")
	}
	scheduledTarget := p.manager.targets[0]
	binding := Binding{ID: "camera", Fanout: fanout, Targets: []config.Platform{scheduledTarget.cfg}}
	if err := p.manager.ReplaceBindings([]Binding{binding}); err != nil {
		t.Fatal(err)
	}
	if p.manager.targets[0] != scheduledTarget || p.manager.Snapshot().Sources[0].Targets[0].State != "scheduled" {
		t.Fatal("reload dropped or restarted an unchanged inactive target")
	}
	if err := p.SetReadDeadline(time.Now().Add(80 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.ReadFromUDP(make([]byte, 2048)); err == nil {
		t.Fatal("inactive target sent a registration")
	} else if netErr, ok := err.(net.Error); !ok || !netErr.Timeout() {
		t.Fatalf("unexpected fake registrar read error: %v", err)
	}

	firstActivation := make(chan struct{})
	go func() {
		p.manager.reconcileSchedules(t.Context(), windowStart.Add(30*time.Second))
		close(firstActivation)
	}()
	firstRegister := p.read(t).(*sip.Request)
	if firstRegister.Method != sip.REGISTER || headerValue(firstRegister, "Expires") != "60" || firstRegister.CSeq().SeqNo != 1 {
		t.Fatalf("unexpected activation REGISTER %s", firstRegister)
	}
	p.send(t, sip.NewResponseFromRequest(firstRegister, 200, "OK", nil))
	select {
	case <-firstActivation:
	case <-time.After(time.Second):
		t.Fatal("schedule activation did not finish")
	}
	waitScheduledTargetState(t, p.manager, "registered")

	receiver := listenUDPAt(t, 0)
	defer receiver.Close()
	p.invite(t, "scheduled-call", sip.GenerateBranch(), receiver)
	accepted := p.expect(t, sip.INVITE, 200)
	localTag, _ := accepted.To().Params.Get("tag")
	p.send(t, p.request(sip.ACK, "scheduled-call", localTag, sip.GenerateBranch(), 42))
	deadline := time.Now().Add(time.Second)
	for p.manager.Snapshot().Sources[0].Sessions != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	publishTestKeyframe(t, fanout)
	assertPSRTP(t, receiver, 100000011)
	if !fanout.Active() || p.manager.Snapshot().Sources[0].Sessions != 1 {
		t.Fatal("scheduled INVITE did not establish its media session")
	}

	deactivation := make(chan struct{})
	go func() {
		p.manager.reconcileSchedules(t.Context(), windowEnd)
		close(deactivation)
	}()
	unregister := p.read(t).(*sip.Request)
	if unregister.Method != sip.REGISTER || headerValue(unregister, "Expires") != "0" || unregister.CallID().Value() != firstRegister.CallID().Value() || unregister.CSeq().SeqNo != 2 {
		t.Fatalf("unexpected scheduled unregister %s", unregister)
	}
	p.send(t, sip.NewResponseFromRequest(unregister, 200, "OK", nil))
	select {
	case <-deactivation:
	case <-time.After(time.Second):
		t.Fatal("schedule deactivation did not finish")
	}
	if fanout.Active() || p.manager.Snapshot().Sources[0].Sessions != 0 || p.manager.Snapshot().Sources[0].Targets[0].State != "scheduled" {
		t.Fatal("schedule close did not stop dialog media and clear registration")
	}
	p.send(t, p.request(sip.BYE, "scheduled-call", localTag, sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 481)

	reactivation := make(chan struct{})
	go func() {
		p.manager.reconcileSchedules(t.Context(), windowStart.Add(30*time.Second))
		close(reactivation)
	}()
	secondRegister := p.read(t).(*sip.Request)
	if secondRegister.Method != sip.REGISTER || secondRegister.CallID().Value() != firstRegister.CallID().Value() || secondRegister.CSeq().SeqNo != 3 {
		t.Fatalf("unexpected reactivation REGISTER identity or sequence: Call-ID %q CSeq %s", secondRegister.CallID().Value(), strconv.FormatUint(uint64(secondRegister.CSeq().SeqNo), 10))
	}
	p.send(t, sip.NewResponseFromRequest(secondRegister, 200, "OK", nil))
	select {
	case <-reactivation:
	case <-time.After(time.Second):
		t.Fatal("schedule reactivation did not finish")
	}
	waitScheduledTargetState(t, p.manager, "registered")
	// The manager's cleanup unregister is answered by the test helper.
	p.cancel()
	p.register(t)
}

func waitScheduledTargetState(t *testing.T, manager *Manager, want string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if got := manager.Snapshot().Sources[0].Targets[0].State; got == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("scheduled target did not reach state %q", want)
}

func TestSimultaneousScheduleStopDoesNotSerializeUnregister(t *testing.T) {
	m := NewLocalManager(nil)
	m.ctx = t.Context()
	m.ready = true
	window := config.Schedule{TimeZone: "UTC", Start: "08:00", End: "22:00", Days: []string{"mon"}}
	for range 3 {
		target := m.newTarget("cam", config.Platform{Schedule: &window}, media.NewFanout(1))
		m.prepareTarget(target)
		target.workerStarted = true
		target.active.Store(true)
		m.targets = append(m.targets, target)
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		m.reconcileSchedules(t.Context(), time.Date(2026, 12, 21, 22, 0, 0, 0, time.UTC))
	}()
	// Hold the first unregister open until all workers see cancellation.
	for _, target := range m.targets {
		select {
		case <-target.ctx.Done():
		case <-time.After(time.Second):
			t.Error("another registrar delayed closing a scheduled target")
		}
	}
	for _, target := range m.targets {
		close(target.done)
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("target shutdown did not complete")
	}
}
