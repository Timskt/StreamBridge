//go:build !lite || liteweb

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"streambridge/internal/editor"
)

func TestWebDoesNotAnnounceOnRTSPBindFailure(t *testing.T) {
	const childConfig = "STREAMBRIDGE_TEST_WEB_BIND_CONFIG"
	if path := os.Getenv(childConfig); path != "" {
		err := run([]string{"run", "--web", "--web-port", "0", "--web-code-file", path + ".code", "--config", path})
		var op *net.OpError
		if !errors.As(err, &op) || op.Op != "listen" {
			t.Fatal("expected the occupied RTSP listener to prevent startup")
		}
		return
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	cfg := `schema_version: 1
rtsp_listen: ` + listener.Addr().String() + `
sources:
  - id: test
    url: rtsp://127.0.0.1:1/test
    on_demand: true
    rtsp_outputs:
      - path: /live
        username: reader
        password: ` + rand.Text() + "\n"
	if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWebDoesNotAnnounceOnRTSPBindFailure$")
	cmd.Env = append(os.Environ(), childConfig+"="+path)
	output, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(output, []byte("配置与状态页面")) || bytes.Contains(output, []byte("http://")) {
		t.Fatal("announced a Web address before the RTSP listener was ready")
	}
	if _, err := os.Stat(path + ".code"); !os.IsNotExist(err) {
		t.Fatal("temporary code left behind after startup failed")
	}
}

func TestPrivateWebLoginAcrossRestarts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fixed.web-code")
	config := filepath.Join(dir, "gateway.yaml")
	code := rand.Text()[:8]
	raw := []byte(code + "\r\n")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		value, err := readWebLogin(path, config, "")
		if err != nil {
			t.Fatal(err)
		}
		server, err := editor.ListenWithCode(config, 0, value)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []int{http.StatusOK, http.StatusUnauthorized} {
			req := httptest.NewRequest(http.MethodGet, server.Address()+"/api/status", nil)
			if want == http.StatusOK {
				req.Header.Set("Authorization", "Bearer "+code)
			}
			w := httptest.NewRecorder()
			server.ServeHTTP(w, req)
			if w.Code != want || bytes.Contains(w.Body.Bytes(), []byte(code)) {
				t.Fatal("unexpected login response", w.Code)
			}
		}
		if err := server.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, got) {
		t.Fatal("persistent login was not preserved")
	}
	for _, args := range [][]string{
		{"edit", "--web-login-file", path, "--web-code-file", path},
		{"run", "--web-login-file", path},
		{"edit", "--web-login-file", path, "--config", path},
		{"edit", "--web-login-file", filepath.Join(dir, "missing")},
	} {
		if err := run(args); err == nil || strings.Contains(err.Error(), code) {
			t.Fatal("invalid login options")
		}
	}
	if _, err := readWebLogin(path, config, path); err == nil {
		t.Fatal("accepted diagnostics as login file")
	}
	if got, err := readWebReadOnlyCode(path, config, ""); err != nil || got != code {
		t.Fatal("could not read the independent read-only login file")
	}
	for _, args := range [][]string{
		{"run", "--web-readonly-login-file", path},
		{"edit", "--web-readonly-login-file", path, "--web-code-file", path},
	} {
		if err := run(args); err == nil || strings.Contains(err.Error(), code) {
			t.Fatal("invalid read-only login options")
		}
	}
	if !sameWebCodePath(path, filepath.Join(dir, ".", "fixed.web-code")) {
		t.Fatal("equivalent read-only and editor paths were not rejected")
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := readWebLogin(path, config, ""); err == nil {
			t.Fatal("accepted a shared login file")
		}
	}
	for _, bad := range []string{"", code[:7], code + " ", code + "\n\r\n", strings.Repeat(code, 17)} {
		if s, err := editor.ListenWithCode(config, 0, bad); err == nil {
			s.Close()
			t.Fatal("invalid login accepted")
		}
	}
}

func TestWebCodeFileOwnership(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.web-code")
	config := filepath.Join(dir, "settings.yaml")
	code := "sbw-" + rand.Text()
	if _, err := writeWebCode(config, config, "", code); err == nil {
		t.Fatal("created code at absent configuration path")
	}
	check := func(want string) {
		t.Helper()
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatal("unexpected code file contents", err)
		}
	}
	for _, original := range []string{"", "unrelated\n", rand.Text() + "\n"} {
		if err := os.WriteFile(path, []byte(original), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := writeWebCode(path, config, "", code); err == nil {
			t.Fatal("replaced unrelated file")
		}
		check(original)
	}
	if err := os.WriteFile(path, []byte("sbw-"+rand.Text()+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cleanup, err := writeWebCode(path, config, "", code)
	if err != nil {
		t.Fatal(err)
	}
	check(code + "\n")
	// Buffered readers can request substantially more than the code length
	// and issue another read at EOF. Neither may hit a Windows range lock.
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 65536)
	n, readErr := io.ReadFull(reader, buf)
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if readErr != io.ErrUnexpectedEOF || string(buf[:n]) != code+"\n" {
		t.Fatal("buffered code read failed", readErr)
	}
	if _, err := writeWebCode(path, config, "", "sbw-"+rand.Text()); err == nil {
		t.Fatal("replaced active code")
	}
	check(code + "\n")
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("owned code survived shutdown")
	}
	if err := os.Symlink(config, path); err == nil {
		if _, err := writeWebCode(path, config, "", code); err == nil {
			t.Fatal("followed a symlink")
		}
	}
}

func TestPrivateWebAccounts(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "gateway.yaml")
	file := filepath.Join(dir, "accounts.json")
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	if err := os.WriteFile(file, []byte(rand.Text()), 0600); err != nil {
		t.Fatal(err)
	}
	if editor.CheckOutsideAssets(filepath.Join(dir, "new-code.txt")) == nil {
		t.Fatal("accepted temporary login file in assets")
	}
	if editor.CheckAccountPath(file, cfg) == nil {
		t.Fatal("accepted asset path")
	}
	t.Setenv("STREAMBRIDGE_ASSETS", "")
	if err := editor.CheckAccountPath(file, cfg); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".streambridge-variables.json", ".streambridge-workflows.json", ".streambridge-history.enc", ".streambridge-history.key"} {
		if err := os.WriteFile(cfg+suffix, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if editor.CheckAccountPath(cfg+suffix, cfg) == nil {
			t.Fatal("accepted reserved file")
		}
	}
	for _, args := range [][]string{{"run", "--web-accounts-file", file}, {"edit", "--web-accounts-file", file, "--config", file}, {"edit", "--web-accounts-file", file, "--web-code-file", file}, {"edit", "--web-accounts-file", file, "--config", cfg}} {
		if run(args) == nil {
			t.Fatal("accepted invalid account setup")
		}
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(file, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := readPrivateWebFile(file, cfg, "", 65536, os.ErrPermission); err != os.ErrPermission {
			t.Fatal("public file accepted")
		}
	}
}

func TestDefaultAssetDirectory(t *testing.T) {
	t.Setenv("STREAMBRIDGE_ASSETS", "")
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := configureAssets(path, false); err != nil || os.Getenv("STREAMBRIDGE_ASSETS") != "" {
		t.Fatal("validation created storage", err)
	}
	if err := configureAssets(path, true); err != nil || os.Getenv("STREAMBRIDGE_ASSETS") != path+".assets" {
		t.Fatal("editor did not select its private asset directory", err)
	}
	t.Setenv("STREAMBRIDGE_ASSETS", "")
	if err := configureAssets(path, false); err != nil || os.Getenv("STREAMBRIDGE_ASSETS") != path+".assets" {
		t.Fatal("console did not reuse the editor's asset directory", err)
	}
	other := filepath.Join(t.TempDir(), "custom")
	t.Setenv("STREAMBRIDGE_ASSETS", other)
	if err := configureAssets(path, true); err != nil || os.Getenv("STREAMBRIDGE_ASSETS") != other {
		t.Fatal("explicit root was overridden", err)
	}
	t.Setenv("STREAMBRIDGE_ASSETS", "")
	if err := os.Symlink(t.TempDir(), other+".assets"); err == nil && configureAssets(other, true) == nil {
		t.Fatal("accepted a symlink as the automatic root")
	}
}
