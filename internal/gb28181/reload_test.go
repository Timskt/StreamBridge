package gb28181

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"

	"streambridge/internal/config"
	"streambridge/internal/control"
	"streambridge/internal/media"
)

type pendingControl struct {
	started  chan struct{}
	canceled chan struct{}
	resume   chan struct{}
	closed   chan struct{}
}

func (c *pendingControl) Execute(ctx context.Context, _ control.PTZMotion) error {
	close(c.started)
	<-ctx.Done()
	close(c.canceled)
	<-c.resume
	return ctx.Err()
}

func (c *pendingControl) Close() error {
	close(c.closed)
	return nil
}

func TestReloadWaitsForControlBeforeReplacingCamera(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	m := &Manager{ctx: ctx, ready: true, dialogs: newDialogRegistry(), controls: make(map[string]control.PTZ)}
	old := &pendingControl{make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})}
	resume := sync.OnceFunc(func() { close(old.resume) })
	defer func() {
		cancel()
		resume()
		m.workers.Wait()
	}()
	m.AddTarget("cam", config.Platform{DeviceID: "cam"}, media.NewFanout(1))
	m.AddControl("cam", old)
	target := m.targets[0]
	target.control = old
	m.prepareTarget(target)
	close(target.done) // No registration worker in this test.
	queue := m.sourceMessages["cam"]
	m.startQueue(queue)
	queue.messages <- messageJob{ctx: target.ctx, target: target, cmd: command{CmdType: "DeviceControl"},
		control: &deviceControlRequest{DeviceID: "cam", PTZCmd: makePTZCmd(1, 10, 0, 0)}}
	select {
	case <-old.started:
	case <-time.After(time.Second):
		t.Fatal("control did not start")
	}
	done := make(chan error, 1)
	go func() {
		done <- m.ReplaceBindings([]Binding{{ID: "cam", Fanout: media.NewFanout(1)}})
	}()
	select {
	case <-old.canceled:
	case <-time.After(time.Second):
		t.Fatal("pending control was not canceled")
	}
	select {
	case <-old.closed:
		t.Fatal("controller closed during Execute")
	case <-done:
		t.Fatal("reload returned before control exited")
	case <-time.After(30 * time.Millisecond):
	}
	resume()
	select {
	case err := <-done:
		if err != nil || m.sourceMessages["cam"] == queue {
			t.Fatal("did not replace the camera queue", err)
		}
	case <-time.After(time.Second):
		t.Fatal("reload did not finish")
	}
	select {
	case <-old.closed:
	default:
		t.Fatal("retired controller was not closed")
	}
}

func TestReloadRetainsCallWhileOtherBindingUnregisters(t *testing.T) {
	p := startPlatformWithAckTimeout(t, 60, 2*time.Second)
	p.register(t)
	receiver := listenUDPAt(t, 0)
	defer receiver.Close()
	p.invite(t, "stable", sip.GenerateBranch(), receiver)
	established := p.expect(t, sip.INVITE, 200)
	tag, _ := established.To().Params.Get("tag")
	p.send(t, p.request(sip.ACK, "stable", tag, sip.GenerateBranch(), 42))
	m := p.manager
	first := m.targets[0]
	second := first.cfg
	second.ID, second.DeviceID, second.ChannelID, second.RegistrationID = "other", "second", "second", "second"
	binding := Binding{ID: "camera", Fanout: p.fanout, Control: m.controller("camera"), Targets: []config.Platform{first.cfg, second}}
	replace := func() error { return m.ReplaceBindings([]Binding{binding}) }
	if err := replace(); err != nil {
		t.Fatal(err)
	}
	register := func(expires string) *sip.Request {
		t.Helper()
		req := p.read(t).(*sip.Request)
		if req.Method != sip.REGISTER || req.To().Address.User != "second" || headerValue(req, "Expires") != expires {
			t.Fatalf("expected binding second and expires=%s", expires)
		}
		return req
	}
	accept := func(req *sip.Request) { p.send(t, sip.NewResponseFromRequest(req, 200, "OK", nil)) }
	firstRegistration := register("60")
	accept(firstRegistration)
	deadline := time.Now().Add(time.Second)
	for {
		src := m.Snapshot().Sources[0]
		if src.Targets[1].State == "registered" && src.Targets[0].Sessions == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("missing ACK or second registration")
		}
		time.Sleep(time.Millisecond)
	}
	unchanged := m.targets[1]
	binding.Targets[1].MediaIPs = []string{}
	if err := replace(); err != nil || m.targets[1] != unchanged {
		t.Fatal("restarted unchanged destination")
	}
	binding.Targets[1].KeepaliveSeconds++
	result := make(chan error, 1)
	go func() { result <- replace() }()
	unregister := register("0")
	if unregister.CallID().Value() != firstRegistration.CallID().Value() {
		t.Fatal("retired wrong registration")
	}
	// Hold the registrar response while the unaffected subscription publishes.
	publishTestKeyframe(t, p.fanout)
	assertPSRTP(t, receiver, 100000011)
	accept(unregister)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	again := register("60")
	if firstRegistration.CallID().Value() == again.CallID().Value() || m.targets[0] != first || m.targets[1] == unchanged {
		t.Fatal("wrong registration retained")
	}
	accept(again)
	publishTestKeyframe(t, p.fanout)
	assertPSRTP(t, receiver, 100000011)
	p.send(t, p.request(sip.BYE, "stable", tag, sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 200)
}

func TestReloadRetiresPendingInviteAndReleasesCapacity(t *testing.T) {
	p := startPlatformWithAckTimeout(t, 60, 2*time.Second)
	p.register(t)
	receiver := listenUDPAt(t, 0)
	defer receiver.Close()
	p.invite(t, "removed", sip.GenerateBranch(), receiver)
	response := p.expect(t, sip.INVITE, 200)
	tag, _ := response.To().Params.Get("tag")
	cfg := p.manager.targets[0].cfg
	cfg.StreamMode = "main"
	binding := Binding{ID: "camera", Fanout: p.fanout, Control: p.manager.controller("camera"), Targets: []config.Platform{cfg}}
	result := make(chan error, 1)
	go func() { result <- p.manager.ReplaceBindings([]Binding{binding}) }()
	for {
		req := p.read(t).(*sip.Request)
		p.send(t, sip.NewResponseFromRequest(req, 200, "OK", nil))
		if headerValue(req, "Expires") == "60" {
			break
		}
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if p.fanout.Active() {
		t.Fatal("old subscription survived reload")
	}
	p.send(t, p.request(sip.BYE, "removed", tag, sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 481)
}
