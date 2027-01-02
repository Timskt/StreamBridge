package gb28181

import (
	"testing"

	"github.com/emiago/sipgo/sip"

	"streambridge/internal/config"
)

func TestCancelDistinguishesRegistrarsAfterPortChange(t *testing.T) {
	p := startPlatform(t, 60)
	p.register(t)
	second := &testPlatform{UDPConn: listenUDPAt(t, 0), gateway: p.gateway}
	defer second.Close()
	rotated := &testPlatform{UDPConn: listenUDPAt(t, 0), gateway: p.gateway}
	defer rotated.Close()
	// Two independent registrars on the same IP can legally use the same
	// AOR and channel. Only their configured SIP ports differ.
	first := p.manager.targets[0].cfg
	other := first
	other.ID, other.Server = "second", second.LocalAddr().String()
	binding := Binding{ID: "camera", Fanout: p.fanout, Control: p.manager.controller("camera"), Targets: []config.Platform{first, other}}
	if err := p.manager.ReplaceBindings([]Binding{binding}); err != nil {
		t.Fatal(err)
	}
	second.register(t)
	receiver := listenUDPAt(t, 0)
	defer receiver.Close()
	branch := sip.GenerateBranch()
	cancel := p.request(sip.CANCEL, "from", "", branch, 42)
	var tag string
	func() {
		p.manager.allocator.mu.Lock()
		defer p.manager.allocator.mu.Unlock()
		p.invite(t, "from", branch, receiver)
		// The transport source port can change through NAT, but the CANCEL
		// must still repeat the INVITE's sent-by, branch and other fields.
		rotated.send(t, rotated.request(sip.CANCEL, "from", "", branch, 42))
		rotated.expect(t, sip.CANCEL, 481)
		rotated.send(t, cancel)
		ok := rotated.expect(t, sip.CANCEL, 200)
		tag, _ = ok.To().Params.Get("tag")
	}()
	terminated := p.expect(t, sip.INVITE, 487)
	if got, _ := terminated.To().Params.Get("tag"); tag == "" || got != tag {
		t.Fatal("rotated CANCEL and INVITE termination did not share the local tag")
	}
	p.send(t, p.request(sip.ACK, "from", tag, branch, 42))
	rotated.send(t, cancel)
	replay := rotated.expect(t, sip.CANCEL, 200)
	if got, _ := replay.To().Params.Get("tag"); got != tag || p.fanout.Active() {
		t.Fatal("CANCEL replay lost the original response or retained media")
	}
	p.cancel()
	p.register(t)
	second.register(t)
}
