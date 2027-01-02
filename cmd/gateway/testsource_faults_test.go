//go:build !lite && !liteweb

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
)

func TestRTSPFaultLimits(t *testing.T) {
	for _, bad := range []string{"", "1:video-loss", "-2:reorder", "18001:reorder", "2:unknown", "3:audio-loss:",
		"2:jump", "2:jump:0s", "2:jump:10.1s", "2:jump:-10001ms", "2:jump:5us", "2:offline:99ms",
		"2:offline:31s", "2:offline:-1s", "2:offline:1s:any", strings.Repeat("0", 60) + "2:reorder"} {
		var plan virtualRTSPPlan
		if plan.add(bad) == nil || len(plan) != 0 {
			t.Fatalf("accepted malformed fault %q", bad)
		}
	}
	var plan virtualRTSPPlan
	for i := range maxVirtualRTSPFaults {
		if err := plan.add(fmt.Sprintf("%d:reorder", i+2)); err != nil {
			t.Fatal(err)
		}
	}
	if plan.add("18000:jump:100ms") == nil {
		t.Fatal("too many faults accepted")
	}
	plan = nil
	for _, spec := range []string{"2:audio-loss", "3:video-loss", "4:reorder", "5:offline:30s", "6:jump:-10s", "18000:jump:+10s"} {
		if err := plan.add(spec); err != nil {
			t.Fatal(err)
		}
	}
	if plan.add("18000:audio-loss") == nil || plan.add("3:video-loss") == nil {
		t.Fatal("duplicate or out-of-order position accepted")
	}
	if err := plan.validate("127.0.0.1:0", "[::1]:0", time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--rtsp-fault", "2:audio-loss"},
		{"--rtsp-listen", "0.0.0.0:0", "--rtsp-fault", "2:video-loss"},
		{"--rtsp-listen", "127.0.0.1:0", "--listen", "0.0.0.0:0", "--rtsp-fault", "2:reorder"},
		{"--rtsp-listen", "127.0.0.1:0", "--rtsp-duration", "2s"},
		{"--rtsp-listen", "127.0.0.1:0", "--rtsp-fault", "3:offline:900ms", "--rtsp-duration", "1s"},
		{"--rtsp-listen", "127.0.0.1:0", "--rtsp-fault", "2:jump:1s", "--rtsp-duration", "61m"},
	} {
		if err := runTestSource(args); err == nil {
			t.Fatalf("accepted unbounded drill %v", args)
		}
	}
}

func startDrill(t *testing.T, script ...string) (*virtualRTSPSource, string) {
	t.Helper()
	var plan virtualRTSPPlan
	for _, spec := range script {
		if err := plan.add(spec); err != nil {
			t.Fatal(err)
		}
	}
	token, err := newTestSourceToken()
	if err != nil {
		t.Fatal(err)
	}
	cam, err := startVirtualRTSPSource("127.0.0.1:0", token, plan...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cam.Close)
	return cam, token
}

func TestRTSPFaultWireAndIdle(t *testing.T) {
	cam, token := startDrill(t, "2:audio-loss", "3:video-loss", "4:reorder", "5:jump:+500ms", "6:jump:-1s")
	address := "rtsp://" + cam.Addr() + "/" + virtualRTSPPath
	client := newVirtualTestRTSPClient(t, address, token)
	var reportedLoss uint64
	client.OnPacketsLost = func(n uint64) { reportedLoss += n }
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	desc, _, err := client.Describe(parseVirtualTestURL(t, address))
	if err != nil {
		t.Fatal(err)
	}
	var video *format.H264
	var pcma *format.G711
	vm := desc.FindFormat(&video)
	am := desc.FindFormat(&pcma)
	if vm == nil || am == nil || pcma.MULaw || pcma.SampleRate != 8000 || pcma.ChannelCount != 1 {
		t.Fatal("expected H264 and mono PCMA")
	}
	if err := client.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		t.Fatal(err)
	}
	time.Sleep(220 * time.Millisecond)
	if stats := cam.drillStatus(); stats.Frame != 0 || stats.Applied != 0 || stats.Playing != 0 || stats.Sessions != 1 {
		t.Fatalf("script advanced during SETUP: %+v", stats)
	}
	type header struct {
		seq    uint16
		ts     uint32
		marker bool
	}
	var audio, picture []header
	ready := make(chan struct{}, 1)
	client.OnPacketRTP(am, pcma, func(p *rtp.Packet) {
		if len(audio) < 40 {
			audio = append(audio, header{p.SequenceNumber, p.Timestamp, p.Marker})
		}
	})
	client.OnPacketRTP(vm, video, func(p *rtp.Packet) {
		if len(picture) < 128 {
			picture = append(picture, header{p.SequenceNumber, p.Timestamp, p.Marker})
		}
		if p.Marker && len(audio) >= 29 {
			select {
			case ready <- struct{}{}:
			default:
			}
		}
	})
	if _, err := client.Play(nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatalf("camera did not play: %+v", cam.drillStatus())
	}
	client.Close()
	waitVirtualRTSPSessions(t, cam, 0)
	stats := cam.drillStatus()
	if stats.AudioLoss != 1 || stats.VideoLoss != 1 || stats.Reordered != 1 || stats.Jumps != 2 || stats.ClockMS != -500 ||
		stats.Playing != 0 || stats.Applied != stats.Total || stats.NextFrame != 0 {
		t.Fatalf("wrong fault counters: %+v", stats)
	}
	if len(audio) < 29 || audio[5].seq-audio[4].seq != 2 || audio[5].ts-audio[4].ts != 320 ||
		int32(audio[19].ts-audio[18].ts) != 4160 || int32(audio[24].ts-audio[23].ts) != -7840 {
		t.Fatalf("wire audio gap/jump mismatch: %+v", audio)
	}
	var deltas []int16
	var stamps []uint32
	for i, pkt := range picture {
		if i > 0 && pkt.seq-picture[i-1].seq != 1 {
			deltas = append(deltas, int16(pkt.seq-picture[i-1].seq))
		}
		if pkt.marker {
			stamps = append(stamps, pkt.ts)
		}
	}
	if !slices.Equal(deltas, []int16{2, 2, -1, 2}) || len(stamps) < 7 || int32(stamps[4]-stamps[3]) != 54000 || int32(stamps[5]-stamps[4]) != -81000 {
		t.Fatalf("wire video sequence or clock mismatch: %v %v", deltas, stamps)
	}
	t.Logf("server injected 2 packet drops and 1 swapped pair, raw gortsplib TCP receiver reported loss %d", reportedLoss)
	time.Sleep(160 * time.Millisecond)
	if cam.drillStatus().Frame != stats.Frame {
		t.Fatal("script progressed without clients")
	}
	handler := newTestSourceHandler(testSourceConfig{Token: token}, &testSourceState{RTSP: cam})
	for _, tc := range []struct {
		path   string
		authed bool
		status int
	}{
		{"/telemetry.json", false, 401}, {"/health", false, 200}, {"/telemetry.json", true, 200},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		if tc.authed {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.status || strings.Contains(w.Body.String(), token) || !tc.authed && strings.Contains(w.Body.String(), "rtsp") {
			t.Fatalf("telemetry visibility %s returned %d", tc.path, w.Code)
		}
		if tc.authed {
			var decoded struct{ RTSP virtualRTSPStats }
			if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil || decoded.RTSP != stats {
				t.Fatalf("telemetry mismatch %+v: %v", decoded.RTSP, err)
			}
		}
	}
}

func TestRTSPFaultOutageCancellation(t *testing.T) {
	cam, token := startDrill(t, "5:offline:30s")
	address := "rtsp://" + cam.Addr() + "/" + virtualRTSPPath
	u := parseVirtualTestURL(t, address)
	for range 2 {
		client := newVirtualTestRTSPClient(t, address, token)
		if err := client.Start(); err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		desc, _, err := client.Describe(u)
		if err != nil {
			t.Fatal(err)
		}
		if err := client.SetupAll(desc.BaseURL, desc.Medias); err != nil {
			t.Fatal(err)
		}
		if _, err := client.Play(nil); err != nil {
			t.Fatal(err)
		}
	}
	if stats := cam.drillStatus(); stats.Playing != 2 || stats.Starts != 1 {
		t.Fatalf("clients did not share one schedule: %+v", stats)
	}
	waitVirtualRTSPSessions(t, cam, 0)
	if stats := cam.drillStatus(); !stats.Offline || stats.Outages != 1 || stats.Frame != 4 || stats.Playing != 0 {
		t.Fatalf("unexpected outage state: %+v", stats)
	}
	probe := newVirtualTestRTSPClient(t, address, token)
	if err := probe.Start(); err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	if _, res, err := probe.Describe(u); err == nil || res == nil || res.StatusCode != base.StatusServiceUnavailable {
		t.Fatal("unavailable camera must reject new authenticated requests with 503")
	}
	start := time.Now()
	cam.Close()
	if time.Since(start) > time.Second || cam.publishErr != nil {
		t.Fatal("outage prevented timely shutdown")
	}
}
