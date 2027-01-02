//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"

	"streambridge/internal/config"
	"streambridge/internal/status"
)

// Both registrations deliberately use the same target ID. Only the shared
// Catalog call has a channel in media_window; the other has a source#channel.
func TestGBTopologyBrowserAgainstLiveGateway(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_GB_TOPOLOGY_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_GB_TOPOLOGY_BROWSER=1 for live Chromium and UDP receivers")
	}
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", ff)
	url, camera := topologyCamera(t)
	web := testEditor(t)
	web.readOnlyCode = randomLocalID(t)
	reserve := workflowGBSocket(t)
	peer := topologyRegistrar{t, workflowGBSocket(t), reserve.LocalAddr().(*net.UDPAddr)}
	if err := reserve.Close(); err != nil {
		t.Fatal(err)
	}
	child := config.Platform{ID: "main", DeviceID: "door-id", ChannelID: "own-channel", Server: peer.conn.LocalAddr().String(),
		ServerID: "registrar", Domain: "example", Username: "local-user", Password: randomLocalID(t), RegisterExpires: 120, KeepaliveSeconds: 120}
	parent := child
	parent.DeviceID, parent.ChannelID, parent.VirtualChannels = "parent-id", "primary-channel", []string{"door"}
	cfg := config.Config{SIP: config.SIPConfig{ListenAddress: peer.address.String(), AdvertisedIP: "127.0.0.1", RTPListenIP: "127.0.0.1"},
		// The UI must not accidentally report the 10 fps input on the 5 fps crop.
		Filters:          []config.Filter{{ID: "half-rate", FPS: 5}},
		FilterMaxWorkers: 1, LogLevel: "error", Sources: []config.Source{{ID: "cam", URL: url, RTSPTransport: "tcp", OnDemand: true,
			IdleTimeoutSecs: 1, QueueSize: 8, QueueMaxKiB: 512, QueueMaxMS: 500, MaxSessions: 2, Targets: []config.Platform{parent},
			VirtualChannels: []config.VirtualChannel{{ID: "door", Name: "Entrance", ChannelID: "shared-channel", X: 80, Y: 40,
				Width: 160, Height: 100, Filter: "half-rate", Targets: []config.Platform{child}}},
		}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	gateway, done := startAssetBrowserGateway(t, ctx, web, cfg)
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("gateway shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("gateway did not release workers")
		}
	}()
	peer.registrations(false)
	peer.catalog()
	// Stagger the INVITEs so cross-wiring cumulative counters cannot pass.
	shared := peer.invite(parent.DeviceID, "shared-channel", 100000011)
	own := peer.invite(child.DeviceID, child.ChannelID, 100000012)
	waitAssetLive(t, "incomplete two-call media window", 6*time.Second, func() bool {
		window := gateway.Monitor.Current().MediaWindow
		if window == nil || len(window.Playbacks) != 2 {
			return false
		}
		for _, p := range window.Playbacks {
			if p.WrittenFrames == nil || *p.WrittenFrames == 0 {
				return false
			}
		}
		return true
	})
	var sharedRTP topologyCapture
	sample := runTopologyBrowser(t, web, func() { sharedRTP = shared() })
	ownRTP := own()
	sharedRTP.check(t, sample.Shared)
	ownRTP.check(t, sample.Own)
	if camera.plays.Load() != 1 {
		t.Fatalf("expected one shared RTSP PLAY, got %d", camera.plays.Load())
	}
	if err := camera.waitForNoSessions(12 * time.Second); err != nil {
		t.Fatal(err)
	}
	waitAssetLive(t, "media subscriptions or encoder still active", 5*time.Second, func() bool {
		limit := gateway.FilterLimitStatus()
		if limit.Active != 0 || limit.Waiting != 0 {
			return false
		}
		processes := gateway.ProcessingStatus()
		if len(processes) != 1 || processes[0].PID != 0 || processes[0].State != "idle" || processes[0].Starts != 1 {
			return false
		}
		snapshot := gateway.Monitor.Current()
		if len(snapshot.Playbacks) != 2 || snapshot.MediaWindow == nil || len(snapshot.MediaWindow.Playbacks) != 0 {
			return false
		}
		for _, source := range snapshot.Sources {
			if source.Sessions != 0 || source.PSQueue.QueuedFrames != 0 || source.AUQueue.QueuedFrames != 0 {
				return false
			}
		}
		return true
	})
	snapshot, err := readGBPlaybackStatus(ctx, web)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Playbacks) != 2 {
		t.Fatal("missing closed playback history")
	}
	bySource := map[string]topologyCapture{"cam": sharedRTP, "cam#door": ownRTP}
	for _, call := range snapshot.Playbacks {
		if call.ClosedMS == nil || call.Stage != "closed" || call.Recoveries != 0 || call.DTSRegressions != 0 || call.FirstVideoMS == nil {
			t.Fatalf("unexpected terminal state for %s", call.Source)
		}
		t.Logf("%s: INVITE to first write %d ms, longest write interval %d ms, queue peak %d frames", call.Source, *call.FirstVideoMS, call.MaxVideoGapMS, call.QueuePeakFrames)
		capture := bySource[call.Source]
		capture.check(t, call)
		delete(bySource, call.Source)
		if uint64(len(capture.frames)) != call.VideoFrames {
			t.Fatalf("%s extra RTP markers after BYE", call.Source)
		}
	}
	cancel()
	peer.registrations(true)
	verifyTopologyMedia(t, sharedRTP, ownRTP)
}

// Chromium returns the checked counters before the test ends the selected
// Catalog call. The next real monitor refresh must keep the other call live.
type topologyBrowserSample struct {
	Shared, Own                             status.Playback
	WindowMS, RSSMiB                        float64
	CPUPercent                              *float64
	Input, Encoded, SharedFrames, OwnFrames int
}

func runTopologyBrowser(t *testing.T, web *Server, releaseShared func()) topologyBrowserSample {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", filepath.Join("..", "..", "scripts", "gb-topology-live-smoke.cjs"))
	cmd.Env = append(browserProcessEnv(), "STREAMBRIDGE_LIVE_URL="+web.Address(), "STREAMBRIDGE_LIVE_CODE="+web.code,
		"STREAMBRIDGE_VIEWER_CODE="+web.readOnlyCode, "STREAMBRIDGE_TEST_BROWSER="+firstNonEmpty(os.Getenv("STREAMBRIDGE_TEST_BROWSER"), os.Getenv("BROWSER")))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
	}()
	var sample topologyBrowserSample
	decodeErr := json.NewDecoder(io.LimitReader(out, 4096)).Decode(&sample)
	if decodeErr == nil {
		releaseShared()
	}
	if err := cmd.Wait(); err != nil || decodeErr != nil {
		safe := strings.NewReplacer(web.code, "[redacted]", web.readOnlyCode, "[redacted]")
		t.Fatalf("live Chromium: %v (sample %v)\n%s", err, decodeErr, safe.Replace(stderr.String()))
	}
	t.Logf("%.3f ms window: input=%d encoded=%d shared=%d independent=%d, encoder RSS %.2f MiB", sample.WindowMS, sample.Input, sample.Encoded, sample.SharedFrames, sample.OwnFrames, sample.RSSMiB)
	if sample.CPUPercent != nil {
		t.Logf("encoder CPU %.1f%% of a core", *sample.CPUPercent)
	}
	return sample
}

func topologyCamera(t *testing.T) (string, *directorCamera) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "cmd", "gateway", "testdata", "virtual-source.h264"))
	if err != nil {
		t.Fatal(err)
	}
	video := &format.H264{PayloadTyp: 96, PacketizationMode: 1}
	var units [][][]byte
	for _, nalu := range splitAnnexBNALUs(data) {
		switch nalu[0] & 31 {
		case 9:
			units = append(units, nil)
			continue
		case 7:
			video.SPS = nalu
		case 8:
			video.PPS = nalu
		case 1, 5:
		default:
			continue
		}
		if len(units) == 0 {
			t.Fatal("expected access unit delimiters in the embedded camera fixture")
		}
		units[len(units)-1] = append(units[len(units)-1], nalu)
	}
	return startDirectorCamera(t, video, units)
}

type topologyRegistrar struct {
	t       *testing.T
	conn    *net.UDPConn
	address *net.UDPAddr
}

func (p topologyRegistrar) send(m sip.Message) {
	p.t.Helper()
	if _, err := p.conn.WriteToUDP([]byte(m.String()), p.address); err != nil {
		p.t.Fatal(err)
	}
}

func (p topologyRegistrar) read() sip.Message {
	p.t.Helper()
	if err := p.conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		p.t.Fatal(err)
	}
	var data [8192]byte
	n, from, err := p.conn.ReadFromUDP(data[:])
	if err != nil || from.String() != p.address.String() {
		p.t.Fatalf("unexpected loopback SIP peer: %v", err)
	}
	m, err := sip.ParseMessage(data[:n])
	if err != nil {
		p.t.Fatal(err)
	}
	return m
}

func (p topologyRegistrar) registrations(stop bool) {
	p.t.Helper()
	users := map[string]bool{"parent-id": true, "door-id": true}
	for range 2 {
		m, ok := p.read().(*sip.Request)
		if !ok || m.Method != sip.REGISTER || !users[m.From().Address.User] {
			p.t.Fatalf("unexpected registration, shutdown=%v", stop)
		}
		if expires := m.GetHeader("Expires"); expires == nil || (expires.Value() == "0") != stop {
			p.t.Fatalf("unexpected registration lifetime, shutdown=%v", stop)
		}
		delete(users, m.From().Address.User)
		p.send(sip.NewResponseFromRequest(m, 200, "OK", nil))
	}
}

func (p topologyRegistrar) request(method sip.RequestMethod, device, channel, tag string, seq uint32) *sip.Request {
	req := sip.NewRequest(method, sip.Uri{Scheme: "sip", User: device, Host: "127.0.0.1", Port: p.address.Port})
	req.AppendHeader(sip.NewHeader("Via", "SIP/2.0/UDP "+p.conn.LocalAddr().String()+";branch="+sip.GenerateBranch()+";rport"))
	req.AppendHeader(sip.NewHeader("From", "<sip:registrar@example>;tag=topology"))
	to := "<sip:" + channel + "@example>"
	if tag != "" {
		to += ";tag=" + tag
	}
	req.AppendHeader(sip.NewHeader("To", to))
	req.AppendHeader(sip.NewHeader("Call-ID", channel))
	req.AppendHeader(&sip.CSeqHeader{SeqNo: seq, MethodName: method})
	req.SetBody(nil)
	return req
}

func (p topologyRegistrar) catalog() {
	query := p.request(sip.MESSAGE, "parent-id", "parent-id", "", 1)
	query.AppendHeader(sip.NewHeader("Content-Type", "Application/MANSCDP+xml"))
	query.SetBody([]byte("<Query><CmdType>Catalog</CmdType><SN>1</SN><DeviceID>parent-id</DeviceID></Query>"))
	p.send(query)
	var body []byte
	var accepted bool
	for range 2 {
		switch m := p.read().(type) {
		case *sip.Response:
			accepted = m.StatusCode == 200 && m.CSeq().MethodName == sip.MESSAGE
		case *sip.Request:
			if m.Method != sip.MESSAGE {
				p.t.Fatal("missing Catalog reply")
			}
			body = m.Body()
			p.send(sip.NewResponseFromRequest(m, 200, "OK", nil))
		}
	}
	var catalog struct {
		DeviceID string
		SumNum   int
		IDs      []string `xml:"DeviceList>Item>DeviceID"`
	}
	if !accepted || xml.Unmarshal(body, &catalog) != nil || catalog.DeviceID != "parent-id" || catalog.SumNum != 2 || strings.Join(catalog.IDs, ",") != "primary-channel,shared-channel" {
		p.t.Fatal("parent Catalog did not distinguish shared and independent channels")
	}
}

func (p topologyRegistrar) openDialog(device, channel, sdp string) func() {
	p.t.Helper()
	invite := p.request(sip.INVITE, device, channel, "", 42)
	invite.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	invite.SetBody([]byte(sdp))
	response := func(method sip.RequestMethod, code int) *sip.Response {
		m, ok := p.read().(*sip.Response)
		if !ok || m.StatusCode != code || m.CallID().Value() != channel || m.CSeq().MethodName != method {
			p.t.Fatalf("missing %s %d for %s", method, code, channel)
		}
		return m
	}
	p.send(invite)
	response(sip.INVITE, 100)
	tag, _ := response(sip.INVITE, 200).To().Params.Get("tag")
	if tag == "" {
		p.t.Fatal("missing dialog tag")
	}
	p.send(p.request(sip.ACK, device, channel, tag, 42))
	return func() {
		p.t.Helper()
		p.send(p.request(sip.BYE, device, channel, tag, 43))
		response(sip.BYE, 200)
	}
}

func (p topologyRegistrar) invite(device, channel string, ssrc uint32) func() topologyCapture {
	p.t.Helper()
	receiver := workflowGBSocket(p.t)
	bye := p.openDialog(device, channel, fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d RTP/AVP 96\r\na=rtpmap:96 PS/90000\r\na=recvonly\r\ny=%010d\r\n", receiver.LocalAddr().(*net.UDPAddr).Port, ssrc))
	ready := make(chan struct{})
	done := make(chan topologyCapture, 1)
	go func() {
		var capture topologyCapture
		capture.err = capture.receive(receiver, ssrc, ready)
		done <- capture
	}()
	select {
	case <-ready:
	case result := <-done:
		p.t.Fatalf("%s early RTP failure: %v", channel, result.err)
	case <-time.After(7 * time.Second):
		p.t.Fatalf("%s did not produce five frames", channel)
	}
	return func() topologyCapture {
		bye()
		if err := receiver.SetReadDeadline(time.Now().Add(250 * time.Millisecond)); err != nil {
			p.t.Fatal(err)
		}
		capture := <-done
		if !errors.Is(capture.err, os.ErrDeadlineExceeded) {
			p.t.Fatalf("%s capture: %v", channel, capture.err)
		}
		return capture
	}
}

type topologyFrame struct {
	pts uint32
	end int
	at  time.Time
}

type topologyCapture struct {
	ps     []byte
	frames []topologyFrame
	err    error
}

func (c *topologyCapture) receive(conn io.Reader, ssrc uint32, ready chan<- struct{}) error {
	var raw [2048]byte
	var sequence uint16
	for {
		n, err := conn.Read(raw[:])
		if err != nil {
			return err
		}
		var packet rtp.Packet
		if err := packet.Unmarshal(raw[:n]); err != nil || packet.SSRC != ssrc || packet.PayloadType != 96 {
			return errors.New("unexpected RTP payload type or SSRC")
		}
		if len(c.ps) > 0 && packet.SequenceNumber != sequence+1 {
			return errors.New("RTP sequence gap")
		}
		if len(c.ps)+len(packet.Payload) > 2<<20 || len(c.frames) >= 512 {
			return errors.New("receiver capture budget exceeded")
		}
		sequence = packet.SequenceNumber
		c.ps = append(c.ps, packet.Payload...)
		if packet.Marker {
			c.frames = append(c.frames, topologyFrame{packet.Timestamp, len(c.ps), time.Now()})
			if len(c.frames) == 5 {
				close(ready)
			}
		}
	}
}

func (c topologyCapture) check(t *testing.T, call status.Playback) {
	t.Helper()
	if call.VideoFrames < 5 || call.VideoFrames > uint64(len(c.frames)) {
		t.Fatalf("%s gateway wrote %d, received %d frames", call.Source, call.VideoFrames, len(c.frames))
	}
	frame := c.frames[call.VideoFrames-1]
	if frame.pts != call.VideoPTS90k || uint64(frame.end) != call.Bytes {
		t.Fatalf("%s status does not identify its receiver's RTP timestamp and PS byte count", call.Source)
	}
}

func verifyTopologyMedia(t *testing.T, a, b topologyCapture) {
	t.Helper()
	shared := make(map[uint32][]byte, len(a.frames))
	common := 0
	for i, capture := range []topologyCapture{a, b} {
		var maxGap time.Duration
		start := 0
		for j, frame := range capture.frames {
			if j > 0 {
				last := capture.frames[j-1]
				if frame.pts-last.pts != 90000/5 {
					t.Fatalf("receiver %d PTS step %d at frame %d", i, frame.pts-last.pts, j)
				}
				maxGap = max(maxGap, frame.at.Sub(last.at))
			}
			payload := capture.ps[start:frame.end]
			if i == 0 {
				shared[frame.pts] = payload
			} else if expected, ok := shared[frame.pts]; ok {
				if !bytes.Equal(payload, expected) {
					t.Fatal("the two virtual channel routes did not deliver the same PS frame")
				}
				common++
			} else if frame.pts <= a.frames[len(a.frames)-1].pts {
				t.Fatal("independent stream has an unmatched frame before parent BYE")
			}
			start = frame.end
		}
		if maxGap > time.Second {
			t.Fatalf("receiver %d stalled for %v", i, maxGap)
		}
		decodeTopology(t, capture.ps[:start], "160x100", len(capture.frames))
		t.Logf("receiver %d: %d frames, %d PS bytes, longest RTP marker interval %v", i, len(capture.frames), start, maxGap.Round(time.Microsecond))
	}
	if common < 20 || len(b.frames)-common < 5 {
		t.Fatalf("insufficient shared or post-BYE frames: common=%d, independent=%d", common, len(b.frames))
	}
	t.Logf("%d identical PS frames at equal RTP timestamps, %d more after parent BYE; one PLAY, one encoder, two deregistrations, idle queues", common, len(b.frames)-common)
}

func decodeTopology(t *testing.T, ps []byte, size string, count int) int {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-xerror", "-threads", "1", "-f", "mpeg", "-i", "pipe:0", "-an", "-vsync", "0", "-threads", "1", "-f", "framemd5", "pipe:1")
	cmd.Stdin = bytes.NewReader(ps)
	output, err := cmd.Output()
	if err != nil || !bytes.Contains(output, []byte("#dimensions 0: "+size)) {
		t.Fatalf("decode %s PS: %v", size, err)
	}
	var previous string
	unique := make(map[string]bool)
	var frames int
	for line := range strings.SplitSeq(string(output), "\n") {
		if line == "" || line[0] == '#' {
			continue
		}
		hash := strings.TrimSpace(line[strings.LastIndexByte(line, ',')+1:])
		if hash == previous || len(hash) != 32 {
			t.Fatalf("invalid or frozen decoded image at frame %d", frames)
		}
		previous = hash
		unique[hash] = true
		frames++
	}
	if frames != count {
		t.Fatalf("decoded %d of %d RTP frames", frames, count)
	}
	return len(unique)
}
