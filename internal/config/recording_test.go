package config

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestRecordingDefaultsAndDirectoryEnvironmentReference(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	t.Setenv("RECORDING_ROOT", filepath.Join(t.TempDir(), "private-recordings"))
	cfg := validConfig()
	cfg.Sources[0].Recording = RecordingConfig{Directory: "${RECORDING_ROOT}", LoopSegmentSeconds: 60, PostEventSeconds: 30}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	parsed, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got := parsed.Sources[0].Recording
	if got.Directory != os.Getenv("RECORDING_ROOT") || got.RingMaxMiB != 64 || got.MaxMiB != 1024 || got.MaxFiles != 64 {
		t.Fatalf("unexpected recording defaults: %+v", got)
	}
}

func TestRecordingValidationAndSessionBudget(t *testing.T) {
	for _, recording := range []RecordingConfig{
		{Directory: "relative", LoopSegmentSeconds: 30, MaxMiB: 1, MaxFiles: 2},
		{Directory: "/recordings", PostEventSeconds: 30, MaxMiB: 1, MaxFiles: 2},
		{Directory: "/recordings", LoopSegmentSeconds: 30, MaxMiB: 1, MaxFiles: 1, PostEventSeconds: 30, RingMaxMiB: 1},
	} {
		if err := recording.Validate(); err == nil {
			t.Fatalf("accepted invalid recording config %+v", recording)
		}
	}
	cfg := validConfig()
	cfg.Sources[0].MaxSessions = 1
	cfg.Sources[0].Recording = RecordingConfig{Directory: "/recordings", PostEventSeconds: 30, RingMaxMiB: 1, MaxMiB: 2, MaxFiles: 4}
	if err := cfg.ValidateTemplate(); err == nil {
		t.Fatalf("recording/session budget conflict was accepted: %v", err)
	}
}

func TestSourceIDsCannotEscapeRecordingSubdirectories(t *testing.T) {
	for _, id := range []string{".", ".."} {
		cfg := validConfig()
		cfg.Sources[0].ID = id
		if err := cfg.ValidateTemplate(); err == nil {
			t.Fatalf("accepted path-like source id %q", id)
		}
	}
}

func TestRecordingCanBeTheOnlySourceOutput(t *testing.T) {
	cfg := validConfig()
	cfg.Sources[0].Targets = nil
	cfg.Sources[0].Recording = RecordingConfig{Directory: "/recordings", LoopSegmentSeconds: 60, MaxMiB: 4, MaxFiles: 4}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("recording-only source rejected: %v", err)
	}
}
