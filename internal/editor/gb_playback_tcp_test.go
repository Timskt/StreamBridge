//go:build !lite && !liteweb

package editor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"reflect"
	"runtime"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/status"
)

// Unframe RFC 4571 packets so the UDP and TCP receivers check the same SSRC,
// sequence numbers, byte counts and video timestamps.
type playbackTCPReader struct{ *bufio.Reader }

func (r playbackTCPReader) Read(dst []byte) (int, error) {
	var header [2]byte
	if _, err := io.ReadFull(r.Reader, header[:]); err != nil {
		return 0, err
	}
	size := int(binary.BigEndian.Uint16(header[:]))
	if size < 12 || size > len(dst) {
		return 0, fmt.Errorf("invalid RTP packet size %d", size)
	}
	return io.ReadFull(r.Reader, dst[:size])
}

func readTCPObservation(t *testing.T, web *Server, code string, call status.Playback) status.TCPObservation {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	query := fmt.Sprintf("/api/gb/tcp?playback_id=%d&started_unix_ms=%d", call.ID, call.StartedUnixMS)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, web.Address()+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+code)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1024))
	var result status.TCPObservation
	if err != nil || response.StatusCode != http.StatusOK || json.Unmarshal(body, &result) != nil ||
		result.PlaybackID != call.ID || result.StartedUnixMS != call.StartedUnixMS ||
		bytes.Contains(body, []byte("127.0.0.1")) || bytes.Contains(body, []byte(call.Target)) {
		t.Fatalf("invalid observation response: status %d", response.StatusCode)
	}
	return result
}

func TestGBPlaybackTCPOnWire(t *testing.T) {
	url, camera := topologyCamera(t)
	peer := topologyRegistrar{t: t, conn: workflowGBSocket(t)}
	web := startGBPlaybackEditorWith(t, func(s *Server, cfg *config.Config) {
		var err error
		peer.address, err = net.ResolveUDPAddr("udp4", cfg.SIP.ListenAddress)
		if err != nil {
			t.Fatal(err)
		}
		s.readOnlyCode = randomLocalID(t)
		source := &cfg.Sources[0]
		source.URL, source.RTSPTransport, source.IdleTimeoutSecs = url, "tcp", 1
		for i, device := range []string{"parent-id", "door-id"} {
			target := &source.Targets[i]
			target.Server, target.DeviceID = peer.conn.LocalAddr().String(), device
			target.PlaybackPaused = false
		}
	})
	peer.registrations(false)
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	const ssrc = 100000011
	bye := peer.openDialog("parent-id", "device-one", fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d TCP/RTP/AVP 96\r\na=setup:passive\r\na=rtpmap:96 PS/90000\r\ny=%010d\r\n", listener.Addr().(*net.TCPAddr).Port, ssrc))
	if err := listener.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ready := make(chan struct{})
	done := make(chan topologyCapture, 1)
	go func() {
		var captured topologyCapture
		captured.err = captured.receive(playbackTCPReader{bufio.NewReader(conn)}, ssrc, ready)
		done <- captured
	}()
	select {
	case <-ready:
	case captured := <-done:
		t.Fatalf("RTP ended before sampling: %v", captured.err)
	case <-time.After(4 * time.Second):
		t.Fatal("missing TCP playback")
	}
	var call status.Playback
	waitAssetLive(t, "connected TCP call absent from status", 3*time.Second, func() bool {
		rows := web.snapshot().Playbacks
		if len(rows) != 1 || rows[0].VideoFrames < 5 {
			return false
		}
		call = rows[0]
		return true
	})
	stale := call
	stale.StartedUnixMS++
	if sample := readTCPObservation(t, web, web.code, stale); sample.State != "inactive" || sample.Socket != nil {
		t.Fatal("different INVITE received a socket observation")
	}
	first := readTCPObservation(t, web, web.readOnlyCode, call)
	if first.SampledUnixMS < call.StartedUnixMS || first.State != "sampled" && first.State != "unavailable" ||
		(first.State == "sampled") != (first.Socket != nil) || runtime.GOOS == "linux" && first.Socket == nil {
		t.Fatalf("unexpected live TCP observation: %s", first.State)
	}
	if again := readTCPObservation(t, web, web.code, call); !reflect.DeepEqual(first, again) {
		t.Fatal("observation was not reused across authorized readers")
	}
	browser := os.Getenv("STREAMBRIDGE_GB_PLAYBACK_BROWSER") == "1"
	if browser {
		runGBPlaybackBrowser(t, web, "--tcp")
	}
	waitAssetLive(t, "media stopped advancing after sampling", 3*time.Second, func() bool {
		rows := web.snapshot().Playbacks
		return len(rows) == 1 && rows[0].ID == call.ID && rows[0].VideoFrames >= call.VideoFrames+5
	})
	bye()
	if sample := readTCPObservation(t, web, web.code, call); sample.State != "inactive" || sample.Socket != nil {
		t.Fatal("cached TCP data remained available after BYE")
	}
	var captured topologyCapture
	select {
	case captured = <-done:
		if !errors.Is(captured.err, io.EOF) {
			t.Fatalf("TCP receiver: %v", captured.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("TCP receiver still active after BYE")
	}
	if err := camera.waitForNoSessions(4 * time.Second); err != nil {
		t.Fatal(err)
	}
	waitAssetLive(t, "BYE did not release the playback", 3*time.Second, func() bool {
		rows := web.snapshot().Playbacks
		if len(rows) != 1 || rows[0].ID != call.ID || rows[0].Reason != "bye" {
			return false
		}
		call = rows[0]
		return true
	})
	captured.check(t, call)
	if call.VideoFrames != uint64(len(captured.frames)) || camera.plays.Load() != 1 || call.Queue.QueuedFrames != 0 {
		t.Fatal("extra received frames, RTSP pulls or queued media")
	}
	var maxGap time.Duration
	for i := 1; i < len(captured.frames); i++ {
		prev, current := captured.frames[i-1], captured.frames[i]
		if step := current.pts - prev.pts; step != 9000 {
			t.Fatalf("RTP timestamp step %d at frame %d", step, i)
		}
		maxGap = max(maxGap, current.at.Sub(prev.at))
	}
	if maxGap > time.Second {
		t.Fatalf("TCP receiver stalled for %v", maxGap)
	}
	if browser {
		unique := decodeTopology(t, captured.ps, "320x180", len(captured.frames))
		if unique < 10 {
			t.Fatalf("only %d different pictures at TCP receiver", unique)
		}
		t.Logf("TCP decoded all %d frames, %d distinct, max gap %v", len(captured.frames), unique, maxGap)
	}
	t.Logf("%s, one PLAY, %d frames, longest write gap %d ms, EOF and idle after BYE", first.State, call.VideoFrames, call.MaxVideoGapMS)
}
