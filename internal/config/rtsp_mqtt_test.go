package config

import "testing"

func TestPureRTSPConfigurationNeedsNoSIPListener(t *testing.T) {
	cfg := validConfig()
	cfg.SIP = SIPConfig{}
	cfg.Sources[0].Targets = nil
	cfg.Sources[0].RTSPOutputs = []RTSPOutput{{Path: "/live/cam", Username: "viewer", Password: "private"}}
	cfg.RTSPListen = ""
	if err := cfg.ValidateTemplate(); err != nil {
		t.Fatal(err)
	}
	if cfg.RTSPListen != "" {
		t.Fatal("template validation mutated the caller")
	}
	cfg.applyDefaults()
	if cfg.RTSPListen != "127.0.0.1:8554" {
		t.Fatal("missing local RTSP listener default")
	}
}

func TestRTSPOutputCredentialsAndDestinationsAreUnique(t *testing.T) {
	for _, outputs := range [][]RTSPOutput{
		{{Path: "live/cam", Username: "viewer"}},
		{{Path: "live/cam", Username: "viewer", Password: "pass"}, {Path: "/live/cam", Username: "other", Password: "pass"}},
		{{PublishURL: "rtsp://user:pass@camera.invalid/live", Username: "viewer", Password: "pass"}},
		{{Path: "../cam", Username: "viewer", Password: "pass"}},
	} {
		if err := ValidateRTSP("127.0.0.1:8554", outputs); err == nil {
			t.Fatal("accepted a conflicting or invalid output")
		}
	}
	if err := ValidateRTSP("127.0.0.1:8554", []RTSPOutput{{Path: "/live/cam", Username: "viewer", Password: "pass"}, {PublishURL: "rtsp://camera.invalid/live"}}); err != nil {
		t.Fatal(err)
	}
}

func TestMQTTOverlayConfigurationValidation(t *testing.T) {
	cfg := MQTTConfig{Broker: "mqtts://broker.invalid:8883", ClientID: "edge-1"}
	if err := ValidateMQTT(cfg); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []MQTTConfig{
		{Broker: "mqtt://user:secret@broker.invalid", ClientID: "edge"},
		{Broker: "mqtt://broker.invalid", ClientID: "edge", Password: "secret"},
		{Broker: "mqtt://broker.invalid", ClientID: "edge", TopicPrefix: "stream/+/+"},
		{Broker: "mqtt://broker.invalid", ClientID: "edge", KeepAliveSeconds: 3601},
	} {
		if err := ValidateMQTT(invalid); err == nil {
			t.Fatal("accepted an invalid broker or topic")
		}
	}
}

func TestTemplateDistinctPublishURLsRemainDistinct(t *testing.T) {
	cfg := validConfig()
	cfg.Sources[0].Targets = nil
	cfg.Sources[0].RTSPOutputs = []RTSPOutput{
		{PublishURL: "$" + "{PUBLISH_A}", Username: "u", Password: "p"},
		{PublishURL: "$" + "{PUBLISH_B}", Username: "u", Password: "p"},
	}
	if err := cfg.ValidateTemplate(); err != nil {
		t.Fatal(err)
	}
}
