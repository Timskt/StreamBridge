package editor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

// Keep the YAML names and the effective wire names under review. In particular,
// nested credentials must pass through the shadowing DTO, not the embedded field.
func TestConfigurationMatrixFields(t *testing.T) {
	groups := []struct {
		yaml, wire any
		names      string
	}{
		{config.Config{}, view{}, "variable_namespaces variable_persistence asset_versions workflow_set_file workflow_set branding schema_version filter_max_workers filter_cpu_limit_percent memory_limit_mib max_procs webhooks webhook mqtt mqtt_clients rtsp_listen filters digital_cruises digital_presets sip sources log_level"},
		{config.DigitalPreset{}, config.DigitalPreset{}, "id name x y width height"},
		{config.SIPConfig{}, config.SIPConfig{}, "listen_address advertised_ip rtp_listen_ip rtp_port_min rtp_port_max"},
		{config.Branding{}, config.Branding{}, "name accent logo_file theme density login_name login_title login_description login_logo_file"},
		{config.WebhookConfig{}, webhookView{}, "id workflow_events disabled max_retries endpoint secret timeout_seconds queue_size"},
		{config.Source{}, sourceView{}, "disabled virtual_channels virtual_source composite backup_url rtsp_outputs srt_outputs whip_outputs recording history id url rtsp_transport rtsp_listen_ip keyframe_request read_timeout_seconds primary_probe_seconds on_demand idle_timeout_seconds queue_size queue_max_kib queue_max_ms max_sessions ps_mux_rate_kbps reconnect onvif targets"},
		{config.ReconnectConfig{}, config.ReconnectConfig{}, "min_seconds max_seconds"},
		{config.HistoryConfig{}, config.HistoryConfig{}, "enabled seconds max_mib max_frames"},
		{config.Platform{}, targetView{}, "disabled playback_paused virtual_channels filter id server media_ips server_id domain device_id channel_id name username password registration_id register_expires_seconds keepalive_seconds stream_mode schedule"},
		{config.Schedule{}, config.Schedule{}, "time_zone start end days include_dates exclude_dates"},
		{config.RTSPOutput{}, rtspView{}, "id disabled path username password publish_url filter"},
		{config.SRTOutput{}, srtView{}, "id disabled url filter"},
		{config.WHIPOutput{}, whipView{}, "id disabled url filter"},
		{config.VirtualChannel{}, virtualView{}, "disabled recording id name channel_id x y width height output_width output_height filter rtsp_outputs targets"},
		{config.MQTTConfig{}, mqttView{}, "variable_inputs workflow_publish gb_playback_triggers publish_triggers publish_only disabled workflow_account workflow_ids workflow_rate recording_triggers scene_triggers broker client_id username password topic_prefix keepalive_seconds"},
		{config.MQTTDestination{}, config.MQTTDestination{}, "id topic"},
		{config.MQTTVariableInput{}, config.MQTTVariableInput{}, "id namespace key type ttl_seconds"},
		{config.AppearanceRule{}, config.AppearanceRule{}, "id mode live_duration after_rule start_at calendar interval_seconds min_interval_seconds max_interval_seconds variable event duration_seconds playback repeat cooldown_ms debounce_ms persist_history"},
		{config.AppearanceLiveDuration{}, config.AppearanceLiveDuration{}, "output after_seconds repeat interval_seconds max_runs continuity restart"},
		{config.AppearanceOutput{}, config.AppearanceOutput{}, "protocol id"},
		{config.AppearanceCondition{}, config.AppearanceCondition{}, "key operator value all any not"},
		{config.AssetFamily{}, config.AssetFamily{}, "id current previous"},
		{config.AssetVersion{}, config.AssetVersion{}, "file sha256"},
		{config.Composite{}, config.Composite{}, "sources audio_source tile_transforms layout columns width height fps bitrate_kbps"},
		{config.CompositeTile{}, config.CompositeTile{}, "crop_x_percent crop_y_percent crop_width_percent crop_height_percent scale_percent rotation mirror_horizontal mirror_vertical brightness contrast saturation delay_seconds privacy_masks"},
		{config.CompositeRect{}, config.CompositeRect{}, "x_percent y_percent width_percent height_percent"},
		{config.DigitalCruise{}, config.DigitalCruise{}, "source filter presets interval_seconds enabled"},
		{config.DirectorScene{}, config.DirectorScene{}, "appearance id name audio priority cooldown_ms debounce_ms trigger_alerts trigger_schedule layers hotspots"},
		{config.DirectorHotspot{}, config.DirectorHotspot{}, "id label x_percent y_percent width_percent height_percent action target_scene workflow_node_id"},
		{config.Enhancement{}, config.Enhancement{}, "mode strength gamma contrast shadows highlights saturation warmth auto_color denoise detail dehaze deblock stabilize model sample_seconds locked override_until reference reference_file baseline persist_baseline alert_below zones regions environment environments"},
		{config.EnhancementZone{}, config.EnhancementZone{}, "x y width height action strength feather"},
		{config.MeteringRegion{}, config.MeteringRegion{}, "x y width height exclude"},
		{config.EnhancementEnvironment{}, config.EnhancementEnvironment{}, "variable kind"},
		{config.Filter{}, config.Filter{}, "enhancement appearance id encoder width height fps bitrate_kbps vaapi_qp gop mute placeholder_seconds layers scenes director_scenes output_motions"},
		{config.FilterScene{}, config.FilterScene{}, "schedule layers"},
		{config.FilterLayer{}, config.FilterLayer{}, "appearance type audio group disabled full_frame x y x_percent y_percent anchor opacity keyframes font width height text file data widget color size angle brightness contrast saturation"},
		{config.LayerKeyframes{}, config.LayerKeyframes{}, "offset_ms loops frames"},
		{config.LayerKeyframe{}, config.LayerKeyframe{}, "at_ms x y opacity scale rotation ease bezier"},
		{config.KeyframeBezier{}, config.KeyframeBezier{}, "x1 x2 y1 y2"},
		{config.MotionTrack{}, config.MotionTrack{}, "version frames"},
		{config.OutputMotion{}, config.OutputMotion{}, "id name track"},
		{config.MotionFrame{}, config.MotionFrame{}, "at_ms x y zoom"},
		{config.OverlayData{}, config.OverlayData{}, "field variable prefix suffix min max"},
		{config.RecordingConfig{}, config.RecordingConfig{}, "disabled directory loop_segment_seconds pre_event_seconds post_event_seconds ring_max_mib max_mib max_files retention_hours"},
		{config.ONVIFConfig{}, onvifView{}, "endpoint web_control username password profile_token request_timeout_seconds move_watchdog_seconds speed_scale"},
		{config.VirtualSource{}, config.VirtualSource{}, "file signal background video_mode video_codec start_ms duration_ms playlist order seed clock persist_progress start_at end_action end_file end_source end_filter backup_file fit audio fps width height bitrate_kbps"},
		{config.VirtualItem{}, config.VirtualItem{}, "file source filter variables condition start_ms duration_ms repeat weight speed_pct volume_pct fade_in_ms fade_out_ms crop rotate mirror valid_from valid_until schedule rate_limit disabled"},
		{config.VirtualRateLimit{}, config.VirtualRateLimit{}, "starts window_seconds"},
		{config.VirtualCrop{}, config.VirtualCrop{}, "x y width height"},
		{config.CanvasWidget{}, config.CanvasWidget{}, "kind variable text title unit min max refresh_ms"},
	}
	for _, group := range groups {
		typ := reflect.TypeOf(group.yaml)
		t.Run(typ.Name(), func(t *testing.T) {
			var got []string
			for field := range typ.Fields() {
				name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
				// CompositeTile flattens CompositeRect, whose keys are checked separately.
				if name == "-" || field.Anonymous && field.Tag.Get("yaml") == ",inline" {
					continue
				}
				got = append(got, name)
				if typ == reflect.TypeFor[config.Config]() && slices.Contains([]string{"schema_version", "asset_versions", "workflow_set"}, name) {
					// Migrated by the server or retained privately on disk.
					continue
				}
				wire, ok := reflect.TypeOf(group.wire).FieldByName(field.Name)
				jsonName, _, _ := strings.Cut(wire.Tag.Get("json"), ",")
				if !ok || jsonName != name {
					t.Errorf("YAML %q missing from editor DTO", name)
				}
			}
			names := strings.Fields(group.names)
			slices.Sort(names)
			slices.Sort(got)
			if !slices.Equal(got, names) {
				t.Fatalf("update configuration matrix for %s: %v", typ, got)
			}
		})
	}
}

func matrixTemplate(t *testing.T, standard bool) config.Config {
	t.Helper()
	t.Setenv("SB_MATRIX_SOURCE", "rtsp://resolved-source.invalid/live")
	t.Setenv("SB_MATRIX_USER", "resolved-user")
	t.Setenv("SB_MATRIX_SIGNATURE", "resolved-"+rand.Text())
	privateValue := func() string { return "hidden-" + rand.Text() }
	target := config.Platform{
		ID: "east", Server: "127.0.0.1:5062", ServerID: "platform", Domain: "local", DeviceID: "cam", ChannelID: "video", Name: "东门",
		Username: "${SB_MATRIX_USER}", Password: privateValue(), RegistrationID: "edge", MediaIPs: []string{"127.0.0.2", "127.0.0.3"},
		RegisterExpires: 7200, KeepaliveSeconds: 33, StreamMode: "main", PlaybackPaused: true,
		Schedule: &config.Schedule{TimeZone: "Asia/Shanghai", Start: "23:15", End: "02:45", Days: []string{"wed", "fri"}, IncludeDates: []string{"2028-02-29"}, ExcludeDates: []string{"2028-03-01"}},
	}
	cfg := config.Config{
		SchemaVersion: config.CurrentSchemaVersion, LogLevel: "warn", MemoryLimitMiB: 128, MaxProcs: 2, FilterMaxWorkers: 3,
		DigitalPresets: []config.DigitalPreset{{ID: "right", Name: "右侧", X: 160, Y: 40, Width: 160, Height: 120}},
		Branding:       config.Branding{Name: "巡检室", Accent: "#116960", Theme: "light", Density: "compact", LoginTitle: "设备登录", LoginName: "现场值班", LoginDescription: "请输入登录码"},
		SIP:            config.SIPConfig{ListenAddress: "127.0.0.1:5068", AdvertisedIP: "127.0.0.2", RTPListenIP: "127.0.0.3", RTPPortMin: 41000, RTPPortMax: 41009},
		RTSPListen:     "127.0.0.1:8556",
		Webhook:        config.WebhookConfig{Disabled: true, ID: "alerts", WorkflowEvents: true, Endpoint: "https://hidden-webhook.invalid/push", Secret: "${SB_MATRIX_SIGNATURE}", TimeoutSeconds: 7, QueueSize: 9, MaxRetries: 2},
		Webhooks:       []config.WebhookConfig{{ID: "standby", Endpoint: "https://hidden-spare.invalid/push", Secret: privateValue(), TimeoutSeconds: 6, QueueSize: 31, MaxRetries: 1}},
		MQTT:           config.MQTTConfig{Disabled: true, Broker: "mqtt://hidden-mqtt.invalid", ClientID: "sensor", Username: "hidden-user", Password: privateValue()},
		MQTTClients:    []config.MQTTConfig{{Disabled: true, Broker: "tcp://hidden-spare.invalid:1883", ClientID: "backup", Username: "hidden-user", Password: privateValue()}},
		Sources: []config.Source{{ID: "gate", URL: "${SB_MATRIX_SOURCE}", BackupURL: "rtsp://hidden-backup.invalid/live", RTSPListenIP: "127.0.0.1", RTSPTransport: "tcp", KeyframeRequest: "pli",
			OnDemand: true, ReadTimeoutSecs: 14, PrimaryProbeSecs: 23, IdleTimeoutSecs: 17, QueueSize: 123, QueueMaxKiB: 8192, QueueMaxMS: 640, MaxSessions: 9, PSMuxRateKbps: 72000,
			Reconnect: config.ReconnectConfig{MinSecs: 5, MaxSecs: 47}, History: config.HistoryConfig{Enabled: true, Seconds: 43, MaxMiB: 13, MaxFrames: 410},
			Targets: []config.Platform{target}, RTSPOutputs: []config.RTSPOutput{
				{Path: "/gate", Username: "hidden-local", Password: privateValue()},
				{ID: "upstream", Disabled: true, PublishURL: "rtsp://hidden-publish.invalid/live", Username: "hidden-publisher", Password: privateValue()},
			},
		}},
	}
	if standard {
		cfg.Filters = []config.Filter{{ID: "mask", Layers: []config.FilterLayer{{Type: "mask", Width: 80, Height: 48}}}}
		cfg.FilterCPULimitPercent = 73
		source := &cfg.Sources[0]
		source.SRTOutputs = []config.SRTOutput{{ID: "relay", Disabled: true, URL: "srt://hidden-srt.invalid:9001", Filter: "mask"}}
		source.WHIPOutputs = []config.WHIPOutput{{ID: "relay", Disabled: true, URL: "https://hidden-whip.invalid/live", Filter: "mask"}}
		source.Targets[0].Filter = "mask"
		source.Targets[0].VirtualChannels = []string{"detail"}
		source.RTSPOutputs[0].Filter = "mask"
		target.ID, target.DeviceID, target.ChannelID, target.RegistrationID = "close", "virtual", "crop", "detail-edge"
		source.VirtualChannels = []config.VirtualChannel{{ID: "detail", ChannelID: "extra", Name: "细节", Width: 320, Height: 240, Filter: "mask", Targets: []config.Platform{target}, RTSPOutputs: []config.RTSPOutput{{ID: "crop-push", PublishURL: "rtsp://hidden-virtual.invalid/crop"}}}}
	}
	if err := cfg.ValidateTemplate(); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func installMatrixTemplate(t *testing.T, s *Server, cfg config.Config) {
	t.Helper()
	if err := os.WriteFile(s.path, historyYAML(t, cfg), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestConfigurationMatrixRoundTrip(t *testing.T) {
	for _, standard := range []bool{false, true} {
		cfg := matrixTemplate(t, standard)
		s := testEditor(t)
		installMatrixTemplate(t, s, cfg)
		doc := current(t, s)
		api(t, s, "validate", &doc, 200)
		var before configPreview
		if json.Unmarshal(api(t, s, "preview", &doc, 200), &before) != nil || len(before.Changes) != 0 || before.Restart {
			t.Fatal("unchanged template reported changes")
		}
		if !standard {
			api(t, s, "trial", &doc, 200)
		}
		exported := api(t, s, "export", &doc, 200)
		if _, err := parseImportedTemplate(exported); err != nil {
			t.Fatal("portable template did not round-trip", err)
		}
		doc.Config.LogLevel = "debug"
		var preview configPreview
		if json.Unmarshal(api(t, s, "preview", &doc, 200), &preview) != nil || !slices.Equal(preview.Changes, []configChange{{Path: "log_level", Kind: "changed"}}) || preview.Restart {
			t.Fatal("unexpected diff")
		}
		api(t, s, "save", &doc, 200)
		got, _, err := s.read()
		cfg.LogLevel = "debug"
		if err != nil || !bytes.Equal(historyYAML(t, cfg), historyYAML(t, got)) {
			t.Fatal("unrelated edit rewrote raw settings or environment references")
		}
		api(t, s, "save", &doc, 409)
		doc = current(t, s)
		doc.Config.MaxProcs++
		if json.Unmarshal(api(t, s, "preview", &doc, 200), &preview) != nil || !preview.Restart {
			t.Fatal("resource change requires a restart")
		}
	}
}

func TestConfigurationMatrixDefaultEquivalence(t *testing.T) {
	old := config.Config{SIP: config.SIPConfig{ListenAddress: "127.0.0.1:5060"}, Sources: []config.Source{exampleSource("camera")}}
	old.Sources[0].BackupURL = "rtsp://hidden-backup.invalid/live"
	old.Sources[0].RTSPOutputs = []config.RTSPOutput{{Path: "/camera", Username: "hidden-viewer", Password: rand.Text()}}
	s := testEditor(t)
	installMatrixTemplate(t, s, old)
	doc := current(t, s)
	if doc.Config.Sources[0].QueueSize != 0 || doc.Config.RTSPListen != "" || doc.Config.LogLevel != "" {
		t.Fatal("raw template was normalized before editing")
	}
	defaults := old.WithDefaults()
	cam := defaults.Sources[0]
	if defaults.SIP.RTPPortMin != 30000 || defaults.SIP.RTPPortMax != 30100 || defaults.RTSPListen != "127.0.0.1:8554" || defaults.LogLevel != "info" ||
		cam.QueueSize != 64 || cam.QueueMaxKiB != 2048 || cam.QueueMaxMS != 500 || cam.ReadTimeoutSecs != 10 || cam.IdleTimeoutSecs != 10 || cam.PrimaryProbeSecs != 30 ||
		cam.Reconnect.MinSecs != 2 || cam.Reconnect.MaxSecs != 30 || cam.Targets[0].RegistrationID != "camera" || cam.Targets[0].RegisterExpires != 3600 || cam.Targets[0].KeepaliveSeconds != 60 {
		t.Fatal("verify defaults against the browser and deployment documentation")
	}
	next := mask(defaults, doc.Revision)
	var diff configPreview
	if json.Unmarshal(api(t, s, "preview", &next, 200), &diff) != nil || len(diff.Changes) > 0 || diff.Restart {
		t.Fatal("effective defaults should not produce a change")
	}
	api(t, s, "save", &next, 200)
	saved, _, err := s.read()
	if err != nil || saved.SchemaVersion != config.CurrentSchemaVersion || saved.Sources[0].RTSPOutputs[0].Password != old.Sources[0].RTSPOutputs[0].Password || len(previewConfig(saved, old).Changes) > 0 {
		t.Fatal("migration changed the effective settings")
	}
}

func TestConfigurationMatrixLegacyClients(t *testing.T) {
	s := testEditor(t)
	cfg := matrixTemplate(t, true)
	cfg.Sources[0].ONVIF = config.ONVIFConfig{
		Endpoint: "http://camera.invalid/device", Username: "hidden-" + rand.Text(), Password: "hidden-" + rand.Text(),
		RequestTimeoutSecs: 4, WatchdogSecs: 3, SpeedScale: 0.4,
	}
	cfg.Sources[0].Recording = config.RecordingConfig{Directory: t.TempDir(), LoopSegmentSeconds: 30, MaxMiB: 256, MaxFiles: 3}
	cfg.Sources[0].VirtualChannels[0].Recording = config.RecordingConfig{Disabled: true, Directory: t.TempDir(), LoopSegmentSeconds: 45, MaxMiB: 128, MaxFiles: 4}
	cfg.Filters[0].DirectorScenes = []config.DirectorScene{
		{ID: "wide", Audio: "camera", Layers: []config.FilterLayer{{Type: "crop", Width: 320, Height: 180}}},
		{ID: "near", Audio: "camera", Layers: []config.FilterLayer{{Type: "crop", Width: 160, Height: 90}}},
	}
	cfg.DigitalCruises = []config.DigitalCruise{{Source: "gate#detail", Filter: "mask", Presets: []string{"wide", "near"}, IntervalSeconds: 60}}
	installMatrixTemplate(t, s, cfg)
	var doc map[string]any
	load := func() map[string]any {
		t.Helper()
		if err := json.Unmarshal(api(t, s, "config", nil, 200), &doc); err != nil {
			t.Fatal(err)
		}
		return doc["config"].(map[string]any)
	}
	save := func(want int) {
		t.Helper()
		payload, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, localRequest(s, "/api/save", payload))
		if rec.Code != want || bytes.Contains(rec.Body.Bytes(), []byte("hidden-")) {
			t.Fatalf("save returned %d, want %d, or sent private values", rec.Code, want)
		}
	}
	request := load()
	request["log_level"] = "debug"
	for _, key := range []string{"mqtt_clients", "webhook", "webhooks", "branding", "digital_cruises", "digital_presets", "filters"} {
		delete(request, key)
	}
	source := request["sources"].([]any)[0].(map[string]any)
	for _, key := range []string{"targets", "srt_outputs", "whip_outputs", "virtual_channels", "onvif", "recording"} {
		delete(source, key)
	}
	save(200)
	cfg.LogLevel = "debug"
	got, _, err := s.read()
	if err != nil || !bytes.Equal(historyYAML(t, cfg), historyYAML(t, got)) {
		t.Fatal("omitted clients, paused webhook, branding, filters, digital views, ONVIF, recording or outputs changed")
	}
	request = load()
	delete(request, "mqtt")
	source = request["sources"].([]any)[0].(map[string]any)
	delete(source, "rtsp_outputs")
	channel := source["virtual_channels"].([]any)[0].(map[string]any)
	delete(channel, "recording")
	delete(channel, "rtsp_outputs")
	delete(channel, "targets")
	delete(source["targets"].([]any)[0].(map[string]any), "virtual_channels")
	save(200)
	got, _, err = s.read()
	if err != nil || !bytes.Equal(historyYAML(t, cfg), historyYAML(t, got)) {
		t.Fatal("omitted RTSP routes, catalog or nested outputs changed")
	}
	request = load()
	source = request["sources"].([]any)[0].(map[string]any)
	source["onvif"] = map[string]any{}
	source["recording"] = map[string]any{}
	source["virtual_channels"].([]any)[0].(map[string]any)["recording"] = map[string]any{}
	save(200)
	got, _, err = s.read()
	if err != nil || got.Sources[0].ONVIF != (config.ONVIFConfig{}) || got.Sources[0].Recording != (config.RecordingConfig{}) ||
		got.Sources[0].VirtualChannels[0].Recording != (config.RecordingConfig{}) {
		t.Fatal("explicit removal of ONVIF or recording was ignored")
	}
	request = load()
	source = request["sources"].([]any)[0].(map[string]any)
	source["srt_outputs"].([]any)[0].(map[string]any)["typo"] = true
	save(400)
	source["srt_outputs"] = nil
	source["whip_outputs"] = []any{}
	source["rtsp_outputs"] = []any{}
	source["virtual_channels"] = []any{}
	source["targets"].([]any)[0].(map[string]any)["virtual_channels"] = []any{}
	request["mqtt_clients"] = nil
	request["webhooks"] = []any{}
	request["digital_cruises"] = []any{}
	request["branding"] = map[string]any{}
	save(200)
	got, _, err = s.read()
	if err != nil || len(got.Webhooks)+len(got.MQTTClients) != 0 {
		t.Fatal("explicit removal of additional receivers failed")
	}
	if len(got.DigitalCruises) != 0 || got.Branding != (config.Branding{}) {
		t.Fatal("explicit removal of stored cruise and branding failed")
	}
	cam := got.Sources[0]
	if len(cam.RTSPOutputs)+len(cam.SRTOutputs)+len(cam.WHIPOutputs)+len(cam.VirtualChannels)+len(cam.Targets[0].VirtualChannels) != 0 {
		t.Fatal("explicit output removal was ignored")
	}
}

func TestConfigurationMatrixFilterBinding(t *testing.T) {
	s := testEditor(t)
	installMatrixTemplate(t, s, matrixTemplate(t, true))
	for _, change := range []string{"omit", "null", "clear"} {
		var doc map[string]any
		if err := json.Unmarshal(api(t, s, "config", nil, 200), &doc); err != nil {
			t.Fatal(err)
		}
		source := doc["config"].(map[string]any)["sources"].([]any)[0].(map[string]any)
		for _, key := range []string{"targets", "rtsp_outputs", "srt_outputs", "whip_outputs", "virtual_channels"} {
			output := source[key].([]any)[0].(map[string]any)
			if output["filter"] != "mask" {
				t.Fatalf("missing binding on %s", key)
			}
			switch change {
			case "clear":
				output["filter"] = ""
			case "null":
				output["filter"] = nil
			case "omit":
				delete(output, "filter")
			}
		}
		payload, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, localRequest(s, "/api/save", payload))
		if rec.Code != 200 {
			t.Fatal("save failed", rec.Code)
		}
		saved, _, err := s.read()
		if err != nil {
			t.Fatal(err)
		}
		src := saved.Sources[0]
		for _, binding := range []string{src.Targets[0].Filter, src.RTSPOutputs[0].Filter, src.SRTOutputs[0].Filter, src.WHIPOutputs[0].Filter, src.VirtualChannels[0].Filter} {
			if (binding == "") != (change == "clear") {
				t.Fatalf("unexpected filter binding after %s", change)
			}
		}
	}
}

func TestConfigurationMatrixEdition(t *testing.T) {
	cfg := matrixTemplate(t, false)
	c, err := config.Parse(historyYAML(t, cfg))
	if err != nil || c.Validate() != nil || app.CheckFeatures(c) != nil {
		t.Fatal("common configuration must be accepted", app.Edition)
	}
	for _, protocol := range []string{"srt", "whip"} {
		t.Run(protocol, func(t *testing.T) {
			cfg := matrixTemplate(t, false)
			if protocol == "srt" {
				cfg.Sources[0].SRTOutputs = []config.SRTOutput{{Disabled: true, URL: "srt://hidden-relay.invalid:9002"}}
			} else {
				cfg.Sources[0].WHIPOutputs = []config.WHIPOutput{{Disabled: true, URL: "https://hidden-relay.invalid/ingest"}}
			}
			if (app.CheckFeatures(&cfg) != nil) != app.Lite {
				t.Fatal("wrong platform support", app.Edition)
			}
			if app.Lite && !app.LiteWeb {
				return // CLI-only edition
			}
			s := testEditor(t)
			installMatrixTemplate(t, s, cfg)
			doc := current(t, s)
			raw := api(t, s, "preview", &doc, 200)
			if bytes.Contains(raw, []byte(`"requires_standard":true`)) != app.LiteWeb {
				t.Fatal("offline template preview omitted edition requirement")
			}
			api(t, s, "save", &doc, 200)
			doc = current(t, s)
			portable := api(t, s, "export", &doc, 200)
			s.gateway = &app.Gateway{} // running mode checks without starting any media
			if app.LiteWeb {
				api(t, s, "save", &doc, 422)
				api(t, s, "trial", &doc, 422)
				assertTemplateImport(t, s, templateImportRequest(s, "?mode=save", doc.Revision, portable), 422)
				if current(t, s).Revision != doc.Revision {
					t.Fatal("unsupported live save replaced disk")
				}
			} else {
				api(t, s, "trial", &doc, 200)
			}
		})
	}
}

func TestConfigurationMatrixPermissions(t *testing.T) {
	s := testEditor(t)
	installMatrixTemplate(t, s, matrixTemplate(t, false))
	s.readOnlyCode = rand.Text()
	doc := current(t, s)
	payload, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"validate", "save", "preview", "export", "trial", "reload", "restore", "rollback"} {
		for _, mode := range []string{"readonly", "foreign", "anonymous"} {
			req := localRequest(s, "/api/"+operation, payload)
			status := http.StatusForbidden
			switch mode {
			case "readonly":
				req.Header.Set("Authorization", "Bearer "+s.readOnlyCode)
			case "foreign":
				req.Header.Set("Origin", "https://example.invalid")
			case "anonymous":
				req.Header.Del("Authorization")
				status = http.StatusUnauthorized
			}
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code != status || bytes.Contains(rec.Body.Bytes(), []byte("hidden-")) {
				t.Fatalf("%s %s returned %d", mode, operation, rec.Code)
			}
		}
		// A successful read also separates the independent anonymous cases
		// so the login limiter cannot mask an endpoint's authorization check.
		if current(t, s).Revision != doc.Revision {
			t.Fatal("forbidden operation changed disk", operation)
		}
	}
}

func TestConfigurationMatrixBrowser(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_CONFIG_MATRIX_BROWSER") != "1" || app.Lite && !app.LiteWeb {
		t.Skip("set STREAMBRIDGE_CONFIG_MATRIX_BROWSER=1 with a Web build")
	}
	s := testEditor(t)
	s.readOnlyCode = rand.Text()
	cfg := matrixTemplate(t, !app.LiteWeb)
	installMatrixTemplate(t, s, cfg)
	out := os.Getenv("STREAMBRIDGE_TEST_ARTIFACTS")
	if out == "" {
		out = t.TempDir()
	} else if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, nil) }()
	cmd := exec.CommandContext(ctx, "node", "../../scripts/configuration-matrix-smoke.cjs")
	cmd.Env = append(os.Environ(),
		"STREAMBRIDGE_TEST_URL="+s.Address(), "STREAMBRIDGE_TEST_CODE="+s.Code(),
		"STREAMBRIDGE_TEST_READONLY="+s.readOnlyCode, "STREAMBRIDGE_TEST_EDITION="+app.Edition,
		"STREAMBRIDGE_TEST_ARTIFACTS="+out)
	output, err := cmd.CombinedOutput()
	cancel()
	if stopErr := <-done; stopErr != nil {
		t.Error(stopErr)
	}
	if err != nil {
		t.Fatalf("browser: %v\n%s", err, strings.NewReplacer(s.Code(), "[redacted]", s.readOnlyCode, "[redacted]").Replace(string(output)))
	}
	saved, _, err := s.read()
	if err != nil || len(saved.Sources) != 1 {
		t.Fatal("invalid final browser save", err)
	}
	source := saved.Sources[0]
	if app.LiteWeb {
		if source.QueueSize != 32 || len(source.SRTOutputs) != 1 || source.SRTOutputs[0].URL != "${SB_MATRIX_RELAY}" {
			t.Fatal("offline editing lost hidden output or placeholder")
		}
		return
	}
	if len(source.SRTOutputs) != 0 || !slices.Equal(source.WHIPOutputs, cfg.Sources[0].WHIPOutputs) {
		t.Fatal("wrong publishing endpoints after confirmed SRT deletion")
	}
	if len(source.RTSPOutputs) != 2 || len(source.Targets) != 1 || source.RTSPOutputs[1].Password != cfg.Sources[0].RTSPOutputs[1].Password ||
		source.Targets[0].Username != cfg.Sources[0].Targets[0].Username {
		t.Fatal("browser save lost masked credentials or references")
	}
	if len(saved.MQTTClients) != 1 || saved.MQTTClients[0].Username != "" || saved.MQTTClients[0].Password != "" {
		t.Fatal("additional MQTT credential removal was ignored")
	}
}
