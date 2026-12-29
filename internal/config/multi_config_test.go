package config

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestValidateSupportsMultipleSourcesAndGBTargets(t *testing.T) {
	cfg := validConfig()
	firstSource := &cfg.Sources[0]
	secondTarget := firstSource.Targets[0]
	secondTarget.ID = "destination-b"
	secondTarget.Server = "127.0.0.1:5062"
	secondTarget.DeviceID = "device-b"
	secondTarget.ChannelID = "channel-b"
	firstSource.Targets = append(firstSource.Targets, secondTarget)

	secondSource := firstSource
	copySource := *secondSource
	copySource.ID = "camera-2"
	copySource.URL = "rtsp://camera-2.invalid/live"
	copySource.Targets = append([]Platform(nil), secondSource.Targets...)
	for i := range copySource.Targets {
		copySource.Targets[i].ID += "-camera-2"
		copySource.Targets[i].DeviceID += "-2"
		copySource.Targets[i].ChannelID += "-2"
	}
	cfg.Sources = append(cfg.Sources, copySource)

	if err := cfg.Validate(); err != nil {
		t.Fatalf("multiple sources and destinations should be valid: %v", err)
	}
}

func TestValidateVirtualChannelsAndRejectsUnsafeRanges(t *testing.T) {
	cfg := validConfig()
	cfg.Filters = append(cfg.Filters, Filter{ID: "detail", Layers: []FilterLayer{{Type: "sharpen"}}})
	cfg.Sources[0].VirtualChannels = []VirtualChannel{{ID: "wide", Name: "Wide", ChannelID: "channel-wide", X: 0, Y: 0, Width: 640, Height: 360, OutputWidth: 320, OutputHeight: 180, Filter: "detail"}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid virtual channel rejected: %v", err)
	}
	cfg.Sources[0].VirtualChannels[0].ID = "bad/id"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "virtual channel") {
		t.Fatalf("unsafe virtual channel id not rejected: %v", err)
	}
	cfg.Sources[0].VirtualChannels[0].ID = "wide"
	cfg.Sources[0].VirtualChannels[0].Width = 641
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "width") {
		t.Fatalf("odd virtual channel width not rejected: %v", err)
	}
	cfg.Sources[0].VirtualChannels[0].Width = 640
	cfg.RTSPListen = "127.0.0.1:8554"
	cfg.Sources[0].VirtualChannels[0].RTSPOutputs = []RTSPOutput{{Path: "/virtual/detail", Username: "viewer", Password: "secret"}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("virtual RTSP output rejected: %v", err)
	}
	cfg.Sources[0].VirtualChannels[0].RTSPOutputs[0].Filter = "detail"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "second filter") {
		t.Fatalf("virtual RTSP second filter was accepted: %v", err)
	}
	cfg.Sources[0].VirtualChannels[0].Width = 640
	cfg.Sources[0].Targets = nil
	if !cfg.Sources[0].onlyVirtualChannels() {
		t.Fatal("virtual-only source was not recognized for on-demand input")
	}
	cfg.Sources[0].Targets = append(cfg.Sources[0].Targets, validConfig().Sources[0].Targets[0])
	if cfg.Sources[0].onlyVirtualChannels() {
		t.Fatal("source with a direct target was incorrectly marked virtual-only")
	}
}

func TestValidateChecksGBTargetSchedule(t *testing.T) {
	cfg := validConfig()
	cfg.Sources[0].Targets[0].Schedule = &Schedule{
		TimeZone: "Asia/Shanghai", Start: "08:00", End: "18:00", Days: []string{"mon", "fri"},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid GB schedule rejected: %v", err)
	}
	cfg.Sources[0].Targets[0].Schedule.TimeZone = "Local"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "schedule") {
		t.Fatalf("invalid GB schedule not reported: %v", err)
	}
}

func TestValidateResourceLimits(t *testing.T) {
	cfg := validConfig()
	cfg.MemoryLimitMiB = 64
	cfg.MaxProcs = 2
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.MemoryLimitMiB = 31
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "memory_limit_mib") {
		t.Fatalf("invalid memory cap not rejected: %v", err)
	}
	cfg.MemoryLimitMiB = 0
	cfg.MaxProcs = 257
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "max_procs") {
		t.Fatalf("invalid scheduler cap not rejected: %v", err)
	}
}

func TestAllGBTargetsMayBeDisabledWithoutLosingSettings(t *testing.T) {
	cfg := validConfig()
	source := &cfg.Sources[0]
	main := &source.Targets[0]
	main.Disabled = true
	main.Password = "${TEST_DISABLED_TARGET_PASSWORD}"
	main.Schedule = &Schedule{TimeZone: "Asia/Shanghai", Start: "08:00", End: "18:00", Days: []string{"mon"}}
	channelTarget := *main
	channelTarget.ID, channelTarget.DeviceID, channelTarget.ChannelID = "detail", "device-detail", "channel-detail"
	source.VirtualChannels = []VirtualChannel{{ID: "detail", Width: 160, Height: 96, Targets: []Platform{channelTarget}}}
	if err := cfg.ValidateTemplate(); err != nil || !cfg.HasGB() {
		t.Fatalf("saved targets must remain valid and keep the SIP listener available: %v", err)
	}
	yamlData, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	yamlConfig, err := ParseTemplate(yamlData)
	if err != nil {
		t.Fatal(err)
	}
	jsonData, err := json.Marshal(yamlConfig)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip Config
	if err := json.Unmarshal(jsonData, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if next := roundTrip.Sources[0]; !reflect.DeepEqual(next.Targets[0], *main) || !reflect.DeepEqual(next.VirtualChannels[0].Targets[0], channelTarget) {
		t.Fatal("disabled platform, schedule or credential reference changed across YAML and JSON")
	}
	roundTrip.Sources[0].VirtualChannels[0].Targets[0].DeviceID = main.DeviceID
	if err := roundTrip.ValidateTemplate(); err == nil {
		t.Fatal("disabled targets must still reserve their registration identities")
	}
}

func TestValidateRejectsNonFiniteONVIFSpeedScale(t *testing.T) {
	cfg := validConfig()
	cfg.Sources[0].ONVIF = ONVIFConfig{Endpoint: "http://camera.invalid/onvif/device_service", Username: "camera", Password: "secret", RequestTimeoutSecs: 5, WatchdogSecs: 2, SpeedScale: 0.5}
	cfg.Sources[0].ONVIF.SpeedScale = math.NaN()
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected invalid speed scale to be rejected")
	}
}

func TestValidateRejectsDuplicateChannelOnSamePlatform(t *testing.T) {
	cfg := validConfig()
	duplicate := cfg.Sources[0].Targets[0]
	duplicate.ID = "duplicate"
	duplicate.DeviceID = "another-device"
	cfg.Sources[0].Targets = append(cfg.Sources[0].Targets, duplicate)
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected duplicate GB channel to be rejected")
	}
}

func TestRegistrarIdentitiesAcrossSources(t *testing.T) {
	cfg := validConfig()
	first := &cfg.Sources[0].Targets[0]
	first.Server = "Registrar.invalid:5061"
	second := cfg.Sources[0]
	second.ID = "another-camera"
	second.Targets = []Platform{*first}
	other := &second.Targets[0]
	other.Server = "registrar.invalid:05061"
	other.Domain = "another-domain"
	other.DeviceID, other.ChannelID = "second", "second-channel"
	cfg.Sources = append(cfg.Sources, second)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("shared authentication username with distinct devices: %v", err)
	}
	other.RegistrationID = first.DeviceID
	if err := cfg.Validate(); err == nil {
		t.Fatal("explicit AOR collided with the first camera's default Contact")
	}
	first.RegistrationID, other.RegistrationID = "shared", "shared"
	if err := cfg.Validate(); err == nil {
		t.Fatal("different domains must not produce identical Contacts on one registrar")
	}
	other.Server = "registrar.invalid:5062"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("distinct registrars: %v", err)
	}
}
