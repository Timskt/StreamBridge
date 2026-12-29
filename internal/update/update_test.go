package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type mockAPI map[string]string

func (api mockAPI) RoundTrip(req *http.Request) (*http.Response, error) {
	body, ok := api[strings.TrimPrefix(req.URL.String(), releasesAPI)]
	if !ok || !strings.HasPrefix(req.URL.String(), releasesAPI) {
		return nil, fmt.Errorf("unexpected request %s", req.URL)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func archiveFixture(t *testing.T, windows bool, binary string, paths ...string) string {
	t.Helper()
	var buf bytes.Buffer
	if windows {
		zw := zip.NewWriter(&buf)
		for _, path := range paths {
			f, err := zw.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasSuffix(path, "/") {
				continue
			}
			if _, err = f.Write([]byte(binary)); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for _, path := range paths {
			h := &tar.Header{Name: path, Mode: 0755, Size: int64(len(binary))}
			if strings.HasSuffix(path, "/") {
				h.Typeflag = tar.TypeDir
				h.Size = 0
			}
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			if h.Typeflag != tar.TypeDir {
				if _, err := tw.Write([]byte(binary)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return buf.String()
}

func TestInstallAndRollback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a local shell script as the release executable")
	}
	const old = "#!/bin/sh\n[ \"$1\" = version ] && echo 0.1.0-dev\n"
	const next = "#!/bin/sh\n[ \"$1\" = version ] && echo v1.0.0\n"
	const name = "streambridge-linux-armv7-lite.tar.gz"
	if packageName("linux", "arm", true) != name {
		t.Fatal("wrong ARMv7 lite package")
	}
	exe := filepath.Join(t.TempDir(), "gateway")
	if err := os.WriteFile(exe, []byte(old), 0755); err != nil {
		t.Fatal(err)
	}
	pkg := archiveFixture(t, false, next, "streambridge-linux-armv7-lite/README.md", "streambridge-linux-armv7-lite/streambridge")
	metadata := `{"tag_name":"v1.0.0","assets":[{"id":1,"name":"SHA256SUMS"},{"id":2,"name":"` + name + `"}]}`
	api := mockAPI{"latest": metadata, "tags/v1.0.0": metadata, "assets/2": pkg}
	client := &http.Client{Transport: api}
	for _, tag := range []string{"v1.0.0/other", "v1.0.0", "latest"} {
		api["assets/1"] = fmt.Sprintf("%064x  %s\n", 0, name)
		if _, err := install(t.Context(), exe, client, tag, name); err == nil {
			t.Fatal("accepted invalid input", tag)
		}
	}
	api["assets/1"] = fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(pkg)), name)
	api["latest"] = strings.Replace(metadata, "v1.0.0", "v1.0.1", 1)
	if _, err := install(t.Context(), exe, client, "", name); err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatal("wrong version was not rejected", err)
	}
	if files, err := os.ReadDir(filepath.Dir(exe)); err != nil || len(files) != 1 {
		t.Fatal("left update files after failure", files, err)
	}
	api["latest"] = metadata
	if v, err := install(t.Context(), exe, client, "v1.0.0", name); err != nil || v != "v1.0.0" {
		t.Fatal(v, err)
	}
	assertFile(t, exe, next)
	assertFile(t, exe+".previous", old)
	if v, err := install(t.Context(), exe, client, "latest", name); err != nil || v != "v1.0.0" {
		t.Fatal(v, err)
	}
	assertFile(t, exe+".previous", old)
	if v, err := install(t.Context(), exe, nil, "", ""); err != nil || v != "0.1.0-dev" {
		t.Fatal(v, err)
	}
	assertFile(t, exe, old)
	if v, err := install(t.Context(), exe, nil, "", ""); err != nil || v != "v1.0.0" {
		t.Fatal(v, err)
	}
	assertFile(t, exe, next)
	assertFile(t, exe+".previous", old)
}

func TestInstallValidatesConfigBeforeReplacingExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a local shell script as executable")
	}
	const old = "#!/bin/sh\n[ \"$1\" = version ] && echo 0.1.0-dev\n"
	const next = "#!/bin/sh\n[ \"$1\" = version ] && echo v1.0.0\n[ \"$1\" = validate ] && exit 3\n"
	const name = "streambridge-linux-amd64.tar.gz"
	exe := filepath.Join(t.TempDir(), "gateway")
	if err := os.WriteFile(exe, []byte(old), 0755); err != nil {
		t.Fatal(err)
	}
	pkg := archiveFixture(t, false, next, "streambridge-linux-amd64/streambridge")
	meta := fmt.Sprintf("{\"tag_name\":\"v1.0.0\",\"assets\":[{\"id\":1,\"name\":\"SHA256SUMS\"},{\"id\":2,\"name\":\"%s\"}]}", name)
	api := mockAPI{"latest": meta, "assets/2": pkg}
	api["assets/1"] = fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(pkg)), name)
	client := &http.Client{Transport: api}
	configPath := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(configPath, []byte("local test config"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := installWithConfig(t.Context(), exe, client, "", name, configPath); err == nil {
		t.Fatal("candidate that rejects config was installed")
	}
	assertFile(t, exe, old)
	if _, err := os.Stat(exe + ".previous"); !os.IsNotExist(err) {
		t.Fatal("failed validation created a rollback image")
	}
}

func TestInstallAcceptsCandidateAfterConfigValidation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a local shell script as executable")
	}
	const old = "#!/bin/sh\n[ \"$1\" = version ] && echo 0.1.0-dev\n"
	const next = "#!/bin/sh\ncase \"$1\" in version) echo v1.0.0; exit 0;; validate) exit 0;; esac\n"
	const name = "streambridge-linux-amd64.tar.gz"
	exe := filepath.Join(t.TempDir(), "gateway")
	if err := os.WriteFile(exe, []byte(old), 0755); err != nil {
		t.Fatal(err)
	}
	pkg := archiveFixture(t, false, next, "streambridge-linux-amd64/streambridge")
	meta := fmt.Sprintf("{\"tag_name\":\"v1.0.0\",\"assets\":[{\"id\":1,\"name\":\"SHA256SUMS\"},{\"id\":2,\"name\":\"%s\"}]}", name)
	api := mockAPI{"latest": meta, "assets/2": pkg}
	api["assets/1"] = fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(pkg)), name)
	configPath := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(configPath, []byte("local test config"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := installWithConfig(t.Context(), exe, &http.Client{Transport: api}, "", name, configPath); err != nil {
		t.Fatal(err)
	}
	assertFile(t, exe+".previous", old)
	if got, err := os.ReadFile(exe); err != nil || !bytes.Equal(got, []byte(next)) {
		t.Fatal("validated candidate was not installed", err)
	}
}

func TestReplaceRunningCopy(t *testing.T) {
	// Run the Windows rename sequence from a disposable copy of this test
	// executable. This also exercises image locking when run on Windows.
	const child = "STREAMBRIDGE_TEST_UPDATE_COPY"
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if copyPath := os.Getenv(child); copyPath != "" {
		resolved, err := filepath.EvalSymlinks(copyPath)
		if err != nil || filepath.Base(self) != "gateway.exe" || (copyPath != self && resolved != self) {
			t.Fatal("expected a temporary copy of the test program")
		}
		assertFile(t, self+".previous", "saved")
		if err := replace(self, self+".previous", true); err != nil {
			t.Fatal(err)
		}
		return
	}
	exe := filepath.Join(t.TempDir(), "gateway.exe")
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, data, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(exe+".update", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe+".previous", []byte("saved"), 0755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestReplaceRunningCopy$")
	cmd.Env = append(os.Environ(), child+"="+exe)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	assertFile(t, exe, "saved")
	got, err := os.ReadFile(exe + ".previous")
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("running copy was not backed up", err)
	}
}

func assertFile(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Fatalf("%s: got %q, %v", path, got, err)
	}
}

func TestArchivePaths(t *testing.T) {
	for _, goos := range []string{"linux", "windows"} {
		name := packageName(goos, "amd64", false)
		root := "streambridge-" + goos + "-amd64/"
		path := root + "streambridge"
		if goos == "windows" {
			path += ".exe"
		}
		for _, paths := range [][]string{{path}, {root, root + "configs/", path}, {root, root, path}, {root + "config", path}, {root + "../escape", path}, {path, path}, {"/" + path}, {root + "alias"}} {
			data := archiveFixture(t, goos == "windows", "exe", paths...)
			f, err := os.CreateTemp(t.TempDir(), "archive")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.WriteString(data); err != nil {
				t.Fatal(err)
			}
			var dst bytes.Buffer
			err = unpack(f, name, &dst)
			f.Close()
			valid := paths[0] == root+"config" || len(paths) == 1 && paths[0] == path || len(paths) == 3 && paths[1] == root+"configs/"
			if (err == nil) != valid || valid && dst.String() != "exe" {
				t.Errorf("%v: got %q, %v", paths, dst.String(), err)
			}
		}
	}
}

func TestPackageNameEditions(t *testing.T) {
	if got := packageNameEdition("linux", "arm", "lite-web"); got != "streambridge-linux-armv7-lite-web.tar.gz" {
		t.Fatal(got)
	}
	if got := packageNameEdition("windows", "amd64", "lite-web"); got != "streambridge-windows-amd64-lite-web.zip" {
		t.Fatal(got)
	}
	if got := packageNameEdition("linux", "amd64", "unknown"); got != "" {
		t.Fatal("accepted unsupported edition", got)
	}
}

func TestReplaceRestoresRunningFile(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "gateway.exe")
	if err := os.WriteFile(exe, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(exe+".update", 0700); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(exe+".update", "new.exe")
	if err := replace(exe, candidate, true); err == nil {
		t.Fatal("accepted missing candidate")
	}
	assertFile(t, exe, "old")
	if err := os.WriteFile(candidate, []byte("new"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(exe+".previous", 0700); err != nil {
		t.Fatal(err)
	}
	if err := replace(exe, candidate, true); err == nil {
		t.Fatal("replaced backup directory")
	}
	assertFile(t, exe, "old")
	assertFile(t, candidate, "new")
	if err := os.Remove(exe + ".previous"); err != nil {
		t.Fatal(err)
	}
	if err := replace(exe, candidate, true); err != nil {
		t.Fatal(err)
	}
	assertFile(t, exe, "new")
	assertFile(t, exe+".previous", "old")
}

func TestReplaceOverExistingBackup(t *testing.T) {
	for _, windows := range []bool{false, true} {
		t.Run(fmt.Sprint("windows=", windows), func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), "gateway")
			if err := os.WriteFile(exe, []byte("current"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(exe+".previous", []byte("old-rollback"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(exe+".update", 0700); err != nil {
				t.Fatal(err)
			}
			candidate := filepath.Join(exe+".update", "new.exe")
			if err := os.WriteFile(candidate, []byte("new"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := replace(exe, candidate, windows); err != nil {
				t.Fatal(err)
			}
			assertFile(t, exe, "new")
			assertFile(t, exe+".previous", "current")
			if err := os.WriteFile(candidate, []byte("newer"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := replace(exe, candidate, windows); err != nil {
				t.Fatal(err)
			}
			assertFile(t, exe, "newer")
			assertFile(t, exe+".previous", "new")
		})
	}
}

func TestProvenanceBeforeCandidate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses shell fixtures")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	exe := filepath.Join(dir, "gateway")
	const old = "previous release"
	if err := os.WriteFile(exe, []byte(old), 0755); err != nil {
		t.Fatal(err)
	}
	const name = "streambridge-linux-amd64.tar.gz"
	pkg := archiveFixture(t, false, "#!/bin/sh\necho v1.0.0\n", "streambridge-linux-amd64/streambridge")
	api := mockAPI{
		"latest":   "{\"tag_name\":\"v1.0.0\",\"assets\":[{\"id\":1,\"name\":\"SHA256SUMS\"},{\"id\":2,\"name\":\"" + name + "\"}]}",
		"assets/1": fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(pkg)), name), "assets/2": pkg,
	}
	run := func() error {
		_, err := installRelease(t.Context(), exe, &http.Client{Transport: api}, "latest", name, "", Options{RequireProvenance: true})
		return err
	}
	for _, mode := range []string{"missing", "denied", "accepted"} {
		if mode != "missing" {
			script := "#!/bin/sh\nset -eu\n" +
				"test \"$1 $2\" = 'attestation verify'\n" +
				"test -s \"$3\"\ntest ! -e \"${3%/*}/new.exe\"\n" +
				"shift 3\ntest \"$*\" = '--repo Timskt/StreamBridge --signer-workflow Timskt/StreamBridge/.github/workflows/ci.yml --source-ref refs/tags/v1.0.0 --deny-self-hosted-runners'\n"
			if mode == "denied" {
				script += "echo private-diagnostic >&2\nexit 1\n"
			}
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0755); err != nil {
				t.Fatal(err)
			}
		}
		err := run()
		if mode == "accepted" {
			if err != nil {
				t.Fatal(err)
			}
			if saved, e := os.ReadFile(exe + ".previous"); e != nil || string(saved) != old {
				t.Fatal("rollback slot missing")
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "provenance") || strings.Contains(err.Error(), "private-diagnostic") {
			t.Fatal(mode, err)
		}
		if data, e := os.ReadFile(exe); e != nil || string(data) != old {
			t.Fatal("unverified replacement")
		}
		for _, suffix := range []string{".previous", ".update"} {
			if _, e := os.Stat(exe + suffix); !os.IsNotExist(e) {
				t.Fatal("left files", suffix)
			}
		}
	}
}
