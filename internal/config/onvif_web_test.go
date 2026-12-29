package config

import (
	"strings"
	"testing"
)

func TestONVIFWebControlIsOptInAndRequiresExclusiveDeviceEndpoint(t *testing.T) {
	cfg := validConfig()
	camera := ONVIFConfig{Endpoint: "http://Camera.invalid:080/first", Username: "user", Password: `${TEST_PASSWORD}`,
		RequestTimeoutSecs: 5, WatchdogSecs: 2, SpeedScale: .5}
	cfg.Sources[0].ONVIF = camera
	second := cfg.Sources[0]
	second.ID = "second"
	second.ONVIF.Endpoint = "http://camera.invalid./second"
	second.ONVIF.ProfileToken = "another-profile"
	second.Targets = []Platform{second.Targets[0]}
	second.Targets[0].DeviceID, second.Targets[0].ChannelID = "camera-002", "channel-002"
	cfg.Sources = append(cfg.Sources, second)
	if err := cfg.ValidateTemplate(); err != nil {
		t.Fatalf("old configurations that leave Web PTZ disabled: %v", err)
	}
	for i := range cfg.Sources {
		cfg.Sources[i].ONVIF.WebControl = true
		err := cfg.ValidateTemplate()
		if err == nil || !strings.Contains(err.Error(), "shares an ONVIF device") || strings.Contains(err.Error(), "TEST_PASSWORD") {
			t.Fatal("shared actuator with Web enabled was not rejected safely")
		}
		cfg.Sources[i].ONVIF.WebControl = false
	}
	cfg.Sources[0].ONVIF.WebControl = true
	cfg.Sources[1].Disabled = true
	if err := cfg.ValidateTemplate(); err != nil {
		t.Fatalf("disabled source was treated as an active PTZ owner: %v", err)
	}
	cfg.Sources[0].ONVIF.Endpoint = ""
	if err := cfg.ValidateTemplate(); err == nil || !strings.Contains(err.Error(), "web_control requires an endpoint") {
		t.Fatal("Web PTZ option without a device endpoint was accepted")
	}
}
