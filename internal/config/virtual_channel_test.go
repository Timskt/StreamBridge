package config

import (
	"strings"
	"testing"
)

const virtualTemplate = `sip: {listen_address: '127.0.0.1:5060'}
sources:
- id: camera
  url: rtsp://camera.invalid/live
  virtual_channels:
  - id: detail
    name: Detail
    channel_id: detail-channel
    width: 320
    height: 180
    recording: {directory: '${VIRTUAL_RECORDINGS}', post_event_seconds: 2}
    rtsp_outputs: [{path: /detail, username: '${VIRTUAL_USERNAME}', password: '${VIRTUAL_PASSWORD}'}]
    targets:
    - id: platform
      server: '127.0.0.1:15060'
      server_id: server
      domain: test
      device_id: detail-device
      username: '${VIRTUAL_USERNAME}'
      password: '${VIRTUAL_PASSWORD}'
`

func TestVirtualChannelConfigurationExpandsAndDefaults(t *testing.T) {
	raw := []byte(virtualTemplate)
	template, err := ParseTemplate(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := template.ValidateTemplate(); err != nil {
		t.Fatal(err)
	}
	defaults := template.WithDefaults()
	if defaults.RTSPListen != "127.0.0.1:8554" || !defaults.HasGB() || !defaults.Sources[0].OnDemand {
		t.Fatal("virtual-only outputs did not configure listeners and input demand")
	}
	original := template.Sources[0].VirtualChannels[0]
	if original.Targets[0].Username != "${VIRTUAL_USERNAME}" || original.Targets[0].Name != "" || original.Recording.MaxFiles != 0 {
		t.Fatal("raw template was mutated")
	}
	t.Setenv("VIRTUAL_RECORDINGS", t.TempDir())
	t.Setenv("VIRTUAL_USERNAME", "fixture-user")
	t.Setenv("VIRTUAL_PASSWORD", "fixture-secret")
	cfg, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	channel := cfg.Sources[0].VirtualChannels[0]
	target := channel.Targets[0]
	if target.ChannelID != "detail-channel" || target.Name != "Detail" || target.RegistrationID != "detail-device" || target.KeepaliveSeconds != 60 || target.RegisterExpires != 3600 {
		t.Fatal("missing virtual GB defaults")
	}
	if target.Username != "fixture-user" || target.Password != "fixture-secret" || channel.RTSPOutputs[0].Password != "fixture-secret" || channel.Recording.RingMaxMiB != 64 {
		t.Fatal("virtual configuration did not expand references and normalize recorder defaults")
	}
	cfg.SIP.AdvertisedIP = ""
	cfg.SIP.ListenAddress = "0.0.0.0:5060"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "advertised_ip") {
		t.Fatalf("virtual-only GB targets did not require a valid SIP listener: %v", err)
	}
}

func TestVirtualSharedCatalogIdentifiersAreUniquePerPlatform(t *testing.T) {
	cfg := validConfig()
	source := &cfg.Sources[0]
	source.VirtualChannels = []VirtualChannel{{ID: "detail", ChannelID: "virtual-detail", Width: 320, Height: 180}}
	source.Targets[0].VirtualChannels = []string{"detail"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	source.Targets[0].VirtualChannels = []string{"detail", "detail"}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate virtual channel") {
		t.Fatalf("duplicate shared Catalog channel was accepted: %v", err)
	}
	source.Targets[0].VirtualChannels = []string{"detail"}
	source.VirtualChannels[0].ChannelID = source.Targets[0].RegistrationUser()
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate virtual channel") {
		t.Fatalf("conflicting Catalog identity was accepted: %v", err)
	}
}
