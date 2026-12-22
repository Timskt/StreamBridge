package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"streambridge/internal/config"
)

func TestMigratePreservesTemplateAndRejectsOverwrite(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "old.yaml")
	output := filepath.Join(dir, "v1.yaml")
	example, err := os.ReadFile("../../configs/gateway.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	raw := bytes.Replace(example, []byte("schema_version: 1"), []byte("# example comment"), 1)
	if err := os.WriteFile(source, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CAMERA_RTSP_URL", "resolved-value")
	command := []string{"migrate", "--config", source, "--out", output}
	if err := run(command); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(output)
	if err != nil || !bytes.Contains(got, []byte("# example comment")) || !bytes.Contains(got, []byte("${CAMERA_RTSP_URL}")) || bytes.Contains(got, []byte("resolved-value")) {
		t.Fatal("migration lost comments or expanded an environment value")
	}
	cfg, err := config.ParseTemplate(got)
	if err != nil || cfg.SchemaVersion != config.CurrentSchemaVersion {
		t.Fatal("incorrect schema", err)
	}
	if run(command) == nil {
		t.Fatal("overwrote existing output")
	}
	original, err := os.ReadFile(source)
	if err != nil || !bytes.Equal(original, raw) {
		t.Fatal("modified input")
	}
	if err := os.WriteFile(source, append([]byte("schema_version: 99\n"), raw...), 0600); err != nil {
		t.Fatal(err)
	}
	command[4] = output + ".other"
	if run(command) == nil {
		t.Fatal("downgraded unknown schema")
	}
	if _, err := os.Stat(command[4]); !os.IsNotExist(err) {
		t.Fatal("published invalid template")
	}
}
