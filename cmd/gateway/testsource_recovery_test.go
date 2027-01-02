//go:build !lite && !liteweb

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"streambridge/internal/media"
	"streambridge/internal/source"
)

// Run the real command handler in another process. The temporary test token
// never appears in the command line, fixtures, diagnostics or test output.
func TestRTSPFaultSourceRecovery(t *testing.T) {
	const child = "STREAMBRIDGE_TEST_DRILL_PROCESS"
	if os.Getenv(child) == "1" {
		if err := run([]string{"test-source", "--listen", "127.0.0.1:0", "--rtsp-listen", "127.0.0.1:0", "--rtsp-duration", "5s",
			"--rtsp-fault", "3:audio-loss", "--rtsp-fault", "5:jump:+250ms", "--rtsp-fault", "8:video-loss",
			"--rtsp-fault", "15:reorder", "--rtsp-fault", "24:offline:300ms", "--rtsp-fault", "26:jump:-10ms"}); err != nil {
			t.Fatal(err)
		}
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRTSPFaultSourceRecovery$")
	cmd.Env = append(os.Environ(), child+"=1")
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
	lines := bufio.NewScanner(out)
	read := func(prefix string) string {
		t.Helper()
		if !lines.Scan() || !strings.HasPrefix(lines.Text(), prefix) {
			t.Fatal("missing test source startup information")
		}
		return strings.TrimPrefix(lines.Text(), prefix)
	}
	httpAddr := strings.TrimSuffix(read("test source http://"), "/stream.mjpg")
	token := read("test source token ")
	rtspAddr, _, _ := strings.Cut(read("test RTSP drill "), " ")
	for _, addr := range []string{httpAddr, rtspAddr} {
		host, _, err := net.SplitHostPort(addr)
		if err != nil || host != "127.0.0.1" {
			t.Fatal("expected loopback listeners")
		}
	}
	address := &url.URL{Scheme: "rtsp", Host: rtspAddr, Path: "/" + virtualRTSPPath, User: url.UserPassword(virtualRTSPUsername, token)}
	input := &source.RTSPSource{URL: address.String(), Transport: "tcp", ReadTimeout: 3 * time.Second, MinDelay: 30 * time.Millisecond,
		MaxDelay: 60 * time.Millisecond, Fanout: media.NewFanout(32)}
	pull, stop := context.WithCancel(ctx)
	defer stop()
	reader := input.Fanout.Subscribe(pull)
	defer reader.Stop()
	done := make(chan error, 1)
	go func() { done <- input.Run(pull) }()
	var ps bytes.Buffer
	var pts []uint32
	var random []int
	var gap, first, reconnectGap time.Duration
	var last time.Time
	start := time.Now()
	var audio int
	var lastAudio uint32
	var maxLead int32
	for frame := range reader.Frames(pull) {
		ps.Write(frame.Payload)
		if frame.Codec == media.CodecG711A {
			if len(pts) == 0 || !bytes.HasSuffix(frame.Payload, bytes.Repeat([]byte{0xd5}, 160)) {
				t.Fatal("expected complete PCMA packets after the initial IDR")
			}
			delta := frame.Timestamp90k - lastAudio
			if audio == 10 && delta != 3600 || audio == 19 && delta != 24300 {
				t.Fatalf("unexpected PCMA clock at packet %d: delta %d", audio, delta)
			}
			lastAudio = frame.Timestamp90k
			maxLead = max(maxLead, int32(lastAudio-pts[len(pts)-1]))
			audio++
			continue
		}
		if frame.Codec != media.CodecH264 || !frame.Marker {
			t.Fatal("unexpected PS codec or marker")
		}
		now := time.Now()
		if last.IsZero() {
			first = now.Sub(start)
		} else {
			gap = max(gap, now.Sub(last))
			if len(pts) == 14 {
				reconnectGap = now.Sub(last)
			}
		}
		last = now
		pts = append(pts, frame.Timestamp90k)
		if frame.Random {
			random = append(random, len(pts))
		}
		if len(pts) == 18 {
			break
		}
	}
	stop()
	reader.Stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("source deadline after %d frames", len(pts))
	}
	var stats virtualRTSPStats
	deadline := time.Now().Add(time.Second)
	for {
		stats = fetchDrillTelemetry(t, ctx, httpAddr, token)
		if stats.Sessions == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	received := input.Snapshot()
	t.Logf("source: %d video, %d PCMA, IDRs %v, %d retries, receiver lost %d, stats %+v", len(pts), audio, random, received.Retries, received.LostPackets, stats)
	t.Logf("first IDR %v, max gap %v, disconnect gap %v, max audio lead %.2fms", first, gap, reconnectGap, float64(maxLead)/90)
	if stats.Sessions != 0 || stats.Playing != 0 || stats.Starts != 2 || stats.Offline || stats.Outages != 1 || stats.Recoveries != 1 || stats.Applied != 6 ||
		stats.VideoLoss != 1 || stats.AudioLoss != 1 || stats.Reordered != 1 || stats.Jumps != 2 || stats.ClockMS != 240 ||
		received.Retries < 1 || received.LostPackets != 2 || input.Fanout.Active() || !slices.Equal(random, []int{1, 8, 12, 15}) || len(pts) != 18 {
		t.Fatalf("unexpected recovery: timestamps %v", pts)
	}
	if pts[2]-pts[1] != 9000 || pts[4]-pts[3] != 31500 || pts[16]-pts[15] != 8100 || audio != 84 ||
		reconnectGap < 300*time.Millisecond || gap < 600*time.Millisecond || gap > 2*time.Second || maxLead > 18000 {
		t.Fatalf("unexpected timeline: %v", pts)
	}
	for i := 1; i < len(pts); i++ {
		if int32(pts[i]-pts[i-1]) <= 0 {
			t.Fatalf("timeline regressed at %d", i)
		}
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("test-source duration did not shut down: %v", err)
	}
	for _, addr := range []string{httpAddr, rtspAddr} {
		if conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond); err == nil {
			conn.Close()
			t.Fatal("listener still active after exit")
		}
	}
	t.Run("decoded", func(t *testing.T) {
		ff, err := exec.LookPath("ffmpeg")
		if err != nil {
			t.Skip("FFmpeg unavailable for pixel comparison")
		}
		ref := drillDecodedFrames(t, ff, "h264", virtualSourceFixture)
		got := drillDecodedFrames(t, ff, "mpeg", ps.Bytes())
		want := slices.Concat(ref[:7], ref[10:14], ref[20:23], ref[:4])
		if !slices.Equal(got, want) || len(slices.Compact(got)) != len(want) {
			t.Fatalf("unexpected recovery pixels for %d frames", len(got))
		}
		t.Logf("FFmpeg: %d consecutive changing pictures matched reference", len(want))
	})
}

func fetchDrillTelemetry(t *testing.T, ctx context.Context, address, token string) virtualRTSPStats {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/telemetry.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var data struct{ RTSP virtualRTSPStats }
	if err := json.NewDecoder(res.Body).Decode(&data); err != nil || res.StatusCode != http.StatusOK {
		t.Fatal("no drill telemetry")
	}
	return data.RTSP
}

func drillDecodedFrames(t *testing.T, ff, codec string, data []byte) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ff, "-v", "error", "-threads", "1", "-f", codec, "-i", "pipe:0",
		"-map", "0:v:0", "-threads", "1", "-vsync", "0", "-f", "framemd5", "pipe:1")
	cmd.Stdin = bytes.NewReader(data)
	var log bytes.Buffer
	cmd.Stderr = &log
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("decode %s: %v %s", codec, err, log.String())
	}
	var frames []string
	for line := range strings.SplitSeq(string(output), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			frames = append(frames, line[strings.LastIndexByte(line, ',')+1:])
		}
	}
	if len(frames) == 0 || codec == "h264" && len(frames) != 30 {
		t.Fatalf("decoded %d %s frames", len(frames), codec)
	}
	return frames
}
