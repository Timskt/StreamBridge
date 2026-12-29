package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadExpandsEnvironmentAndDefaults(t *testing.T) {
	t.Setenv("TEST_CAMERA_URL", "rtsp://camera.invalid/live")
	t.Setenv("TEST_GB_PASSWORD", "do-not-print")
	path := writeConfig(t, `sip:
  listen_address: 127.0.0.1:5060
sources:
  - id: camera
    url: ${TEST_CAMERA_URL}
    targets:
      - id: destination
        server: 127.0.0.1:5061
        server_id: 34020000002000000001
        domain: 3402000000
        device_id: 34020000001320000001
        channel_id: 34020000001320000001
        username: device-user
        password: ${TEST_GB_PASSWORD}
`)

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.SIP.RTPPortMin != 30000 || cfg.SIP.RTPPortMax != 30100 {
		t.Fatalf("unexpected RTP defaults: %d-%d", cfg.SIP.RTPPortMin, cfg.SIP.RTPPortMax)
	}
	if cfg.Sources[0].Targets[0].Password != "do-not-print" {
		t.Fatal("environment variable was not expanded")
	}
	if cfg.Sources[0].Targets[0].Disabled {
		t.Fatal("a legacy GB target without the disabled field must remain enabled")
	}
	if cfg.Sources[0].RTSPTransport != "auto" {
		t.Fatalf("unexpected default RTSP transport: %s", cfg.Sources[0].RTSPTransport)
	}
	src := cfg.Sources[0]
	if src.ReadTimeoutSecs != 10 || src.IdleTimeoutSecs != 10 || src.OnDemand || src.QueueSize != 64 || src.MaxSessions != 0 || src.QueueMaxKiB != DefaultQueueMaxKiB || src.QueueMaxMS != DefaultQueueMaxMS || src.PSMuxRateKbps != 0 {
		t.Fatal("unexpected source defaults for old configuration")
	}
	if src.PrimaryProbeSecs != 0 {
		t.Fatal("source without a backup received a primary probe interval")
	}
	if cfg.SchemaVersion != CurrentSchemaVersion {
		t.Fatalf("unexpected schema version %d", cfg.SchemaVersion)
	}
}

func TestQueueBudgetsApplyDefaultsAndKeepExplicitValues(t *testing.T) {
	cfg := validConfig()
	cfg.Sources[0].QueueMaxKiB = 0
	cfg.Sources[0].QueueMaxMS = 0
	cfg.applyDefaults()
	if got := cfg.Sources[0]; got.QueueMaxKiB != DefaultQueueMaxKiB || got.QueueMaxMS != DefaultQueueMaxMS {
		t.Fatalf("unbounded queue defaults were retained: bytes=%d KiB age=%d ms", got.QueueMaxKiB, got.QueueMaxMS)
	}

	cfg.Sources[0].QueueMaxKiB = 1024
	cfg.Sources[0].QueueMaxMS = 750
	cfg.applyDefaults()
	if got := cfg.Sources[0]; got.QueueMaxKiB != 1024 || got.QueueMaxMS != 750 {
		t.Fatalf("explicit queue budgets changed: bytes=%d KiB age=%d ms", got.QueueMaxKiB, got.QueueMaxMS)
	}
}

func TestPrimaryProbeDefaultsOnlyForConfiguredBackup(t *testing.T) {
	cfg := validConfig()
	cfg.Sources[0].BackupURL = "rtsp://backup.invalid/live"
	cfg.applyDefaults()
	if got := cfg.Sources[0].PrimaryProbeSecs; got != 30 {
		t.Fatalf("primary probe default = %d seconds, want 30", got)
	}
	cfg.Sources[0].PrimaryProbeSecs = 3600
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.Sources[0].PrimaryProbeSecs = 4
	if err := cfg.ValidateTemplate(); err == nil {
		t.Fatal("accepted primary probe interval below five seconds")
	}
	cfg.Sources[0].PrimaryProbeSecs = 3601
	if err := cfg.ValidateTemplate(); err == nil {
		t.Fatal("accepted primary probe interval over one hour")
	}
}

func TestRejectsFutureSchemaVersion(t *testing.T) {
	for _, version := range []string{"99", "-1"} {
		if _, err := Parse([]byte("schema_version: " + version + "\nsources: []\n")); err == nil {
			t.Fatal("accepted unsupported schema version", version)
		}
	}
}

func TestSourceLimitValidation(t *testing.T) {
	cfg := validConfig()
	src := &cfg.Sources[0]
	for field, maximum := range map[*int]int{&src.QueueSize: 1024, &src.MaxSessions: 65535, &src.QueueMaxMS: 60000, &src.QueueMaxKiB: 1048576, &src.ReadTimeoutSecs: 3600, &src.IdleTimeoutSecs: 3600, &src.PrimaryProbeSecs: 3600, &src.PSMuxRateKbps: 1677721} {
		for _, invalid := range []int{-1, maximum + 1} {
			*field = invalid
			if err := cfg.ValidateTemplate(); err == nil {
				t.Fatalf("accepted limit %d with maximum %d", invalid, maximum)
			}
		}
		*field = maximum
		if err := cfg.ValidateTemplate(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestONVIFCredentialsExpandWithoutRecursivelyExpandingValues(t *testing.T) {
	t.Setenv("TEST_CAMERA_URL", "rtsp://camera.invalid/live?token=$value")
	t.Setenv("TEST_ONVIF_USER", "camera-user")
	t.Setenv("TEST_ONVIF_PASSWORD", "literal-$5$hash")
	path := writeConfig(t, `sip:
  listen_address: 127.0.0.1:5060
sources:
  - id: camera
    url: ${TEST_CAMERA_URL}
    onvif:
      endpoint: http://camera.invalid/onvif/device_service
      username: ${TEST_ONVIF_USER}
      password: ${TEST_ONVIF_PASSWORD}
    targets:
      - id: destination
        server: 127.0.0.1:5061
        server_id: server
        domain: domain
        device_id: device
        channel_id: channel
        username: device-user
        password: platform-password
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.Sources[0].URL != "rtsp://camera.invalid/live?token=$value" || cfg.Sources[0].ONVIF.Password != "literal-$5$hash" {
		t.Fatal("environment values were modified")
	}
	if cfg.Sources[0].ONVIF.RequestTimeoutSecs != 5 || cfg.Sources[0].ONVIF.WatchdogSecs != 2 || cfg.Sources[0].ONVIF.SpeedScale != 0.5 {
		t.Fatal("unexpected ONVIF defaults")
	}
}

func TestLoadRejectsMissingVariableWithinValue(t *testing.T) {
	const missing = "STREAMBRIDGE_TEST_UNSET"
	t.Setenv(missing, "")
	if err := os.Unsetenv(missing); err != nil {
		t.Fatal(err)
	}
	path := writeConfig(t, "sources:\n  - url: private-prefix-${STREAMBRIDGE_TEST_UNSET}\n")
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), missing) || strings.Contains(err.Error(), "private-prefix") {
		t.Fatalf("expected a missing variable name without its enclosing value, got %v", err)
	}
}

func TestValidateRequiresAdvertisedIPForWildcardSIPListener(t *testing.T) {
	cfg := validConfig()
	cfg.SIP.ListenAddress = "0.0.0.0:5060"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "advertised_ip is required") {
		t.Fatalf("expected wildcard advertised IP error, got %v", err)
	}
	for _, host := range []string{"0.0.0.0", "255.255.255.255", "224.0.1.1", "::1"} {
		cfg.SIP.AdvertisedIP = host
		if err := cfg.Validate(); err == nil {
			t.Errorf("invalid IPv4 Contact address %q accepted", host)
		}
	}
}

func TestValidateRejectsUnsafeSIPIdentifiers(t *testing.T) {
	cfg := validConfig()
	cfg.Sources[0].Targets[0].Username = "device\r\nVia: injected"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected header-injection identifier to be rejected")
	}
}

func TestValidateRejectsMissingSecretWithoutEchoingValue(t *testing.T) {
	cfg := validConfig()
	cfg.Sources[0].Targets[0].Password = ""
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "password is empty") {
		t.Fatalf("expected missing password error, got %v", err)
	}
	if strings.Contains(err.Error(), "rtsp://") {
		t.Fatalf("validation error leaked the RTSP URL: %v", err)
	}
}

func TestValidateRejectsDuplicateDeviceOnSamePlatform(t *testing.T) {
	cfg := validConfig()
	first := cfg.Sources[0].Targets[0]
	second := first
	second.ID = "destination-2"
	cfg.Sources[0].Targets = append(cfg.Sources[0].Targets, second)
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate device id") {
		t.Fatalf("expected duplicate device id error, got %v", err)
	}
}

func TestValidateMediaIPs(t *testing.T) {
	cfg := validConfig()
	target := &cfg.Sources[0].Targets[0]
	target.MediaIPs = []string{"192.0.2.5", "192.0.2.6"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"", "192.0.2.0/24", "example.com", "0.0.0.0", "224.0.0.1", "255.255.255.255", "::1"} {
		target.MediaIPs[1] = invalid
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "media_ips") {
			t.Errorf("expected invalid media_ips for %q, got %v", invalid, err)
		}
	}
}

func validConfig() *Config {
	cfg := &Config{
		SIP:      SIPConfig{ListenAddress: "127.0.0.1:5060", RTPPortMin: 30000, RTPPortMax: 30100},
		LogLevel: "info",
		Sources: []Source{{
			ID:        "camera",
			URL:       "rtsp://camera.invalid/live",
			Reconnect: ReconnectConfig{MinDelay: 2_000_000_000, MaxDelay: 30_000_000_000},
			Targets: []Platform{{
				ID: "destination", Server: "127.0.0.1:5061", ServerID: "34020000002000000001",
				Domain: "3402000000", DeviceID: "34020000001320000001", ChannelID: "34020000001320000001",
				Username: "device-user", Password: "secret",
				RegisterExpires: 3600, KeepaliveSeconds: 60,
			}},
		}},
	}
	return cfg
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestResizeLayer(t *testing.T) {
	valid := FilterLayer{Type: "resize", Width: 1280, Height: 720}
	if err := validateLayer(valid); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*FilterLayer){
		func(l *FilterLayer) { l.X = 1 },
		func(l *FilterLayer) { l.Width = 0 },
		func(l *FilterLayer) { l.Height = 721 },
		func(l *FilterLayer) { l.Width = 8194 },
		func(l *FilterLayer) { l.YPercent = new(50.0) },
	} {
		layer := valid
		change(&layer)
		if validateLayer(layer) == nil {
			t.Fatalf("accepted invalid resize: %+v", layer)
		}
	}
}
