//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/status"
	"streambridge/internal/virtualsource"
)

func TestVirtualSourceProgramLeaseHTTP(t *testing.T) {
	web := testEditor(t)
	directory := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", directory)
	writeAssetTestImage(t, filepath.Join(directory, "main.png"))
	standby := filepath.Join(directory, "backup.png")
	writeAssetTestImage(t, standby)
	local := config.Config{LogLevel: "error", Sources: []config.Source{{
		ID: "program", IdleTimeoutSecs: 1,
		VirtualSource: &config.VirtualSource{File: "main.png", BackupFile: "backup.png", Width: 80, Height: 48, FPS: 10},
		RTSPOutputs:   []config.RTSPOutput{{Path: "program", Username: "reader", Password: rand.Text()}},
	}}}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	gateway, done := startAssetBrowserGateway(t, ctx, web, local)
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("stop local gateway: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("gateway retained a program worker")
		}
	}()
	_, revision, err := web.read()
	if err != nil {
		t.Fatal(err)
	}
	const endpoint = "/api/virtual-program"
	const readState = endpoint + "/status?source=program"
	var issued []string
	call := func(t *testing.T, path string, command virtualsource.ProgramCommand, version string, want int, conflict string, tokens ...string) virtualsource.ProgramResult {
		t.Helper()
		method := http.MethodGet
		var body []byte
		var err error
		if path == endpoint {
			method = http.MethodPost
			body, err = json.Marshal(struct {
				Source string `json:"source"`
				virtualsource.ProgramCommand
			}{"program", command})
			if err != nil {
				t.Fatal(err)
			}
		}
		req := assetRequest(web, path, method, body)
		req.RequestURI = ""
		req.Header.Set("X-Config-Revision", version)
		for _, token := range tokens {
			req.Header.Add("X-Program-Lease", token)
		}
		reply, err := http.DefaultClient.Do(req.WithContext(ctx))
		if err != nil {
			t.Fatal(err)
		}
		defer reply.Body.Close()
		data, err := io.ReadAll(reply.Body)
		if err != nil || reply.StatusCode != want || reply.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s got HTTP %d, want %d, read error %v", path, command.Action, reply.StatusCode, want, err)
		}
		if want == http.StatusTooManyRequests && reply.Header.Get("Retry-After") != "1" {
			t.Fatal("preflight overload missing retry interval")
		}
		for _, secret := range issued {
			if bytes.Contains(data, []byte(secret)) {
				t.Fatal("previously issued lease material appeared in a response")
			}
		}
		var value struct {
			virtualsource.ProgramResult
			Program *status.VirtualProgram `json:"virtual_program"`
			Code    string                 `json:"code"`
		}
		if err := json.Unmarshal(data, &value); err != nil || value.Code != conflict {
			t.Fatalf("unexpected conflict for %s, expected %q", command.Action, conflict)
		}
		grant := want == http.StatusOK && (command.Action == "lock" || command.Action == "takeover" || command.Takeover)
		if (value.LeaseToken != "") != grant || !grant && bytes.Contains(data, []byte(`"lease_token"`)) {
			t.Fatal("unexpected lease material in response")
		}
		if grant {
			issued = append(issued, value.LeaseToken)
		}
		if path == readState && want == http.StatusOK {
			if value.Program == nil {
				t.Fatal("missing control status")
			}
			return virtualsource.ProgramResult{VirtualProgram: *value.Program}
		}
		return value.ProgramResult
	}
	state := func(t *testing.T, tokens ...string) virtualsource.ProgramResult {
		t.Helper()
		return call(t, readState, virtualsource.ProgramCommand{}, revision, http.StatusOK, "", tokens...)
	}
	initial := state(t)
	if initial.ControlRevision == "" || initial.ControlLock != nil || initial.EncoderStarts != 0 {
		t.Fatal("invalid initial program")
	}
	lock := virtualsource.ProgramCommand{Action: "lock", ControlRevision: initial.ControlRevision}
	for _, headers := range [][]string{{""}, {rand.Text(), rand.Text()}, {strings.Repeat("a", 129)}} {
		call(t, readState, virtualsource.ProgramCommand{}, revision, http.StatusBadRequest, "", headers...)
		call(t, endpoint, lock, revision, http.StatusBadRequest, "", headers...)
	}
	owner := call(t, endpoint, lock, revision, http.StatusOK, "")
	self, other := state(t, owner.LeaseToken), state(t)
	if self.ControlLock == nil || !self.ControlLock.Owned || self.ControlLock.RemainingMS > 120000 || self.ControlLock.RemainingMS < 110000 ||
		other.ControlLock == nil || other.ControlLock.Owned || self.ControlLock.ExpiresAt != other.ControlLock.ExpiresAt || other.EncoderStarts != 0 {
		t.Fatal("two sessions using the same login were not isolated or locking started the encoder")
	}
	call(t, "/api/status", virtualsource.ProgramCommand{}, revision, http.StatusOK, "", owner.LeaseToken)
	call(t, endpoint, lock, revision, http.StatusConflict, "program_locked")
	renew := virtualsource.ProgramCommand{Action: "renew_lock", ControlRevision: owner.ControlRevision}
	call(t, endpoint, renew, revision, http.StatusConflict, "program_lease_lost")
	if call(t, endpoint, renew, revision, http.StatusOK, "", owner.LeaseToken).ControlRevision != owner.ControlRevision {
		t.Fatal("renewal unexpectedly invalidated the media revision")
	}
	call(t, endpoint, virtualsource.ProgramCommand{Action: "takeover", ControlRevision: initial.ControlRevision}, revision, http.StatusConflict, "program_control_conflict")
	emergency := virtualsource.ProgramCommand{Action: "backup", ControlRevision: owner.ControlRevision, Takeover: true}
	bad := emergency
	bad.BackupFile = "unreferenced.png"
	writeAssetTestImage(t, filepath.Join(directory, bad.BackupFile))
	call(t, endpoint, bad, revision, http.StatusUnprocessableEntity, "")
	call(t, endpoint, emergency, revision, http.StatusConflict, "") // No active output.
	func() {
		emergencyImageDecode <- struct{}{}
		defer func() { <-emergencyImageDecode }()
		call(t, endpoint, emergency, revision, http.StatusTooManyRequests, "")
	}()
	if err := os.Remove(standby); err != nil {
		t.Fatal(err)
	}
	call(t, endpoint, emergency, "stale", http.StatusConflict, "program_config_conflict")
	call(t, endpoint, emergency, revision, http.StatusUnprocessableEntity, "")
	if current := state(t, owner.LeaseToken); current.ControlLock == nil || !current.ControlLock.Owned || current.ControlRevision != owner.ControlRevision || current.EncoderStarts != 0 {
		t.Fatal("failed preflight changed the control owner, revision or media demand")
	}
	t.Run("active", func(t *testing.T) {
		if _, err := ffmpeginfo.Executable(); err != nil {
			t.Skip(err)
		}
		sub, ok := gateway.Units("program")
		if !ok {
			t.Fatal("subscribe to live program")
		}
		defer sub.Stop()
		waitAssetLive(t, "shared source failed to start", 4*time.Second, func() bool {
			phase, current := gateway.ProgramStatus("program")
			return phase == "streaming" && current != nil && current.EncoderStarts == 1
		})
		writeAssetTestImage(t, standby)
		image, err := os.ReadFile(standby)
		if err != nil {
			t.Fatal(err)
		}
		// Keep the complete PNG header but remove the final IEND chunk.
		broken := image[:len(image)-12]
		if _, err := png.DecodeConfig(bytes.NewReader(broken)); err != nil {
			t.Fatal("truncated fixture is missing its PNG header")
		}
		if err := os.WriteFile(standby, broken, 0600); err != nil {
			t.Fatal(err)
		}
		call(t, endpoint, emergency, revision, http.StatusUnprocessableEntity, "")
		if now := state(t, owner.LeaseToken); now.ControlLock == nil || !now.ControlLock.Owned || now.Backup || now.ControlRevision != owner.ControlRevision || now.EncoderStarts != 1 {
			t.Fatal("corrupt standby interrupted the active program")
		}
		writeAssetTestImage(t, standby)
		replacement := call(t, endpoint, emergency, revision, http.StatusOK, "")
		if !replacement.Backup || !replacement.Pending || replacement.ControlLock == nil || !replacement.ControlLock.Owned {
			t.Fatal("takeover and standby were not accepted together")
		}
		waitAssetLive(t, "standby did not become active", 4*time.Second, func() bool {
			_, current := gateway.ProgramStatus("program")
			return current != nil && current.Backup && !current.Pending && current.EncoderStarts == 2
		})
		unlock := virtualsource.ProgramCommand{Action: "unlock", ControlRevision: replacement.ControlRevision}
		call(t, endpoint, unlock, revision, http.StatusConflict, "program_lease_lost", owner.LeaseToken)
		released := call(t, endpoint, unlock, revision, http.StatusOK, "", replacement.LeaseToken)
		if released.ControlLock != nil || !released.Backup {
			t.Fatal("unlock stopped the active standby")
		}
		call(t, endpoint, virtualsource.ProgramCommand{Action: "restore"}, revision, http.StatusConflict, "program_lease_lost", replacement.LeaseToken)
		call(t, endpoint, virtualsource.ProgramCommand{Action: "restore"}, revision, http.StatusOK, "")
		waitAssetLive(t, "legacy restore did not restart the original picture", 4*time.Second, func() bool {
			_, current := gateway.ProgramStatus("program")
			return current != nil && !current.Backup && !current.Pending && current.EncoderStarts == 3
		})
	})
}
