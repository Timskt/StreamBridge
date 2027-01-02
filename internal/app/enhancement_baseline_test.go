//go:build !lite && !liteweb

package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/enhance"
)

func newBaselineDirectory(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func waitBaselineJobs(t *testing.T, s *enhancementBaselineStore) {
	t.Helper()
	s.mu.Lock()
	done := s.done
	s.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("baseline queue did not drain")
		}
	}
}

func TestEnhancementBaselineRestartAndIsolation(t *testing.T) {
	dir := newBaselineDirectory(t)
	t.Setenv("STREAMBRIDGE_ASSETS", t.TempDir())
	t.Setenv("STREAMBRIDGE_ENHANCEMENT_STATE", dir)
	first := &enhancementBaselineStore{}
	first.init()
	settings := &config.Enhancement{Mode: "analyze", Baseline: true, PersistBaseline: true}
	const identity = "camera1\x00office"
	now := time.Now()
	var sample [enhance.Pixels]byte
	for i := range sample {
		sample[i] = 120
	}
	memory := *settings
	memory.PersistBaseline = false
	for _, c := range []*enhance.Controller{enhance.New(settings), enhance.NewWithStorage(&memory, first, identity)} {
		c.Sample(&sample, now)
		c.Checkpoint()
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal("draft or memory-only baseline accessed disk")
	}
	c := enhance.NewWithStorage(settings, first, identity)
	for range 8 {
		c.Sample(&sample, now)
	}
	c.Checkpoint()
	waitBaselineJobs(t, first)
	if state := c.Snapshot().BaselineStorage; state != "saved" {
		t.Fatalf("storage state = %q", state)
	}
	if lease := openBaselineDisk(dir); lease != nil {
		lease.close()
		t.Fatal("a second gateway acquired a live directory")
	}
	first.close()
	first.close()
	if first.submit(func(*baselineDisk) {}) {
		t.Fatal("closed store accepted a job")
	}
	name := filepath.Join(dir, baselineName)
	data, err := os.ReadFile(name)
	if err != nil || len(data) > baselineLimit || bytes.Contains(data, []byte("camera1")) || bytes.Contains(data, []byte("office")) {
		t.Fatal("unexpected or identifying baseline contents")
	}
	if info, err := os.Stat(name); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("baseline file must be private")
	}
	second := &enhancementBaselineStore{dir: dir}
	defer second.close()
	selective, color := *settings, *settings
	selective.Regions = []config.MeteringRegion{{Width: 50, Height: 100}}
	color.AutoColor = true
	for _, tc := range []struct {
		id   string
		e    *config.Enhancement
		want uint32
	}{
		{identity, settings, 8}, {"camera2\x00office", settings, 0}, {"camera1\x00hall", settings, 0},
		{identity, &selective, 0}, {identity, &color, 0},
	} {
		c := enhance.NewWithStorage(tc.e, second, tc.id)
		waitBaselineJobs(t, second)
		c.Sample(&sample, now)
		s := c.Snapshot()
		if s.Baseline.Samples != tc.want || (s.BaselineStorage == "restored") != (tc.want > 0) {
			t.Fatalf("storage %s, samples %d, want %d", s.BaselineStorage, s.Baseline.Samples, tc.want)
		}
	}
}

func TestEnhancementBaselineDelayedDiskAndBackpressure(t *testing.T) {
	t.Setenv("STREAMBRIDGE_ASSETS", "")
	dir := newBaselineDirectory(t)
	s := &enhancementBaselineStore{dir: dir}
	cfg := &config.Enhancement{Mode: "auto", Baseline: true, PersistBaseline: true}
	now := time.Now()
	var sample [enhance.Pixels]byte
	c := enhance.NewWithStorage(cfg, s, "test")
	c.Sample(&sample, now)
	c.Checkpoint()
	waitBaselineJobs(t, s)
	blocked := make(chan struct{})
	started := make(chan struct{})
	if !s.submit(func(*baselineDisk) { close(started); <-blocked }) {
		t.Fatal("unable to delay loading")
	}
	<-started
	defer s.close()
	defer close(blocked)
	c = enhance.NewWithStorage(cfg, s, "test")
	sample[0] = 64
	c.Sample(&sample, now)
	c.Checkpoint()
	if c.Snapshot().BaselineStorage != "loading" {
		t.Fatal("sample should not block on a slow read")
	}
	for range baselineJobs - 2 {
		if !s.submit(func(*baselineDisk) {}) {
			t.Fatal("job capacity below declared bound")
		}
	}
	if s.submit(func(*baselineDisk) {}) {
		t.Fatal("overflowing queue accepted a job")
	}
	other := &enhancementBaselineStore{dir: newBaselineDirectory(t)}
	otherController := enhance.NewWithStorage(cfg, other, "other")
	otherController.Sample(&sample, now)
	otherController.Checkpoint()
	other.close()
	if otherController.Snapshot().BaselineStorage != "saved" {
		t.Fatal("another instance depended on the blocked owner")
	}
	t.Cleanup(func() {
		restart := &enhancementBaselineStore{dir: dir}
		defer restart.close()
		c := enhance.NewWithStorage(cfg, restart, "test")
		waitBaselineJobs(t, restart)
		c.Sample(&sample, now)
		if samples := c.Snapshot().Baseline.Samples; samples != 2 {
			t.Fatalf("slow load lost a sample, got %d", samples)
		}
	})
}

func TestEnhancementBaselineLimitsAndInvalidState(t *testing.T) {
	t.Setenv("STREAMBRIDGE_ASSETS", "")
	key := strings.Repeat("a", 64)
	for _, raw := range []string{"{", `{"version":2,"entries":{}}`, `{"version":1,"entries":{"` + key + `":[]}}`, strings.Repeat("x", baselineLimit+1)} {
		dir := newBaselineDirectory(t)
		if err := os.WriteFile(filepath.Join(dir, baselineName), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if d := openBaselineDisk(dir); d != nil {
			d.close()
			t.Fatal("accepted a broken snapshot")
		}
	}
	if runtime.GOOS != "windows" {
		for _, name := range []string{baselineName, baselineName + ".lock", baselineName + ".tmp"} {
			path := newBaselineDirectory(t)
			if err := os.Symlink(filepath.Join(t.TempDir(), "other"), filepath.Join(path, name)); err != nil {
				t.Fatal(err)
			}
			if d := openBaselineDisk(path); d != nil {
				d.close()
				t.Fatal("accepted linked baseline state")
			}
		}
	}
	dir := newBaselineDirectory(t)
	t.Setenv("STREAMBRIDGE_ASSETS", filepath.Dir(dir))
	if d := openBaselineDisk(dir); d != nil {
		d.close()
		t.Fatal("asset catalog allowed for private baseline storage")
	}
	t.Setenv("STREAMBRIDGE_ASSETS", "")
	now := time.Now()
	makeHistory := func(at time.Time) enhance.Baseline {
		var history enhance.Baseline
		history[at.Hour()] = enhance.Bucket{Mean: 130, Sharpness: 50, Samples: 1, Last: at.Unix()}
		return history
	}
	stale := baselineFile{Version: 1, Entries: map[string]enhance.Baseline{key: makeHistory(now.Add(-enhance.BaselineTTL - time.Minute)), strings.Repeat("b", 64): makeHistory(now.Add(time.Hour))}}
	raw, err := json.Marshal(stale)
	if err != nil || os.WriteFile(filepath.Join(dir, baselineName), raw, 0600) != nil {
		t.Fatal("unable to seed snapshot")
	}
	d := openBaselineDisk(dir)
	if d == nil {
		t.Fatal("could not read structurally valid state")
	}
	defer d.close()
	for _, history := range d.data.Entries {
		if history != (enhance.Baseline{}) {
			t.Fatal("future or expired baseline retained")
		}
	}
	for i := range baselineMaxKeys {
		d.data.Entries[fmt.Sprintf("%064x", i)] = makeHistory(now.Add(time.Duration(-i) * time.Second))
	}
	if !d.save(key, makeHistory(now)) || len(d.data.Entries) != baselineMaxKeys {
		t.Fatal("bounded save failed")
	}
	if _, ok := d.data.Entries[fmt.Sprintf("%064x", baselineMaxKeys-1)]; ok {
		t.Fatal("oldest record survived capacity eviction")
	}
}
