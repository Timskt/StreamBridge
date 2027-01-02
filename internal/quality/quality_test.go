package quality

import (
	"math"
	"reflect"
	"strings"
	"testing"

	"streambridge/internal/filter"
	"streambridge/internal/status"
)

func TestBrowserCaveat(t *testing.T) {
	source := status.Source{Video: status.Video{Codec: "H265", Profile: 2, Depth: 10, Width: 3840, Height: 2160}}
	findings := Analyze(source)
	if len(findings) != 1 || findings[0].Code != "browser_codec" || findings[0].Severity != Info || findings[0].Target != "" {
		t.Fatalf("unexpected findings: %+v", findings)
	}
	for _, word := range []string{"HEVC", "Main 10", "3840×2160", "部分浏览器", "若平台透传"} {
		if !strings.Contains(findings[0].Message, word) {
			t.Errorf("missing %q: %s", word, findings[0].Message)
		}
	}
	for _, v := range []status.Video{{Codec: "H264", Depth: 10}, {Codec: "H265", Depth: 8}} {
		if got := Analyze(status.Source{Video: v}); len(got) != 1 || got[0].Code != "browser_codec" {
			t.Errorf("no caveat for %+v", v)
		}
	}
}

func TestLowFPSLongGOP(t *testing.T) {
	source := status.Source{State: "streaming", Video: status.Video{Codec: "H264", Depth: 8, GOP: 5}, Flow: status.Flow{FPS: 0.5}, MaxInputGapMS: 2700, LastFrameSeconds: 2,
		Targets: []status.Target{{Sessions: 1, VideoGap: 2, MaxVideoGapMS: 2600}}}
	got := Analyze(source)
	if len(got) != 1 || got[0].Code != "long_gop" || !strings.Contains(got[0].Message, "10.0 秒") {
		t.Fatalf("unexpected findings: %+v", got)
	}
	for _, fps := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		source.FPS = fps
		if got := Analyze(source); len(got) > 0 {
			t.Errorf("inferred long GOP with fps=%v: %+v", fps, got)
		}
	}
}

func TestHealthyAndIntentionallyLimitedTargets(t *testing.T) {
	s := status.Source{State: "streaming", Video: status.Video{Codec: "H264", Width: 1920, Height: 1080, Depth: 8, GOP: 50}, Flow: status.Flow{FPS: 25}, MaxInputGapMS: 200,
		Targets: []status.Target{
			{State: "registered", VideoGap: 30, LastSentSeconds: 40, MaxVideoGapMS: 60000},
			{State: "registered", Sessions: 1, Flow: status.Flow{FPS: 25, ConnectedSeconds: 60}},
			{State: "registered", Sessions: 1, Flow: status.Flow{FPS: 3, ConnectedSeconds: 60}, QueuedFrames: 12, Filter: "low-rate"},
			{State: "registered", Sessions: 2, Flow: status.Flow{FPS: 8, ConnectedSeconds: 60}, QueuedFrames: 10},
			{State: "registered", Sessions: 1, Flow: status.Flow{FPS: 8, ConnectedSeconds: 1}, QueuedFrames: 10},
		}}
	if got := Analyze(s); len(got) > 0 {
		t.Fatalf("false positive: %+v", got)
	}
	if n := testing.AllocsPerRun(20, func() { Analyze(s) }); n != 0 {
		t.Errorf("healthy sample allocated %.1f times", n)
	}
}

func TestInputHistory(t *testing.T) {
	s := status.Source{State: "streaming", Flow: status.Flow{FPS: 25}, MaxInputGapMS: 2400, LostPackets: 2, Overflows: 3, OversizedFrames: 4}
	var codes []string
	for _, f := range Analyze(s) {
		if f.Severity != Info || f.Target != "" || f.Message == "" {
			t.Errorf("history incorrectly reported as a current failure: %+v", f)
		}
		codes = append(codes, f.Code)
	}
	if !reflect.DeepEqual(codes, []string{"input_gap", "packet_loss", "queue_overflow", "oversized_frame"}) {
		t.Fatal(codes)
	}
	s.LastFrameSeconds = 7
	if got := Analyze(s); got[0].Code != "input_stalled" || got[0].Severity != Warning {
		t.Fatalf("missing current input stall: %+v", got)
	}
}

func TestTargetStallAndFirstFrameWait(t *testing.T) {
	s := status.Source{Flow: status.Flow{FPS: 25}, Targets: []status.Target{
		{ID: "joining", DeviceID: "a", Sessions: 1, FirstFrameWait: 7},
		{ID: "started", DeviceID: "b", Sessions: 1, VideoGap: 7, MaxVideoGapMS: 15000},
		{ID: "slow", DeviceID: "c", Sessions: 1, Flow: status.Flow{FPS: 6, RateSampled: true, ConnectedSeconds: 15}, QueuedFrames: 15},
		{ID: "recovered", DeviceID: "d", Sessions: 1, MaxVideoGapMS: 3200},
	}}
	got := Analyze(s)
	if len(got) != 4 {
		t.Fatalf("unexpected findings: %+v", got)
	}
	for i, code := range []string{"first_frame_wait", "output_stalled", "output_slow", "output_gap"} {
		f := got[i]
		if f.Code != code || f.Target != s.Targets[i].ID || f.Device != s.Targets[i].DeviceID || f.Message == "" || (f.Severity == Warning) != (i < 3) {
			t.Errorf("wrong target finding: %+v", f)
		}
	}
}

func TestTargetRatesDoNotMeasureEncoderThroughput(t *testing.T) {
	base := status.Source{Flow: status.Flow{FPS: 25}, Targets: []status.Target{
		{ID: "filtered", Filter: "denoise", FilterFPS: 20, Sessions: 1, QueuedFrames: 12,
			Flow: status.Flow{FPS: 8, RateSampled: true, ConnectedSeconds: 20}},
		{ID: "shared-catalog", VirtualChannels: []string{"zoom"}, Sessions: 1, QueuedFrames: 12,
			Flow: status.Flow{FPS: 8, RateSampled: true, ConnectedSeconds: 20}},
	}}
	if got := Analyze(base); len(got) != 0 {
		t.Fatalf("low write rate was attributed to the wrong branch: %+v", got)
	}
	base.Targets[0].FPS, base.Targets[0].VideoGap = 0.1, 6
	got := Analyze(base)
	if len(got) != 1 || got[0].Code != "output_stalled" || got[0].Target != "filtered" {
		t.Fatalf("low write rate prevented stall detection: %+v", got)
	}
}

func TestProcessingRateUsesBranchInputAndActualCap(t *testing.T) {
	branch := filter.ProcessingStatus{State: "encoding", InputFPS: 25, OutputFPS: 8, FPSLimit: 20}
	if _, ok := AnalyzeProcessing("cam", "main", branch); ok {
		t.Fatal("warned before the first complete sample")
	}
	branch.RateSampled = true
	finding, ok := AnalyzeProcessing("cam", "main", branch)
	if !ok || finding.Code != "rendition_slow" || finding.Filter != "main" || finding.Target != "" ||
		!strings.Contains(finding.Message, "产出 8.0 帧/秒，预期约 20.0") {
		t.Fatalf("invalid branch finding: %+v", finding)
	}
	branch.FPSLimit = 8
	if _, ok := AnalyzeProcessing("cam", "main", branch); ok {
		t.Fatal("warned about a branch intentionally capped below the source rate")
	}
	branch.FPSLimit, branch.OutputFPS = 0, 0
	finding, ok = AnalyzeProcessing("cam#zoom", "", branch)
	if !ok || finding.Filter != "" || finding.Target != "" || !strings.Contains(finding.Message, "cam#zoom 本次采样产出 0.0") {
		t.Fatalf("did not observe a stalled virtual branch: %+v", finding)
	}
	branch.State = "waiting_keyframe"
	if _, ok := AnalyzeProcessing("cam#zoom", "", branch); ok {
		t.Fatal("used encoder throughput guidance while waiting for a keyframe")
	}
}
