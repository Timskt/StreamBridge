package config

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestVirtualSourceProgramSignalsAndLiveInputs(t *testing.T) {
	for _, signal := range []string{"solid", "bars", "test"} {
		spec := VirtualSource{Signal: signal}.WithDefaults()
		if err := spec.Validate(); err != nil || signal == "solid" && spec.Background != "#000000" || len(spec.AssetFiles()) != 0 {
			t.Fatalf("signal %q: %+v %v", signal, spec, err)
		}
	}
	spec := VirtualSource{
		Playlist: []VirtualItem{
			{Source: "lobby", Filter: "privacy", DurationMS: 500, VolumePct: new(int), Mirror: "horizontal", Rotate: 90},
			{Source: "entrance", DurationMS: 600000, Repeat: 5, ValidFrom: "2049-01-01T01:00:00Z"},
			{File: "outside.png", DurationMS: 1000},
		}, EndAction: "source", EndSource: "camera", EndFilter: "safe",
	}.WithDefaults()
	if err := spec.Validate(); err != nil || !slices.Equal(spec.AssetFiles(), []string{"outside.png"}) {
		t.Fatalf("invalid mixed live program: %v", err)
	}
	encoded, err := yaml.Marshal(spec)
	var roundTrip VirtualSource
	if err != nil || yaml.Unmarshal(encoded, &roundTrip) != nil || !reflect.DeepEqual(spec, roundTrip) {
		t.Fatal("mixed program did not round-trip")
	}
	for _, invalid := range []VirtualSource{
		{Signal: "invalid"}, {Signal: "test", Background: "#FF0000"}, {Signal: "solid", Background: "red:r=20"},
		{Signal: "bars", File: "asset.png"}, {Signal: "test", Playlist: spec.Playlist}, {Signal: "bars", DurationMS: 500},
		{Signal: "test", EndAction: "hold"}, {Signal: "test", VideoMode: "copy"}, {Signal: "solid", BackupFile: "asset.png"},
		{Playlist: spec.Playlist, Clock: "viewer"}, {Playlist: spec.Playlist, EndAction: "hold"},
		{Playlist: spec.Playlist, EndAction: "source"}, {Playlist: spec.Playlist, EndAction: "source", EndSource: "channel", EndFile: "asset.png"},
		{Playlist: spec.Playlist, EndAction: "source", EndSource: "../video"}, {Playlist: spec.Playlist, EndSource: "camera"},
		{File: "clip.mp4", EndFilter: "safe"}, {File: "clip.mp4", EndAction: "source", EndSource: "camera", Clock: "viewer"},
	} {
		if err := invalid.Validate(); err == nil {
			t.Errorf("accepted invalid spec: %+v", invalid)
		}
	}
	for _, item := range []VirtualItem{
		{Source: "camera"}, {Source: "camera", DurationMS: 99}, {Source: "camera", DurationMS: 600001},
		{Source: "camera", DurationMS: 2000, StartMS: 100}, {Source: "camera", DurationMS: 2000, SpeedPct: 120},
		{Source: "a/b", DurationMS: 500}, {Source: "camera", Filter: "a/b", DurationMS: 500},
		{Source: "camera", File: "a.mp4", DurationMS: 500}, {File: "a.mp4", Filter: "a/b", DurationMS: 500},
	} {
		if err := (VirtualSource{Playlist: []VirtualItem{item}}).Validate(); err == nil {
			t.Errorf("accepted invalid live item: %+v", item)
		}
	}
}

func TestVirtualSourceProgramDefaultsAndRoundTrip(t *testing.T) {
	const spec = `
video_codec: h265
clock: wall
start_at: '2030-08-01T12:34:56.123+08:00'
end_action: image
end_file: end.jpg
backup_file: card.png
fit: cover
order: weighted
seed: 777
playlist:
  - file: intro.mp4
    start_ms: 250
    duration_ms: 1000
    speed_pct: 125
    volume_pct: 0
    crop: {y: 9, width: 160, height: 96}
    rate_limit: {starts: 2, window_seconds: 600}
    rotate: 90
    mirror: horizontal
    fade_in_ms: 5000
    fade_out_ms: 800
    valid_from: '2030-08-01T12:00:00+08:00'
    valid_until: '2030-09-01T12:00:00+08:00'
    schedule:
      time_zone: Asia/Shanghai
      start: '11:00'
      end: '18:00'
      days: [mon, tue, wed]
      include_dates: ['2030-08-03']
      exclude_dates: ['2030-08-06']
  - file: placeholder.PNG
    disabled: true
    duration_ms: 500
  - file: episode.ts
    repeat: 3
    weight: 5
`
	var raw VirtualSource
	if err := yaml.Unmarshal([]byte(spec), &raw); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Sources: []Source{{ID: "one", VirtualSource: &raw}}}.WithDefaults()
	channel := cfg.Sources[0].VirtualSource
	if err := channel.Validate(); err != nil {
		t.Fatal(err)
	}
	if raw.Playlist[0].Repeat != 0 || raw.FPS != 0 || channel.Playlist[0].Repeat != 1 || channel.Playlist[2].Repeat != 3 || !cfg.Sources[0].OnDemand {
		t.Fatal("defaults mutated the input playlist or lost demand-driven playback")
	}
	if channel.VideoCodec != "h265" || channel.Order != "weighted" || channel.Seed != 777 || channel.Playlist[0].Weight != 1 || channel.Playlist[0].SpeedPct != 125 ||
		channel.Playlist[0].VolumePct == nil || *channel.Playlist[0].VolumePct != 0 || raw.Playlist[0].VolumePct == channel.Playlist[0].VolumePct ||
		channel.Playlist[0].Mirror != "horizontal" || channel.Playlist[0].Rotate != 90 || channel.Playlist[2].Weight != 5 ||
		channel.Playlist[0].FadeInMS != 5000 || channel.Playlist[0].FadeOutMS != 800 {
		t.Fatalf("program defaults or explicit zero volume were lost: %+v", channel.Playlist)
	}
	if !slices.Equal(channel.AssetFiles(), []string{"intro.mp4", "placeholder.PNG", "episode.ts", "end.jpg", "card.png"}) {
		t.Fatal("program references must include the disabled item and both stills")
	}
	if channel.Playlist[0].ValidFrom == "" || channel.Playlist[0].ValidUntil == "" || channel.Playlist[0].Schedule == nil {
		t.Fatal("missing program calendar")
	}
	raw.Playlist[0].Crop.Y++
	if crop := channel.Playlist[0].Crop; crop == nil || *crop != (VirtualCrop{Y: 9, Width: 160, Height: 96}) {
		t.Fatal("missing or aliased crop rectangle")
	}
	raw.Playlist[0].RateLimit.Starts++
	if limit := channel.Playlist[0].RateLimit; limit == nil || *limit != (VirtualRateLimit{Starts: 2, WindowSeconds: 600}) {
		t.Fatal("missing or aliased playback frequency limit")
	}
	raw.Playlist[0].Schedule.Days[0] = "sun"
	raw.Playlist[0].Schedule.IncludeDates[0] = "2030-08-04"
	raw.Playlist[0].Schedule.ExcludeDates[0] = "2030-08-05"
	if schedule := channel.Playlist[0].Schedule; schedule.Days[0] != "mon" || schedule.IncludeDates[0] != "2030-08-03" || schedule.ExcludeDates[0] != "2030-08-06" {
		t.Fatal("normalized program retained mutable calendar fields")
	}
	body, err := json.Marshal(channel)
	if err != nil {
		t.Fatal(err)
	}
	var api, decoded VirtualSource
	if err := json.Unmarshal(body, &api); err != nil {
		t.Fatal(err)
	}
	body, err = yaml.Marshal(api)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(body, &decoded); err != nil || !reflect.DeepEqual(*channel, decoded) {
		t.Fatalf("program settings lost on JSON/YAML round trip: %+v (%v)", decoded, err)
	}
	original := VirtualSource{File: "welcome.mp4"}.WithDefaults()
	if original.Clock != "shared" || original.VideoMode != "encode" || original.VideoCodec != "h264" || original.Fit != "contain" || original.EndAction != "loop" || original.Audio != "mute" ||
		original.FPS != 10 || original.Width != 1280 || original.Height != 720 || original.BitrateKbps != 1500 {
		t.Fatalf("unexpected single asset defaults: %+v", original)
	}
}

func TestVirtualSourceProgressConfig(t *testing.T) {
	for _, clock := range []string{"resume", "advance"} {
		var spec VirtualSource
		if err := yaml.Unmarshal([]byte("file: show.mp4\nclock: "+clock+"\npersist_progress: true\n"), &spec); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(spec)
		var restored VirtualSource
		if err != nil || json.Unmarshal(raw, &restored) != nil || !restored.PersistProgress || restored.Clock != clock || restored.Validate() != nil {
			t.Fatalf("progress was lost during YAML/JSON round trip for %s", clock)
		}
	}
	for _, invalid := range []VirtualSource{
		{File: "main.mp4"}, {File: "main.mp4", Clock: "viewer"},
		{File: "main.mp4", Clock: "wall", StartAt: "2030-08-01T12:34:56Z"},
		{File: "still.png", Clock: "resume"}, {Signal: "bars", Clock: "advance"},
		{File: "main.mp4", Clock: "resume", VideoMode: "copy"},
	} {
		invalid.PersistProgress = true
		if err := invalid.Validate(); err == nil || !strings.Contains(err.Error(), "persist_progress") {
			t.Fatalf("incompatible clock accepted or wrong diagnostic: %+v, %v", invalid, err)
		}
	}
	spec := VirtualSource{File: "still.png", Clock: "resume", DurationMS: 1000, PersistProgress: true}
	var cfg Config
	for i := range MaxPersistedPrograms + 1 {
		id := fmt.Sprintf("program-%03d", i)
		cfg.Sources = append(cfg.Sources, Source{ID: id, VirtualSource: &spec,
			RTSPOutputs: []RTSPOutput{{Disabled: true, PublishURL: "rtsp://127.0.0.1:1/" + id}},
		})
	}
	cfg = cfg.WithDefaults()
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "persist_progress") {
		t.Fatalf("over-budget checkpoint configuration was not rejected: %v", err)
	}
	cfg.Sources[0].VirtualSource.PersistProgress = false
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestVirtualCropRejectsInvalidCoordinates(t *testing.T) {
	for _, raw := range []string{
		"[0, 0, 10, 10]", "{width: 10, height: 20, left: 5}", "{width: 10.5, height: 20}",
		"{width: 10, height: 20, x: '2'}", "{width: 10, height: 20, y: null}", "{width: 10, width: 20, height: 20}",
	} {
		var item VirtualItem
		if err := yaml.Unmarshal([]byte("file: card.png\ncrop: "+raw), &item); err == nil {
			t.Errorf("accepted malformed crop %s", raw)
		}
	}
	for _, item := range []VirtualItem{
		{File: "card.png", DurationMS: 300, Crop: &VirtualCrop{X: -1, Width: 20, Height: 20}},
		{File: "card.png", DurationMS: 300, Crop: &VirtualCrop{X: 4090, Width: 20, Height: 20}},
		{File: "card.png", DurationMS: 300, Crop: &VirtualCrop{Y: int(^uint(0) >> 1), Width: 20, Height: 20}},
		{File: "card.png", DurationMS: 300, Crop: &VirtualCrop{Width: 0, Height: 20}},
		{Source: "remote", DurationMS: 300, Crop: &VirtualCrop{Width: 20, Height: 20}},
	} {
		if err := (VirtualSource{Playlist: []VirtualItem{item}}).Validate(); err == nil {
			t.Errorf("accepted file crop on %+v", item)
		}
	}
}

func TestVirtualProgramRateValidation(t *testing.T) {
	for _, raw := range []string{
		"[1, 50]", "{starts: 1.5, window_seconds: 50}", "{starts: 1, window_seconds: '50'}",
		"{starts: 1, window_seconds: 50, extra: 2}", "{starts: 1, starts: 2, window_seconds: 50}",
	} {
		var item VirtualItem
		if err := yaml.Unmarshal([]byte("file: card.png\nrate_limit: "+raw), &item); err == nil {
			t.Errorf("accepted malformed rate limit %s", raw)
		}
	}
	limit := &VirtualRateLimit{Starts: 1, WindowSeconds: 50}
	file := VirtualItem{File: "card.png", DurationMS: 300, RateLimit: limit}
	for _, spec := range []VirtualSource{
		{Clock: "viewer", Playlist: []VirtualItem{file}},
		{EndAction: "hold", Playlist: []VirtualItem{file}},
		{BackupFile: "CARD.PNG", Playlist: []VirtualItem{file}},
		{EndAction: "image", EndFile: "card.png", Playlist: []VirtualItem{file}},
		{Playlist: []VirtualItem{{Source: "camera", DurationMS: 300, RateLimit: limit}}},
		{Playlist: []VirtualItem{{File: "card.png", DurationMS: 300, RateLimit: &VirtualRateLimit{Starts: 101, WindowSeconds: 50}}}},
		{Playlist: []VirtualItem{{File: "card.png", DurationMS: 300, RateLimit: &VirtualRateLimit{Starts: 1, WindowSeconds: 86401}}}},
		{Playlist: []VirtualItem{{File: "card.png", DurationMS: 300, RateLimit: &VirtualRateLimit{Starts: 0, WindowSeconds: 50}}}},
		{Playlist: []VirtualItem{{File: "card.png", DurationMS: 300, RateLimit: &VirtualRateLimit{Starts: 1}}}},
	} {
		if err := spec.Validate(); err == nil {
			t.Errorf("accepted incompatible program rate limit: %+v", spec)
		}
	}
}

func TestVirtualSourceCopyDefaultsAndRoundTrip(t *testing.T) {
	var source Source
	if err := yaml.Unmarshal([]byte("id: solo\nvirtual_source:\n  file: live.mp4\n  video_mode: copy\n  clock: viewer\n"), &source); err != nil {
		t.Fatal(err)
	}
	got := Config{Sources: []Source{source}}.WithDefaults().Sources[0].VirtualSource
	want := VirtualSource{File: "live.mp4", VideoMode: "copy", Clock: "viewer", EndAction: "loop", Fit: "contain", Audio: "mute"}
	if !reflect.DeepEqual(*got, want) {
		t.Fatalf("copy mode inherited encoder settings: %+v", got)
	}
	body, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var api VirtualSource
	if err := json.Unmarshal(body, &api); err != nil || !reflect.DeepEqual(api, want) {
		t.Fatalf("copy mode lost on JSON round trip: %+v %v", api, err)
	}
	body, err = yaml.Marshal(api)
	if err != nil {
		t.Fatal(err)
	}
	var disk VirtualSource
	if err := yaml.Unmarshal(body, &disk); err != nil || !reflect.DeepEqual(disk, want) {
		t.Fatalf("copy mode lost on YAML round trip: %+v %v", disk, err)
	}
}

func TestVirtualSourceViewerRejectsSharedConsumers(t *testing.T) {
	viewer := &VirtualSource{File: "live.mp4", Clock: "viewer"}
	direct := Source{VirtualSource: viewer, RTSPOutputs: []RTSPOutput{{Path: "/private"}}, Targets: []Platform{{ID: "one"}}}
	if err := direct.ValidateViewer(false); err != nil {
		t.Fatal(err)
	}
	if err := direct.ValidateViewer(true); err == nil {
		t.Fatal("viewer accepted as another source's composite tile")
	}
	for _, s := range []Source{
		{Recording: RecordingConfig{LoopSegmentSeconds: 10}}, {History: HistoryConfig{Enabled: true}},
		{VirtualChannels: []VirtualChannel{{ID: "child"}}}, {SRTOutputs: []SRTOutput{{}}}, {WHIPOutputs: []WHIPOutput{{}}},
		{RTSPOutputs: []RTSPOutput{{PublishURL: "upstream"}}}, {RTSPOutputs: []RTSPOutput{{Filter: "shared"}}},
		{Targets: []Platform{{Filter: "shared"}}}, {Targets: []Platform{{VirtualChannels: []string{"child"}}}},
	} {
		s.VirtualSource = viewer
		if err := s.ValidateViewer(false); err == nil {
			t.Errorf("private clock accepted shared consumer %+v", s)
		}
		s.VirtualSource = &VirtualSource{File: "live.mp4", Clock: "shared"}
		if err := s.ValidateViewer(true); err != nil {
			t.Errorf("private constraints leaked into shared playback: %v", err)
		}
	}
}

func TestVirtualSourceProgramValidation(t *testing.T) {
	valid := []VirtualSource{
		{File: "clip.mp4", VideoMode: "copy"},
		{File: "clip.mkv", VideoMode: "copy", Clock: "viewer", Width: 3840, Height: 2160, FPS: 15},
		{File: "clip.mp4", VideoMode: "encode", Clock: "viewer", Audio: "g711u"},
		{File: "welcome.JPEG"},
		{File: "clip.mkv", Clock: "advance", StartMS: 599999, DurationMS: 1, EndAction: "hold", Audio: "g711a"},
		{File: "card.png", Clock: "resume", DurationMS: 1000, EndAction: "stop", Audio: "g711u"},
		{File: "clip.ts", Width: 3840, Height: 2160, FPS: 15, BitrateKbps: 64000, BackupFile: "backup.jpg"},
		{Playlist: slices.Repeat([]VirtualItem{{File: "card.png", DurationMS: 600000, Repeat: 100}}, 32)},
		{Playlist: []VirtualItem{{File: "clip.ts", SpeedPct: 200, VolumePct: new(0), Mirror: "both", Rotate: 270}, {File: "card.jpg", DurationMS: 1000, Rotate: 180}}, Order: "shuffle"},
		{Playlist: []VirtualItem{{File: "clip.ts", SpeedPct: 50, VolumePct: new(200), Weight: 100}}, Order: "weighted", Seed: 2147483647},
	}
	for _, spec := range valid {
		if err := spec.Validate(); err != nil {
			t.Fatalf("rejected valid program %+v: %v", spec, err)
		}
	}
	invalid := []VirtualSource{
		{File: "clip.ts", VideoMode: "auto"}, {File: "clip.jpg", VideoMode: "copy"},
		{File: "clip.ts", VideoMode: "copy", BitrateKbps: 500}, {File: "clip.ts", VideoMode: "copy", Audio: "g711a"},
		{File: "clip.ts", VideoMode: "copy", Clock: "resume"}, {File: "clip.ts", VideoMode: "copy", Clock: "advance"},
		{File: "clip.ts", VideoMode: "copy", Fit: "cover"}, {File: "clip.ts", VideoMode: "copy", EndAction: "stop"},
		{File: "clip.ts", VideoMode: "copy", StartMS: 10}, {File: "clip.ts", VideoMode: "copy", DurationMS: 100},
		{File: "clip.ts", VideoMode: "copy", BackupFile: "end.jpg"}, {File: "clip.ts", VideoMode: "copy", FPS: -1},
		{Playlist: []VirtualItem{{File: "clip.ts"}}, VideoMode: "copy"},
		{}, {File: "../file.mp4"}, {File: "file.png", StartMS: 1}, {File: "image.png", EndAction: "hold"},
		{File: "file.mp4", Playlist: []VirtualItem{{File: "first.mp4"}}},
		{StartMS: 100, Playlist: []VirtualItem{{File: "first.mp4"}}},
		{File: "file.ts", StartMS: -1}, {File: "file.ts", StartMS: 600000}, {File: "file.ts", DurationMS: -1},
		{File: "file.ts", DurationMS: 600001}, {File: "file.ts", StartMS: 599999, DurationMS: 2},
		{File: "file.mp4", Clock: "camera"}, {File: "file.mp4", Clock: "wall"},
		{File: "file.mp4", Clock: "wall", StartAt: "2027-01-01T00:00:00+24:00"},
		{File: "file.mp4", StartAt: "2027-01-01T00:00:00Z"},
		{File: "file.mp4", EndAction: "image"}, {File: "file.mp4", EndAction: "image", EndFile: "end.ts"},
		{File: "file.mp4", EndAction: "stop", EndFile: "end.jpeg"}, {File: "file.mp4", BackupFile: "../card.png"},
		{File: "file.mp4", BackupFile: "live.mp4"}, {File: "file.mp4", Fit: "stretch"}, {File: "file.mp4", Audio: "aac"},
		{File: "file.mp4", Width: 321}, {File: "file.mp4", Height: 2170}, {File: "file.mp4", FPS: 31},
		{File: "file.mp4", VideoCodec: "hevc"}, {Signal: "bars", VideoCodec: "vp8"},
		{File: "file.mp4", VideoMode: "copy", VideoCodec: "h265"},
		{File: "file.mp4", Width: 3840, Height: 2160, FPS: 16}, {File: "file.mp4", BitrateKbps: 64001},
		{Playlist: []VirtualItem{{File: "video.mp4", Disabled: true}}},
		{Playlist: []VirtualItem{{File: "active.mp4"}, {File: "../video.mp4", Disabled: true}}},
		{Playlist: []VirtualItem{{File: "video.mp4", Repeat: -1}}},
		{Playlist: []VirtualItem{{File: "video.mp4", Repeat: 101}}},
		{Playlist: []VirtualItem{{File: "video.m3u8"}}}, {Playlist: []VirtualItem{{File: "card.png"}}},
		{Playlist: slices.Repeat([]VirtualItem{{File: "video.mp4"}}, 33)},
		{File: "file.mp4", Order: "sequence"}, {File: "file.mp4", Seed: 7},
		{Playlist: []VirtualItem{{File: "video.mp4"}}, Order: "random"},
		{Playlist: []VirtualItem{{File: "video.mp4"}}, Seed: 1},
		{Playlist: []VirtualItem{{File: "video.mp4"}}, Order: "shuffle", Seed: -1},
		{Playlist: []VirtualItem{{File: "video.mp4", Weight: 2}}, Order: "shuffle"},
		{Playlist: []VirtualItem{{File: "video.mp4", Weight: 101}}, Order: "weighted"},
		{Playlist: []VirtualItem{{File: "video.mp4", Weight: -1}}, Order: "weighted"},
		{Playlist: []VirtualItem{{File: "video.mp4", SpeedPct: 49}}},
		{Playlist: []VirtualItem{{File: "video.mp4", SpeedPct: 201}}},
		{Playlist: []VirtualItem{{File: "video.mp4", VolumePct: new(-1)}}},
		{Playlist: []VirtualItem{{File: "video.mp4", VolumePct: new(201)}}},
		{Playlist: []VirtualItem{{File: "video.mp4", Rotate: 45}}},
		{Playlist: []VirtualItem{{File: "video.mp4", FadeInMS: -1}}},
		{Playlist: []VirtualItem{{Source: "lobby", DurationMS: 1000, FadeOutMS: 5001}}},
		{Playlist: []VirtualItem{{File: "video.mp4", Mirror: "diagonal"}}},
		{Playlist: []VirtualItem{{File: "card.png", DurationMS: 1000, SpeedPct: 100}}},
		{Playlist: []VirtualItem{{File: "card.png", DurationMS: 1000, VolumePct: new(0)}}},
		{Playlist: []VirtualItem{{File: "clip.mp4", ValidFrom: "2030-01-01"}}},
		{Playlist: []VirtualItem{{File: "clip.mp4", ValidUntil: "2030-01-01T10:00:00+24:00"}}},
		{Playlist: []VirtualItem{{File: "clip.mp4", ValidFrom: "2030-01-01T19:00:00+08:00", ValidUntil: "2030-01-01T11:00:00Z"}}},
		{Playlist: []VirtualItem{{File: "clip.mp4", Schedule: &Schedule{TimeZone: "UTC", Start: "08:00", End: "08:00", Days: []string{"mon"}}}}},
		{Playlist: []VirtualItem{{File: "card.png", DurationMS: 1000, ValidUntil: "2030-01-01T00:00:00Z"}}, BackupFile: "CARD.png"},
		{Playlist: []VirtualItem{{File: "card.png", DurationMS: 1000, ValidFrom: "2030-01-01T00:00:00Z"}}, EndAction: "image", EndFile: "card.png"},
	}
	for i, spec := range invalid {
		if err := spec.Validate(); err == nil {
			t.Errorf("accepted invalid program %d: %+v", i, spec)
		}
	}
}

func TestVirtualSourceProgramCalendarIntersection(t *testing.T) {
	window, err := (VirtualItem{
		ValidFrom: "2030-01-07T23:00:00+08:00", ValidUntil: "2030-01-13T00:30:00+08:00",
		Schedule: &Schedule{TimeZone: "Asia/Shanghai", Start: "22:00", End: "02:00", Days: []string{"mon", "tue"},
			IncludeDates: []string{"2030-01-12"}, ExcludeDates: []string{"2030-01-08"}},
	}).CompileWindow()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		at     string
		active bool
		next   string
	}{
		{"2030-01-07T14:30:00Z", false, "2030-01-07T15:00:00Z"},
		{"2030-01-07T15:00:00Z", true, "2030-01-07T18:00:00Z"},
		{"2030-01-07T18:00:00Z", false, "2030-01-12T14:00:00Z"},
		{"2030-01-12T16:00:00Z", true, "2030-01-12T16:30:00Z"},
		{"2030-01-12T16:30:00Z", false, ""},
	} {
		at, err := time.Parse(time.RFC3339, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		active, next := window.Change(at)
		if active != tc.active || active != window.ActiveAt(at) || tc.next == "" && !next.IsZero() || tc.next != "" && tc.next != next.UTC().Format(time.RFC3339) {
			t.Errorf("at %s: active %t next %v", tc.at, active, next)
		}
	}
}
