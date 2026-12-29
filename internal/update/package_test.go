package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLocalPackageInstallAndDryRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a local shell script as the release executable")
	}
	const name = "streambridge-linux-amd64.tar.gz"
	const old = "previously installed executable"
	const prior = "earlier rollback image"
	const next = "#!/bin/sh\ncase \"$1\" in version) echo v1.2.3;; validate) test -f \"$3\";; *) exit 2;; esac\n"
	dir := t.TempDir()
	exe := filepath.Join(dir, "gateway")
	archive := filepath.Join(dir, name)
	sums := filepath.Join(dir, "SHA256SUMS")
	config := filepath.Join(dir, "gateway.yaml")
	pkg := archiveFixture(t, false, next, "streambridge-linux-amd64/", "streambridge-linux-amd64/streambridge")
	manifest := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(pkg)), name)
	for path, contents := range map[string]string{exe: old, exe + ".previous": prior, archive: pkg, sums: manifest, config: "profile"} {
		if err := os.WriteFile(path, []byte(contents), 0700); err != nil {
			t.Fatal(err)
		}
	}
	service := &fixtureService{exe: exe, path: filepath.Join(dir, "health.json")}
	if err := service.writeHealth(); err != nil {
		t.Fatal(err)
	}
	opts := Options{Package: archive, DryRun: true, Service: &ServiceCheck{service: service, DiagnosticsFile: service.path, Window: 5 * time.Second}}
	version, err := installRelease(t.Context(), exe, nil, "v1.2.3", name, config, opts)
	if err != nil || version != "v1.2.3" || service.starts != 0 || service.stops != 0 || !service.controllerClosed {
		t.Fatalf("version=%q starts=%d stops=%d closed=%v err=%v", version, service.starts, service.stops, service.controllerClosed, err)
	}
	assertFile(t, exe, old)
	assertFile(t, exe+".previous", prior)
	opts.Service = nil
	if _, err := installRelease(t.Context(), exe, nil, "latest", name, config+".missing", opts); err == nil || !strings.Contains(err.Error(), "rejected configuration") {
		t.Fatalf("wrong configuration was accepted: %v", err)
	}
	if _, err := installRelease(t.Context(), exe, nil, "v1.2.4", name, config, opts); err == nil || !strings.Contains(err.Error(), "unexpected executable version") {
		t.Fatalf("wrong version was accepted: %v", err)
	}
	assertFile(t, exe, old)
	assertFile(t, exe+".previous", prior)
	opts.DryRun = false
	opts.Checksums = sums
	version, err = installRelease(t.Context(), exe, nil, "latest", name, config, opts)
	if err != nil || version != "v1.2.3" {
		t.Fatalf("version=%q err=%v", version, err)
	}
	assertFile(t, exe, next)
	assertFile(t, exe+".previous", old)
	assertFile(t, archive, pkg)
	assertFile(t, sums, manifest)
	if _, err := os.Stat(exe + ".update"); !os.IsNotExist(err) {
		t.Fatalf("update workspace was retained: %v", err)
	}
}

func TestStageLocalPackageRejectsCorruptOrWrongInputs(t *testing.T) {
	const name = "streambridge-windows-amd64.zip"
	dir := t.TempDir()
	archive := filepath.Join(dir, name)
	sums := filepath.Join(dir, "manifest")
	pkg := archiveFixture(t, true, "binary", "streambridge-windows-amd64/", "streambridge-windows-amd64/streambridge.exe")
	good := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(pkg)), name)
	for _, tc := range []struct {
		manifest string
		input    string
		cancel   bool
		want     string
	}{
		{good, archive, false, ""},
		{good, archive + ".wrong", false, "platform and edition"},
		{good, archive, true, "canceled"},
		{good + good, archive, false, "invalid SHA256SUMS"},
		{fmt.Sprintf("%064d  %s\n", 0, name), archive, false, "SHA-256 mismatch"},
	} {
		if err := os.WriteFile(archive, []byte(pkg), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sums, []byte(tc.manifest), 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		if tc.cancel {
			cancel()
		}
		var dst bytes.Buffer
		err := stagePackage(ctx, Options{Package: tc.input, Checksums: sums}, name, &dst)
		cancel()
		if tc.want == "" {
			if err != nil || dst.String() != pkg {
				t.Fatalf("valid archive changed during staging: %v", err)
			}
		} else if err == nil || !strings.Contains(err.Error(), tc.want) || tc.cancel && !errors.Is(err, context.Canceled) {
			t.Fatalf("expected %q, got %v", tc.want, err)
		}
	}
}
