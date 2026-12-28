package app

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"

	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
	"streambridge/internal/source"
)

func filterPreviewGateway(t *testing.T) (*Gateway, *media.Fanout, context.CancelFunc) {
	t.Helper()
	inputContext, cancelInput := context.WithCancel(context.Background())
	inputFanout := media.NewLimitedFanout(media.Limits{QueueSize: 64, MaxSessions: 4})
	in := &input{
		cfg:    config.Source{ID: "camera", QueueSize: 64, MaxSessions: 4},
		source: &source.RTSPSource{ID: "camera", Fanout: inputFanout},
		ctx:    inputContext,
	}
	gateway := &Gateway{
		ctx:           inputContext,
		inputs:        map[string]*input{"camera": in},
		filterLimiter: filter.NewLimiter(1),
		cfg:           &config.Config{Sources: []config.Source{{ID: "camera"}}},
	}
	t.Cleanup(cancelInput)
	return gateway, inputFanout, cancelInput
}

func waitPreviewCondition(t *testing.T, name string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", name)
		}
		time.Sleep(time.Millisecond)
	}
}

func previewFilterSpec() config.Filter {
	return config.Filter{ID: "draft-preview", Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}}}
}

func TestPreviewWithFilterSharesOneInputAndStopsWorker(t *testing.T) {
	if Lite {
		t.Skip(ErrPreviewUnsupported)
	}
	gateway, inputFanout, _ := filterPreviewGateway(t)
	before := *gateway.cfg
	preview, err := gateway.PreviewWithFilter(t.Context(), "camera", previewFilterSpec())
	if err != nil {
		t.Fatal(err)
	}
	waitPreviewCondition(t, "single filter input subscription", inputFanout.UnitsActive)
	if inputFanout.Active() != true {
		t.Fatal("preview did not activate the source fanout")
	}
	if len(gateway.cfg.Filters) != 0 || gateway.cfg.Sources[0].ID != before.Sources[0].ID {
		t.Fatal("temporary preview mutated the durable gateway configuration")
	}
	if _, err := gateway.PreviewWithFilter(t.Context(), "camera", previewFilterSpec()); !errors.Is(err, ErrPreviewBusy) {
		t.Fatalf("concurrent preview returned %v, want ErrPreviewBusy", err)
	}
	preview.Stop()
	waitPreviewCondition(t, "source and worker release", func() bool { return !inputFanout.Active() })
	second, err := gateway.PreviewWithFilter(t.Context(), "camera", previewFilterSpec())
	if err != nil {
		t.Fatalf("preview slot was not released: %v", err)
	}
	second.Stop()
}

func TestPreviewWithFilterYieldsToLiveRendition(t *testing.T) {
	if Lite || LiteWeb {
		t.Skip(ErrPreviewUnsupported)
	}
	gateway, inputFanout, _ := filterPreviewGateway(t)
	preview, err := gateway.PreviewWithFilter(t.Context(), "camera", previewFilterSpec())
	if err != nil {
		t.Fatal(err)
	}
	defer preview.Stop()
	waitPreviewCondition(t, "draft subscription", inputFanout.UnitsActive)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	output := media.NewLimitedFanout(media.Limits{QueueSize: 4})
	viewer := output.Subscribe(ctx)
	defer viewer.Stop()
	live := previewFilterSpec()
	live.ID = "live"
	done := make(chan struct{})
	go func() {
		defer close(done)
		filter.RunLimited(ctx, live, inputFanout, output, gateway.filterLimiter)
	}()
	select {
	case _, open := <-preview.C:
		if open {
			t.Fatal("unexpected draft frame without input")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("live rendition failed to interrupt the draft")
	}
	preview.Stop()
	waitPreviewCondition(t, "live slot handoff", func() bool {
		s := gateway.filterLimiter.Snapshot()
		return s.Active == 1 && s.Waiting == 0 && s.PreviewYields == 1 && inputFanout.UnitsActive()
	})
	if _, err := gateway.PreviewWithFilter(t.Context(), "camera", previewFilterSpec()); !errors.Is(err, ErrPreviewCapacity) {
		t.Fatalf("draft while live encoder owns slot: %v", err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("live rendition did not exit")
	}
	resumed, err := gateway.PreviewWithFilter(t.Context(), "camera", previewFilterSpec())
	if err != nil {
		t.Fatal(err)
	}
	resumed.Stop()
	if inputFanout.Active() || gateway.filterLimiter.Snapshot().Active != 0 {
		t.Fatal("source subscription or encoding slot retained after stopping preview")
	}
}

func TestPreviewWithFilterValidatesBeforeStartingWorker(t *testing.T) {
	if Lite {
		t.Skip(ErrPreviewUnsupported)
	}
	gateway, inputFanout, _ := filterPreviewGateway(t)
	if _, err := gateway.PreviewWithFilter(t.Context(), "camera", config.Filter{}); !errors.Is(err, ErrPreviewFilterInvalid) {
		t.Fatalf("invalid draft returned %v", err)
	}
	if inputFanout.Active() {
		t.Fatal("invalid draft opened a source subscription")
	}
	if _, err := gateway.PreviewWithFilter(t.Context(), "missing", previewFilterSpec()); !errors.Is(err, ErrPreviewSourceUnavailable) {
		t.Fatalf("unknown source returned %v", err)
	}
	if inputFanout.Active() {
		t.Fatal("unknown source opened a source subscription")
	}
}

func TestPreviewWithFilterRequestCancellationReleasesSlot(t *testing.T) {
	if Lite {
		t.Skip(ErrPreviewUnsupported)
	}
	gateway, inputFanout, _ := filterPreviewGateway(t)
	requestContext, cancelRequest := context.WithCancel(t.Context())
	preview, err := gateway.PreviewWithFilter(requestContext, "camera", previewFilterSpec())
	if err != nil {
		t.Fatal(err)
	}
	waitPreviewCondition(t, "request preview subscription", inputFanout.Active)
	cancelRequest()
	waitPreviewCondition(t, "request cancellation release", func() bool { return !inputFanout.Active() })
	var second media.Subscriber
	waitPreviewCondition(t, "automatic preview slot release", func() bool {
		candidate, previewErr := gateway.PreviewWithFilter(t.Context(), "camera", previewFilterSpec())
		if errors.Is(previewErr, ErrPreviewBusy) {
			return false
		}
		if previewErr != nil {
			t.Fatalf("new preview after cancellation returned %v", previewErr)
		}
		second = candidate
		return true
	})
	preview.Stop()
	second.Stop()
}

func TestPreviewWithFilterEmitsSyntheticEncodedMedia(t *testing.T) {
	if Lite {
		t.Skip(ErrPreviewUnsupported)
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", ffmpeg)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=5", "-frames:v", "10", "-threads", "1", "-c:v", "libx264", "-g", "5", "-bf", "0", "-x264-params", "repeat-headers=1:scenecut=0", "-f", "mpegts", "pipe:1").Output()
	if err != nil {
		t.Skip("FFmpeg lavfi and libx264 required")
	}
	reader, err := mpegts.NewReader(bytes.NewReader(data))
	if err != nil || len(reader.Tracks()) == 0 {
		t.Fatalf("cannot parse synthetic H.264 transport stream: %v", err)
	}
	var units []media.AccessUnit
	reader.OnDataH264(reader.Tracks()[0], func(pts, dts int64, nalus [][]byte) error {
		units = append(units, media.AccessUnit{
			Codec: media.CodecH264, NALUs: nalus, PTS90k: pts, DTS90k: dts,
			Random: h264.IsRandomAccess(nalus), Received: time.Now(),
		})
		return nil
	})
	for reader.Read() == nil {
	}
	if len(units) < 2 || !units[0].Random {
		t.Fatalf("synthetic H.264 sample lacks a decodable start: frames=%d", len(units))
	}
	gateway, inputFanout, _ := filterPreviewGateway(t)
	preview, err := gateway.PreviewWithFilter(ctx, "camera", previewFilterSpec())
	if err != nil {
		t.Fatal(err)
	}
	defer preview.Stop()
	waitPreviewCondition(t, "filtered input subscription", inputFanout.UnitsActive)
	lastPTS := int64(-18000)
	for _, unit := range units {
		unit.Received = time.Now()
		if unit.PTS90k <= lastPTS {
			unit.PTS90k = lastPTS + 18000
			unit.DTS90k = unit.PTS90k
		}
		lastPTS = unit.PTS90k
		inputFanout.PublishUnit(unit)
	}
	for {
		select {
		case frame, open := <-preview.C:
			if !open {
				t.Fatal("temporary filter preview closed before output")
			}
			if frame.Codec == media.CodecH264 && frame.Random {
				if len(frame.Payload) < 4 || !bytes.Equal(frame.Payload[:4], []byte{0, 0, 1, 0xba}) {
					frame.Release()
					t.Fatal("filtered output is not a complete MPEG-PS random-access frame")
				}
				frame.Release()
				return
			}
			frame.Release()
		case <-ctx.Done():
			t.Fatal("temporary filter preview emitted no encoded frame")
		}
	}
}
