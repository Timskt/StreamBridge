package gb28181

import (
	"bufio"
	"bytes"
	"context"
	"net"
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

func TestReloadLocalControllerWithoutGBQueue(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	m := NewLocalManager(nil)
	old := &pendingControl{closed: make(chan struct{})}
	m.AddBinding(Binding{ID: "cam", Control: old, Fanout: media.NewFanout(1)})
	if len(m.sourceMessages) != 0 {
		t.Fatal("a local-only source created a SIP MESSAGE queue")
	}
	stopped := make(chan error, 1)
	go func() { stopped <- m.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-stopped; err != nil {
			t.Error(err)
		}
	})
	select {
	case <-m.Started():
	case <-time.After(time.Second):
		t.Fatal("local manager did not start")
	}
	if err := m.ReplaceBindings([]Binding{{ID: "cam", Fanout: media.NewFanout(1)}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-old.closed:
	default:
		t.Fatal("removed controller was not closed")
	}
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
	m.prepareTarget(target)
	close(target.done) // No registration worker in this test.
	queue := m.sourceMessages["cam"]
	m.startQueue(queue)
	queue.messages <- messageJob{ctx: target.ctx, target: target, cmd: command{CmdType: "DeviceControl"},
		control: &deviceControlRequest{DeviceID: "cam", PTZCmd: makePTZCmd(1, 10, 0, 0)}, controller: old}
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

func TestReloadChangesFilterBranchWithoutClosingDialog(t *testing.T) {
	p := startPlatformWithAckTimeout(t, 60, 2*time.Second)
	p.register(t)
	receiver := listenUDPAt(t, 0)
	defer receiver.Close()
	p.invite(t, "filter-switch", sip.GenerateBranch(), receiver)
	response := p.expect(t, sip.INVITE, 200)
	tag, _ := response.To().Params.Get("tag")
	p.send(t, p.request(sip.ACK, "filter-switch", tag, sip.GenerateBranch(), 42))
	p.fanout.Publish(media.PSFrame{
		Payload: []byte{0, 0, 1, 0xba, 0, 0, 1, 0xe0}, Random: true, Marker: true, Timestamp90k: 90000, DecodeTime90k: 90000,
	})
	assertPSRTP(t, receiver, 100000011)

	manager := p.manager
	target := manager.targets[0]
	filtered := media.NewFanout(8)
	cfg := target.cfg
	cfg.Filter = "private"
	stopSnapshots := make(chan struct{})
	snapshotsDone := make(chan struct{})
	go func() {
		defer close(snapshotsDone)
		for {
			select {
			case <-stopSnapshots:
				return
			default:
				manager.Snapshot()
			}
		}
	}()
	binding := Binding{
		ID: "camera", Fanout: p.fanout, Outputs: map[string]*media.Fanout{"private": filtered},
		Control: manager.controller("camera"), Targets: []config.Platform{cfg},
	}
	if err := manager.ReplaceBindings([]Binding{binding}); err != nil {
		close(stopSnapshots)
		<-snapshotsDone
		t.Fatal(err)
	}
	close(stopSnapshots)
	<-snapshotsDone
	if manager.targets[0] != target || target.fanout != filtered || p.fanout.Active() || !filtered.Active() {
		t.Fatal("filter branch change replaced the target or failed to move its active dialog")
	}
	filtered.Publish(media.PSFrame{Payload: []byte{0, 0, 1, 0xba, 0, 0, 1, 0xe0}, Marker: true, Timestamp90k: 180000, DecodeTime90k: 180000})
	if err := receiver.SetReadDeadline(time.Now().Add(80 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := receiver.ReadFromUDP(make([]byte, 2048)); err == nil {
		t.Fatal("dialog sent a dependent frame before the new branch IDR")
	}
	filtered.Publish(media.PSFrame{
		Payload: []byte{0, 0, 1, 0xba, 0, 0, 1, 0xe0}, Random: true, Marker: true, Timestamp90k: 270000, DecodeTime90k: 270000,
	})
	assertPSRTP(t, receiver, 100000011)

	if manager.Snapshot().Sources[0].Targets[0].Sessions != 1 {
		t.Fatal("filter branch change closed the SIP dialog")
	}
	p.send(t, p.request(sip.BYE, "filter-switch", tag, sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 200)
	deadline := time.Now().Add(time.Second)
	for filtered.Active() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if filtered.Active() {
		t.Fatal("BYE did not release the switched media subscription")
	}
}

func attachReloadTCPDialog(t *testing.T, m *Manager, channel string) *dialogEntry {
	t.Helper()
	select {
	case <-m.Started():
	case <-time.After(time.Second):
		t.Fatal("SIP manager did not start")
	}
	target := m.targets[0]
	offer := Offer{TCP: true, RemoteIP: "127.0.0.1", RemotePort: 9000, PayloadType: 96, SSRC: 100000011}
	slow, _, err := newChannelOutputSession(target.ctx, "slow", target, channel, offer, nil, "127.0.0.1", "127.0.0.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(slow.close)
	slow.playback = m.playbacks.begin(target, time.Now())
	slow.playback.sdp(true)
	slow.playback.answer(slow.currentInput().QueueMonitor(), "configured", true)
	slow.playback.ack(time.Now())
	slowDialog := &dialogEntry{id: dialogID{inviteID: inviteID{target: target, callID: "slow", remoteTag: "receiver"}, localTag: "gateway"},
		acked: make(chan struct{}), confirmed: time.Now(), session: slow}
	close(slowDialog.acked)
	slow.onClose = func() { m.dialogs.remove(slowDialog, false) }
	m.dialogs.mu.Lock()
	m.dialogs.entries[slowDialog.id] = slowDialog
	m.dialogs.mu.Unlock()
	slow.startInput()
	return slowDialog
}

func TestReloadSwitchesHealthyDialogWhileTCPWriteIsBlocked(t *testing.T) {
	p := startPlatformWithAckTimeout(t, 60, 2*time.Second)
	p.register(t)
	m := p.manager
	target := m.targets[0]

	// A pipe gives deterministic TCP backpressure, independent of kernel
	// socket buffers. Use the ordinary SIP path for the healthy dialog.
	slowDialog := attachReloadTCPDialog(t, m, "")
	slow := slowDialog.session
	sender, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	if err := peer.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	slowReceiver := &pipeReceiver{session: slow, stream: bufio.NewReaderSize(peer, 16), done: make(chan struct{})}
	go func() {
		defer close(slowReceiver.done)
		slow.serveTCP(sender)
	}()

	old := p.fanout
	// Leave the first write blocked and a distinct frame queued behind it.
	first := media.PSFrame{Payload: bytes.Repeat([]byte{0x11}, 2*rtpMaxPayload+1), Timestamp90k: 90000, DecodeTime90k: 90000, Marker: true, Random: true}
	old.Publish(first)
	if _, err := slowReceiver.stream.Peek(2); err != nil {
		t.Fatal(err)
	}
	oldInput := slow.currentInput()
	old.Publish(media.PSFrame{Payload: []byte{0x22}, Timestamp90k: 93600, Marker: true, Random: true})
	if len(oldInput.C) != 1 {
		t.Fatal("old media was not queued behind the blocked write")
	}

	healthy := listenUDPAt(t, 0)
	defer healthy.Close()
	p.invite(t, "healthy-reload", sip.GenerateBranch(), healthy)
	res := p.expect(t, sip.INVITE, 200)
	local, _ := res.To().Params.Get("tag")
	p.send(t, p.request(sip.ACK, "healthy-reload", local, sip.GenerateBranch(), 42))
	if err := healthy.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	checkHealthy := func(sequence uint16, pts uint32, payload []byte) {
		t.Helper()
		packet := readPlaybackPacket(t, healthy, false)
		if packet.SSRC != 100000011 || packet.SequenceNumber != sequence || packet.Timestamp != pts || !packet.Marker || !bytes.HasSuffix(packet.Payload, payload) {
			t.Fatalf("healthy dialog lost media continuity: %+v", packet.Header)
		}
	}
	old.Publish(media.PSFrame{Payload: []byte{0x33}, Timestamp90k: 97200, DecodeTime90k: 97200, Marker: true, Random: true})
	checkHealthy(0, 97200, []byte{0x33})

	previous := old
	for _, id := range []string{"intermediate", "final"} {
		next := media.NewLimitedFanout(media.Limits{QueueSize: 4, MaxSessions: 2})
		cfg := target.cfg
		cfg.Filter = id
		binding := Binding{ID: "camera", Fanout: old, Outputs: map[string]*media.Fanout{id: next},
			Control: m.controller("camera"), Targets: []config.Platform{cfg}}
		done := make(chan error, 1)
		go func() { done <- m.ReplaceBindings([]Binding{binding}) }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("reload waited for the blocked TCP write")
		}
		if previous.Active() || !next.Active() {
			t.Fatal("reload did not replace and release the old queue")
		}
		previous = next
		if id == "intermediate" {
			next.Publish(media.PSFrame{Payload: []byte{0x44}, Timestamp90k: 100800, DecodeTime90k: 100800, Marker: true, Random: true})
			checkHealthy(1, 100800, []byte{0x44})
		}
	}
	p.send(t, p.request(sip.OPTIONS, "probe", "", sip.GenerateBranch(), 1))
	p.expect(t, sip.OPTIONS, 200)
	if !m.dialogs.matchesChannel(slowDialog.id, "") || m.targets[0] != target || len(oldInput.C) != 0 {
		t.Fatal("reload changed the SIP dialog or retained stale media")
	}

	// Reset the final branch's media clock. Only its random-access frame
	// may follow the old in-flight frame, aligned to each dialog's own clock.
	mux, err := media.NewProgramMuxer(media.CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	dependent := media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x41, 0x55}}, PTS90k: 3600, DTS90k: 3600}
	if err := mux.MuxAndPublish(dependent, previous); err != nil {
		t.Fatal(err)
	}
	nalu := []byte{0x65, 0x66}
	random := media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{nalu}, PTS90k: 7200, DTS90k: 7200, Random: true}
	frames, err := mux.Mux(random)
	if err != nil || len(frames) != 1 {
		t.Fatalf("could not make PS reference frame: %v", err)
	}
	previous.Publish(frames[0])
	checkHealthy(2, 100890, nalu)
	slowReceiver.expectFrame(t, first)
	if err := frames[0].WriteWithTimestampOffset(90090-7200, func(pts uint32, payload []byte, marker bool) error {
		slowReceiver.expectFrame(t, media.PSFrame{Payload: payload, Timestamp90k: pts, Marker: marker})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p.send(t, p.request(sip.BYE, "healthy-reload", local, sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 200)
	slow.close()
	select {
	case <-slowReceiver.done:
	case <-time.After(time.Second):
		t.Fatal("TCP media did not close")
	}
	if previous.Active() || m.dialogs.matchesChannel(slowDialog.id, "") {
		t.Fatal("closing the switched dialog did not release its current queue")
	}
}

func TestReloadRejectsUnavailableBranchOutsideRouteBarrier(t *testing.T) {
	for _, reason := range []string{"reload_channel_removed", "reload_media_capacity"} {
		t.Run(reason, func(t *testing.T) {
			p := startPlatformWithAckTimeout(t, 60, 2*time.Second)
			p.register(t)
			m := p.manager
			cfg := m.targets[0].cfg
			binding := Binding{ID: "camera", Fanout: p.fanout, Control: m.controller("camera"), Targets: []config.Platform{cfg}}
			input := p.fanout
			channel := ""
			if reason == "reload_channel_removed" {
				channel = "detail"
				input = media.NewFanout(1)
				cfg.VirtualChannels = []string{channel}
				withChannel := binding
				withChannel.Targets = []config.Platform{cfg}
				withChannel.Channels = map[string]Channel{channel: {ID: channel, Fanout: input}}
				if err := m.ReplaceBindings([]Binding{withChannel}); err != nil {
					t.Fatal(err)
				}
			} else {
				full := media.NewLimitedFanout(media.Limits{QueueSize: 1, MaxSessions: 1})
				occupied := full.Subscribe(t.Context())
				defer occupied.Stop()
				binding.Targets[0].Filter = "private"
				binding.Outputs = map[string]*media.Fanout{"private": full}
			}
			dialog := attachReloadTCPDialog(t, m, channel)
			slow := dialog.session
			// Hold the last write even after cancellation to exercise delayed
			// kernel completion. Other SIP requests must already be admitted.
			writing, resume := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			slow.writer.tcp = &rtpTestConn{write: func(data []byte) (int, error) {
				close(writing)
				<-resume
				return len(data), nil
			}}
			m.mediaWG.Go(slow.run)
			input.Publish(media.PSFrame{Payload: []byte{1}, Random: true, Marker: true})
			select {
			case <-writing:
			case <-time.After(time.Second):
				t.Fatal("no in-flight TCP write")
			}
			done := make(chan error, 1)
			go func() { done <- m.ReplaceBindings([]Binding{binding}) }()
			select {
			case <-slow.ctx.Done():
			case <-time.After(time.Second):
				t.Fatal("session was not canceled")
			}
			p.send(t, p.request(sip.OPTIONS, "probe", "", sip.GenerateBranch(), 1))
			p.expect(t, sip.OPTIONS, 200)
			release()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			row := slow.playback.snapshot(time.Now(), new(int64))
			if row.Reason != reason || row.VideoFrames != 1 || row.Stage != "closed" || input.Active() || m.dialogs.matchesChannel(dialog.id, "") {
				t.Fatalf("failed reload retained media or lost the last write: %+v", row)
			}
		})
	}
}

func TestFlushDuringLiveFilterRestartWaitsForIDRWithoutClosingDialog(t *testing.T) {
	p := startPlatformWithAckTimeout(t, 60, 2*time.Second)
	p.register(t)
	receiver := listenUDPAt(t, 0)
	defer receiver.Close()
	p.invite(t, "filter-refresh", sip.GenerateBranch(), receiver)
	response := p.expect(t, sip.INVITE, 200)
	tag, _ := response.To().Params.Get("tag")
	p.send(t, p.request(sip.ACK, "filter-refresh", tag, sip.GenerateBranch(), 42))
	p.fanout.Publish(media.PSFrame{Payload: []byte{0, 0, 1, 0xba, 0, 0, 1, 0xe0}, Random: true, Marker: true, Timestamp90k: 90000})
	assertPSRTP(t, receiver, 100000011)

	p.fanout.Flush()
	p.fanout.Publish(media.PSFrame{Payload: []byte{0, 0, 1, 0xba, 0, 0, 1, 0xe0}, Marker: true, Timestamp90k: 180000})
	if err := receiver.SetReadDeadline(time.Now().Add(80 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := receiver.ReadFromUDP(make([]byte, 2048)); err == nil {
		t.Fatal("dialog sent a dependent frame before the restarted encoder IDR")
	}
	p.fanout.Publish(media.PSFrame{Payload: []byte{0, 0, 1, 0xba, 0, 0, 1, 0xe0}, Random: true, Marker: true, Timestamp90k: 270000})
	assertPSRTP(t, receiver, 100000011)
	if p.manager.Snapshot().Sources[0].Targets[0].Sessions != 1 {
		t.Fatal("filter restart closed the SIP dialog")
	}
	p.send(t, p.request(sip.BYE, "filter-refresh", tag, sip.GenerateBranch(), 43))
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
