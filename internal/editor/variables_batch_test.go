//go:build !lite && !liteweb

package editor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"streambridge/internal/automation"
	"streambridge/internal/config"
)

func waitForVariableWrites(t *testing.T, s *Server, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		q := s.variableWrites
		q.mu.Lock()
		count := 0
		if q.pending != nil {
			count = len(q.pending.entries)
		}
		q.mu.Unlock()
		if count == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pending writes: %d, want %d", count, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestVariableWriteBatchHTTPBoundedCancelAndRestart(t *testing.T) {
	s := testEditor(t)
	enabled := true
	stop := startVariableStore(t, s, config.Config{VariablePersistence: &enabled})
	if s.variableWrites == nil {
		t.Fatal("missing persistent write queue")
	}
	if err := s.variableStore.SetHistoryPersistence(variablePrincipal, "web", true); err != nil {
		t.Fatal(err)
	}
	initial, err := s.variableStore.ObserveHistory(variablePrincipal, "web", 0, "", false)
	if err != nil {
		t.Fatal(err)
	}
	watch := "/api/variables?view=changes&namespace=web&epoch=" + url.QueryEscape(initial.Epoch) + "&after=0"
	wait := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		s.ServeHTTP(response, variableRequest(s, http.MethodGet, watch+"&wait=1", "").WithContext(t.Context()))
		wait <- response
	}()
	deadline := time.Now().Add(time.Second)
	for len(variableObservationSlots) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(variableObservationSlots) == 0 {
		t.Fatal("web observation did not start")
	}
	checkFeed := func(w *httptest.ResponseRecorder, want int) {
		t.Helper()
		var feed struct {
			Epoch, Cursor string
			Gap, Reset    bool
			Changes       []variableChangeView
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &feed) != nil || feed.Epoch != initial.Epoch ||
			feed.Gap || feed.Reset || feed.Cursor != strconv.Itoa(want) || len(feed.Changes) != want {
			t.Fatal("Web observation diverged from committed snapshot", w.Code, feed.Cursor, len(feed.Changes))
		}
		for i, change := range feed.Changes {
			if change.Sequence != strconv.Itoa(i+1) || change.RevisionText != change.Sequence || change.Revision != uint64(i+1) {
				t.Fatal("unexpected cursor or revision after cancellation and failed snapshot", i, change.Sequence, change.RevisionText)
			}
		}
	}
	s.variableMutationMu.Lock()
	locked := true
	defer func() {
		if locked {
			s.variableMutationMu.Unlock()
		}
	}()
	submit := func(ctx context.Context, body string, account *monitorAccount, depth int) <-chan *httptest.ResponseRecorder {
		t.Helper()
		done := make(chan *httptest.ResponseRecorder, 1)
		request := variableRequest(s, http.MethodPost, "/api/variables", body).WithContext(ctx)
		go func() {
			w := httptest.NewRecorder()
			s.variableAPI(w, request, account)
			done <- w
		}()
		waitForVariableWrites(t, s, depth)
		return done
	}
	const increment = `{"operation":"increment","key":"count","delta":1,"ttl_seconds":3600}`
	const set = `{"operation":"set","key":"count","type":"number","value":9007199254740993,"ttl_seconds":3600}`
	const cas = `{"operation":"compare_and_swap","key":"count","expected_revision":1,"type":"number","value":10,"ttl_seconds":3600}`
	// A real pending-file collision must roll back both writes and leave the
	// waiting workbench on its original cursor, even after a peer cancels.
	pending := config.VariableSnapshotPaths(s.path)[2]
	if err := os.WriteFile(pending, nil, 0600); err != nil {
		t.Fatal(err)
	}
	failed := submit(t.Context(), increment, nil, 1)
	ctx, cancel := context.WithCancel(t.Context())
	cancelled := submit(ctx, increment, nil, 2)
	cancel()
	if w := <-cancelled; w.Body.Len() != 0 {
		t.Fatal("cancelled write returned data")
	}
	failedPeer := submit(t.Context(), increment, nil, 2)
	s.variableMutationMu.Unlock()
	locked = false
	for _, response := range []<-chan *httptest.ResponseRecorder{failed, failedPeer} {
		if w := <-response; w.Code != http.StatusServiceUnavailable {
			t.Fatal("failed snapshot was acknowledged", w.Code)
		}
	}
	checkFeed(variableResponse(t, s, http.MethodGet, watch, ""), 0)
	select {
	case <-wait:
		t.Fatal("Web observer woke before a successful commit")
	default:
	}
	if err := os.Remove(pending); err != nil {
		t.Fatal(err)
	}
	s.variableMutationMu.Lock()
	locked = true
	ctx, cancelLeader := context.WithCancel(t.Context())
	leader := submit(ctx, increment, nil, 1)
	cancelLeader()
	ctx, cancelPeer := context.WithCancel(t.Context())
	peer := submit(ctx, increment, nil, 2)
	cancelPeer()
	if w := <-peer; w.Body.Len() != 0 {
		t.Fatal("cancelled peer received data")
	}
	waitForVariableWrites(t, s, 1)
	writeOnly := &monitorAccount{Write: []string{"web:count"}}
	created := submit(t.Context(), set, writeOnly, 2)
	swapped := submit(t.Context(), cas, nil, 3)
	stale := submit(t.Context(), cas, nil, 4)
	var increments []<-chan *httptest.ResponseRecorder
	for i := 5; i <= maxPendingVariableWrites; i++ {
		increments = append(increments, submit(t.Context(), increment, nil, i))
	}
	if w := variableResponse(t, s, http.MethodPost, "/api/variables", increment); w.Code != http.StatusTooManyRequests {
		t.Fatal("queue limit not enforced", w.Code)
	}
	forbidden := httptest.NewRecorder()
	s.variableAPI(forbidden, variableRequest(s, http.MethodPost, "/api/variables", increment), writeOnly)
	if forbidden.Code != http.StatusForbidden {
		t.Fatal("authorization not enforced before queue admission")
	}
	s.variableMutationMu.Unlock()
	locked = false
	if w := <-leader; w.Body.Len() != 0 {
		t.Fatal("cancelled leader received data")
	}
	if w := <-created; w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"accepted":true}` {
		t.Fatal("write-only account received private data or wrong status", w.Code)
	}
	if w := <-swapped; w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"revision":2`) {
		t.Fatal("CAS did not use preceding committed revision", w.Code)
	}
	if w := <-stale; w.Code != http.StatusConflict || strings.TrimSpace(w.Body.String()) != `{"swapped":false}` {
		t.Fatal("stale CAS succeeded", w.Code)
	}
	for _, done := range increments {
		if w := <-done; w.Code != http.StatusOK {
			t.Fatal("queued increment failed", w.Code)
		}
	}
	waitForVariableWrites(t, s, 0)
	select {
	case w := <-wait:
		checkFeed(w, 14)
	case <-time.After(2 * time.Second):
		t.Fatal("successful batch did not wake the waiting Web observer")
	}
	stop()
	reopened := &Server{path: s.path}
	startVariableStore(t, reopened, config.Config{VariablePersistence: &enabled})
	history, err := reopened.variableStore.History(variablePrincipal, "web", 0)
	if err != nil || len(history) != 14 || string(history[0].Value.JSON) != "9007199254740993" || history[1].Operation != automation.VariableChangeCAS || string(history[13].Value.JSON) != "22" {
		t.Fatal("restart lost ordered writes or restored a rejected request", err)
	}
}

func TestVariableWriteBatchConsumersAfterCommit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the FFmpeg capability probe fixture requires a POSIX shell")
	}
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	probe := filepath.Join(dir, "probe")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\necho ' V..... libx264'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", probe)
	asset := filepath.Join(dir, "count.json")
	if err := os.WriteFile(asset, []byte(`{"value":777}`), 0600); err != nil {
		t.Fatal(err)
	}
	s := testEditor(t)
	cfg := historyLocalConfig(t)
	cfg.Filters = []config.Filter{{ID: "counter", Layers: []config.FilterLayer{
		{Type: "text", File: "count.json", Data: &config.OverlayData{Field: "value", Variable: "web:count"}},
	}}}
	stopHistoryGateway(t, s, historyYAML(t, cfg))
	store, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan uint64, 1)
	proceed := make(chan error)
	if err := store.EnablePersistence(variablePrincipal, automation.VariableSnapshot{}, func(snapshot automation.VariableSnapshot) error {
		started <- snapshot.Revision
		return <-proceed
	}); err != nil {
		t.Fatal(err)
	}
	s.variableWrites = new(variableWriteQueue)
	submit := func(ctx context.Context) <-chan variableWriteResult {
		done := make(chan variableWriteResult, 1)
		go func() {
			done <- s.writeVariable(ctx, store, automation.VariableMutation{Operation: automation.VariableChangeIncrement,
				Principal: variablePrincipal, Namespace: "web", Key: "count", Delta: 1, TTL: time.Hour})
		}()
		return done
	}
	check := func(content string) {
		t.Helper()
		if data, err := os.ReadFile(asset); err != nil || string(data) != content {
			t.Fatal("overlay visible out of order", string(data), content, err)
		}
	}
	first := submit(t.Context())
	if <-started != 1 {
		t.Fatal("first write waited for peers")
	}
	second := submit(t.Context())
	waitForVariableWrites(t, s, 1)
	third := submit(t.Context())
	waitForVariableWrites(t, s, 2)
	check(`{"value":777}`)
	proceed <- nil
	if !(<-first).Applied || <-started != 3 {
		t.Fatal("concurrent writes did not share a snapshot")
	}
	check(`{"value":1}`)
	retry := submit(t.Context())
	waitForVariableWrites(t, s, 1)
	ctx, cancel := context.WithCancel(t.Context())
	disconnected := submit(ctx)
	waitForVariableWrites(t, s, 2)
	proceed <- errVariablePersistence
	for _, done := range []<-chan variableWriteResult{second, third} {
		if result := <-done; result.Err != errVariablePersistence || result.overlay != nil || result.Applied {
			t.Fatal("failed commit acknowledged or updated overlay")
		}
	}
	if <-started != 3 {
		t.Fatal("failed commit changed the revision")
	}
	cancel()
	if result := <-disconnected; result.Err != context.Canceled {
		t.Fatal("cancelled peer did not detach")
	}
	check(`{"value":1}`)
	proceed <- nil
	if result := <-retry; !result.Applied || result.overlay["files_updated"] != 1 {
		t.Fatal("committed retry did not update overlay")
	}
	check(`{"value":3}`)
}

// Compare the real disk cost of eight independent writes and eight writes
// already waiting together. Both paths start with a full 128-entry ring.
func BenchmarkVariableSnapshotBurst(b *testing.B) {
	const burst = 8
	for _, mode := range []string{"serial", "batch"} {
		b.Run(mode, func(b *testing.B) {
			disk, err := openVariableDisk(config.VariableSnapshotPaths(filepath.Join(b.TempDir(), "test.yaml")))
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(disk.close)
			store, err := newVariables()
			if err != nil {
				b.Fatal(err)
			}
			warmup := true
			snapshot := automation.VariableSnapshot{HistoryNamespaces: []string{"business"}}
			if err := store.EnablePersistence(variablePrincipal, snapshot, func(snapshot automation.VariableSnapshot) error {
				if warmup {
					return nil
				}
				return disk.commit(snapshot)
			}); err != nil {
				b.Fatal(err)
			}
			command := automation.VariableMutation{Operation: automation.VariableChangeIncrement,
				Principal: variablePrincipal, Namespace: "business", Key: "count", Delta: 1, TTL: time.Hour}
			_, limits := store.Scopes(variablePrincipal)
			for range limits.HistoryEntries {
				if result := store.ApplyMutation(command); !result.Applied {
					b.Fatal(result.Err)
				}
			}
			commands := make([]automation.VariableMutation, burst)
			for i := range commands {
				commands[i] = command
			}
			warmup = false
			b.ReportAllocs()
			for b.Loop() {
				if mode == "serial" {
					for _, mutation := range commands {
						if result := store.ApplyMutation(mutation); !result.Applied {
							b.Fatal(result.Err)
						}
					}
					continue
				}
				for _, result := range store.ApplyPersistentBatch(commands) {
					if !result.Applied {
						b.Fatal(result.Err)
					}
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*burst), "ns/write")
		})
	}
}
