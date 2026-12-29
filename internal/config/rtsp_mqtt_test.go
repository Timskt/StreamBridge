package config

import (
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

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

func TestSRTOutputValidationAndEnvironmentExpansion(t *testing.T) {
	t.Setenv("TEST_SRT_PASSPHRASE", "local-test-passphrase")
	path := writeConfig(t, `sources:
  - id: camera
    url: rtsp://camera.invalid/live
    srt_outputs:
      - url: "srt://127.0.0.1:9000?passphrase=${TEST_SRT_PASSPHRASE}"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sources[0].SRTOutputs[0].URL != "srt://127.0.0.1:9000?passphrase=local-test-passphrase" {
		t.Fatal("SRT URL environment variable was not expanded")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}

	template := Config{Sources: []Source{{ID: "camera", URL: "rtsp://camera.invalid/live", SRTOutputs: []SRTOutput{{URL: "srt://127.0.0.1:9000?passphrase=${SRT_SECRET}"}}}}}
	if err := template.ValidateTemplate(); err != nil {
		t.Fatalf("SRT passphrase environment template rejected: %v", err)
	}
	template.Sources[0].SRTOutputs = []SRTOutput{{URL: "${SRT_OUTPUT_A}"}, {URL: "${SRT_OUTPUT_B}"}}
	if err := template.ValidateTemplate(); err != nil {
		t.Fatalf("distinct SRT URL variables should remain distinct templates: %v", err)
	}
	for _, output := range []SRTOutput{
		{URL: "rtsp://127.0.0.1:9000/live"},
		{URL: "srt://127.0.0.1/live"},
		{URL: "srt://127.0.0.1:9000?passphrase=short"},
	} {
		if err := ValidateSRT([]SRTOutput{output}); err == nil {
			t.Fatalf("accepted invalid SRT URL %q", output.URL)
		} else if strings.Contains(err.Error(), "short") {
			t.Fatal("SRT validation error exposed a URL component")
		}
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

func TestWebhookValidationAndDefaults(t *testing.T) {
	cfg := Config{Webhook: WebhookConfig{Endpoint: "https://alerts.invalid/hook"}}
	cfg.applyDefaults()
	if cfg.Webhook.TimeoutSeconds != 5 || cfg.Webhook.QueueSize != 64 {
		t.Fatalf("unexpected defaults %+v", cfg.Webhook)
	}
	if err := ValidateWebhook(cfg.Webhook); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []WebhookConfig{
		{Endpoint: "file:///tmp/out", TimeoutSeconds: 5, QueueSize: 4},
		{Endpoint: "https://user:pass@alerts.invalid", TimeoutSeconds: 5, QueueSize: 4},
		{Endpoint: "https://alerts.invalid", TimeoutSeconds: 31, QueueSize: 4},
		{Endpoint: "https://alerts.invalid", TimeoutSeconds: 5, QueueSize: 0},
	} {
		if err := ValidateWebhook(invalid); err == nil {
			t.Fatal("accepted invalid webhook configuration")
		}
	}
}

func TestWHIPTemplateEnvironmentExpansionAndValidation(t *testing.T) {
	cfg := validConfig()
	cfg.Sources[0].Targets = nil
	cfg.Sources[0].WHIPOutputs = []WHIPOutput{{URL: "${WHIP_ENDPOINT}"}}
	if err := cfg.ValidateTemplate(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WHIP_ENDPOINT", "https://whip.invalid/ingest?token=local-test-value")
	yaml, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(yaml)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Sources[0].WHIPOutputs[0].URL != os.Getenv("WHIP_ENDPOINT") {
		t.Fatal("WHIP endpoint environment variable was not expanded")
	}
	if err := ValidateWHIP([]WHIPOutput{{URL: "file:///tmp/endpoint"}}); err == nil {
		t.Fatal("invalid WHIP endpoint was accepted")
	}
}

func TestFilterMaxWorkersValidation(t *testing.T) {
	cfg := validConfig()
	cfg.FilterMaxWorkers = 256
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.FilterMaxWorkers = 257
	if err := cfg.Validate(); err == nil {
		t.Fatal("excessive FFmpeg concurrency cap was accepted")
	}
}

func TestWebhookEndpointExpandsAndValidatesAsEnvironmentTemplate(t *testing.T) {
	t.Setenv("TEST_WEBHOOK_ENDPOINT", "https://alerts.invalid/hook?token=local-token")
	path := writeConfig(t, `webhook:
  endpoint: ${TEST_WEBHOOK_ENDPOINT}
sources:
  - id: camera
    url: rtsp://camera.invalid/live
    srt_outputs:
      - url: srt://127.0.0.1:9000
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Webhook.Endpoint != "https://alerts.invalid/hook?token=local-token" {
		t.Fatal("webhook endpoint environment variable was not expanded")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	template := Config{
		Webhook: WebhookConfig{Endpoint: "${WEBHOOK_ENDPOINT}", Secret: "${WEBHOOK_SECRET}"},
		Sources: []Source{{ID: "camera", URL: "rtsp://camera.invalid/live", SRTOutputs: []SRTOutput{{URL: "srt://127.0.0.1:9000"}}}},
	}
	if err := template.ValidateTemplate(); err != nil {
		t.Fatalf("webhook environment references should validate: %v", err)
	}
}

func TestValidateSupportsBoundedMQTTClientList(t *testing.T) {
	cfg := validConfig()
	cfg.MQTTClients = []MQTTConfig{{Broker: "mqtt://broker-a.invalid", ClientID: "edge-a"}, {Broker: "mqtt://broker-b.invalid", ClientID: "edge-b"}}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.MQTT = cfg.MQTTClients[0]
	if err := cfg.Validate(); err == nil {
		t.Fatal("duplicate MQTT client ID across config sections was accepted")
	}
	cfg.MQTT = MQTTConfig{}
	cfg.MQTTClients[1].ClientID = cfg.MQTTClients[0].ClientID
	if err := cfg.ValidateTemplate(); err != nil {
		t.Fatal("different brokers rejected a reusable client ID:", err)
	}
	cfg.MQTTClients[1].Broker = cfg.MQTTClients[0].Broker
	if err := cfg.ValidateTemplate(); err == nil {
		t.Fatal("duplicate MQTT client ID on one broker was accepted in the editor template")
	}
	cfg.MQTTClients = make([]MQTTConfig, 9)
	if err := cfg.Validate(); err == nil {
		t.Fatal("more than eight MQTT clients were accepted")
	}
}

func TestValidateMQTTClientIdentityNormalizesWebSocketEndpoint(t *testing.T) {
	cfg := validConfig()
	cfg.MQTTClients = []MQTTConfig{
		{Broker: "ws://Broker.invalid/control?tenant=a", ClientID: "edge-a"},
		{Broker: "WS://broker.invalid/control?tenant=b", ClientID: "edge-a"},
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("different websocket routes were treated as the same endpoint: %v", err)
	}
	cfg.MQTTClients[1].Broker = "WS://broker.invalid/control?tenant=a"
	if err := cfg.Validate(); err == nil {
		t.Fatal("scheme case and host case bypassed same endpoint client ID detection")
	}
}

func TestWebhookReceiverList(t *testing.T) {
	cfg := validConfig()
	cfg.Webhooks = []WebhookConfig{{Endpoint: "$" + "{HOOK_ONE}", Secret: "$" + "{HOOK_SIGN}"}, {Endpoint: "http://localhost:$" + "{HOOK_PORT}/two"}}
	if err := cfg.ValidateTemplate(); err != nil {
		t.Fatal(err)
	}
	if cfg.Webhooks[0].QueueSize != 0 || !IsReference(cfg.Webhooks[0].Endpoint) {
		t.Fatal("template was mutated")
	}
	t.Setenv("HOOK_ONE", "https://alerts.invalid/one")
	t.Setenv("HOOK_SIGN", "example")
	t.Setenv("HOOK_PORT", "8787")
	loaded := cfg.WithDefaults()
	if err := loaded.expandEnvironment(); err != nil {
		t.Fatal(err)
	}
	if err := loaded.Validate(); err != nil {
		t.Fatal(err)
	}
	if loaded.Webhooks[0].Secret != "example" || loaded.Webhooks[1].QueueSize != 64 || loaded.Webhooks[1].TimeoutSeconds != 5 {
		t.Fatal("missing defaults or environment expansion")
	}
	loaded.Webhook = loaded.Webhooks[0]
	if loaded.Validate() == nil {
		t.Fatal("accepted duplicate primary endpoint")
	}
	loaded.Webhook = WebhookConfig{}
	loaded.Webhooks[0] = loaded.Webhooks[1]
	if loaded.Validate() == nil {
		t.Fatal("accepted duplicate additional endpoint")
	}
	loaded.Webhooks = nil
	for i := 0; i < 9; i++ {
		loaded.Webhooks = append(loaded.Webhooks, WebhookConfig{Endpoint: "https://alerts.invalid/" + string(rune('a'+i)), TimeoutSeconds: 5, QueueSize: 1})
	}
	if loaded.Validate() == nil {
		t.Fatal("accepted nine receivers")
	}
	loaded.Webhooks = loaded.Webhooks[:8]
	if err := loaded.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestDisabledMQTTAndWebhookRetainEnvironmentReferences(t *testing.T) {
	const file = `sources:
  - id: camera
    url: rtsp://127.0.0.1:1/input
    rtsp_outputs: [{path: /camera, username: test, password: fake}]
mqtt:
  disabled: true
  broker: ${SB_PAUSED_MQTT_BROKER}
  client_id: paused
  username: ${SB_PAUSED_MQTT_USER}
  password: ${SB_PAUSED_MQTT_PASSWORD}
  workflow_ids: [sensors]
webhooks:
  - disabled: true
    endpoint: ${SB_PAUSED_HOOK_URL}
    secret: ${SB_PAUSED_HOOK_SECRET}
`
	template, err := ParseTemplate([]byte(file))
	if err != nil || template.ValidateTemplate() != nil {
		t.Fatalf("paused entries failed template validation: %v", err)
	}
	cfg, err := Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if !EqualMQTT(cfg.MQTT, template.WithDefaults().MQTT) || cfg.Webhooks[0] != template.WithDefaults().Webhooks[0] {
		t.Fatal("paused entry environment references were changed")
	}
	if cfg.HasMQTT() || cfg.HasMQTTWorkflows() || cfg.HasWebhooks() {
		t.Fatal("paused integrations require live workers")
	}
	cfg.Webhooks[0].Endpoint = "invalid-url"
	if cfg.Validate() == nil {
		t.Fatal("invalid URL escaped validation while disabled")
	}
	resumedFile := []byte(strings.ReplaceAll(file, "disabled: true", "disabled: false"))
	if _, err := Parse(resumedFile); err == nil {
		t.Fatal("resumed entries silently skipped missing environment variables")
	}
	t.Setenv("SB_PAUSED_MQTT_BROKER", "tcp://127.0.0.1:1883")
	t.Setenv("SB_PAUSED_MQTT_USER", "local-user")
	t.Setenv("SB_PAUSED_MQTT_PASSWORD", "local-pass")
	t.Setenv("SB_PAUSED_HOOK_URL", "http://127.0.0.1:8080/hook")
	t.Setenv("SB_PAUSED_HOOK_SECRET", "local-key")
	resumed, err := Parse(resumedFile)
	if err != nil || resumed.Validate() != nil {
		t.Fatalf("resumed entries did not resolve: %v", err)
	}
	if !resumed.HasMQTT() || !resumed.HasMQTTWorkflows() || !resumed.HasWebhooks() || resumed.MQTT.Broker != "tcp://127.0.0.1:1883" || resumed.Webhooks[0].Secret != "local-key" {
		t.Fatal("resumed integrations did not resolve and enable")
	}
}
