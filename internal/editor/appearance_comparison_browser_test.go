//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"streambridge/internal/config"
)

func scheduleComparisonFilter(id, rule, alert string) config.Filter {
	return config.Filter{ID: id, DirectorScenes: []config.DirectorScene{
		{ID: "programme", Name: "播报", Audio: "camera", Priority: 10,
			Appearance: &config.AppearanceRule{ID: rule, Mode: "manual", DurationSeconds: 10, CooldownMS: 15000},
			Layers:     []config.FilterLayer{{Type: "clock"}}},
		{ID: "warning", Name: "故障提示", Audio: "mute", Priority: 20, DebounceMS: 500, CooldownMS: 2000,
			TriggerAlerts: []string{alert}, Layers: []config.FilterLayer{{Type: "text", Text: "offline"}}},
	}}
}

func TestAppearanceComparisonBrowser(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_SCHEDULE_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_SCHEDULE_BROWSER=1 for the isolated comparison browser smoke")
	}
	web := testEditor(t)
	camera, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var opened atomic.Int64
	doneCamera := make(chan struct{})
	go func() {
		defer close(doneCamera)
		for {
			conn, err := camera.Accept()
			if err != nil {
				return
			}
			opened.Add(1)
			conn.Close()
		}
	}()
	defer func() {
		camera.Close()
		<-doneCamera
		if count := opened.Load(); count != 0 {
			t.Errorf("simulation made %d media connections", count)
		}
	}()
	filter := scheduleComparisonFilter("graphics", "insert", "input_stalled")
	single := scheduleComparisonFilter("single", "interrupt", "output_stalled")
	for index := range 10 {
		filter.Layers = append(filter.Layers, config.FilterLayer{Type: "text", Text: "test", Appearance: &config.AppearanceRule{
			ID: fmt.Sprintf("notice-%02d", index), Mode: "event", Event: "notice", DurationSeconds: 30,
		}})
	}
	local := config.Config{LogLevel: "error", Filters: []config.Filter{filter, single}, Sources: []config.Source{{
		ID: "camera", OnDemand: true, URL: "rtsp://" + camera.Addr().String() + "/fake", RTSPTransport: "tcp", IdleTimeoutSecs: 1,
		RTSPOutputs: []config.RTSPOutput{
			{Path: "local", Filter: filter.ID, Username: "reader", Password: rand.Text()},
			{Path: "second", Filter: single.ID, Username: "reader", Password: rand.Text()},
		},
	}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	gateway, done := startAssetBrowserGateway(t, ctx, web, local)
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("gateway shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("gateway did not shut down")
		}
	}()
	original, err := os.ReadFile(web.path)
	if err != nil {
		t.Fatal(err)
	}
	processCtx, stop := context.WithTimeout(t.Context(), 60*time.Second)
	defer stop()
	command := exec.CommandContext(processCtx, "node", filepath.Join("..", "..", "scripts", "schedule-comparison-smoke.cjs"))
	command.Env = append(browserProcessEnv(), "STREAMBRIDGE_LIVE_URL="+web.Address(), "STREAMBRIDGE_LIVE_CODE="+web.code)
	output, err := command.CombinedOutput()
	log := strings.TrimSpace(strings.ReplaceAll(string(output), web.code, "[redacted]"))
	if err != nil {
		t.Fatalf("schedule browser: %v\n%s", err, log)
	}
	t.Log(log)
	current, err := os.ReadFile(web.path)
	if err != nil || !bytes.Equal(original, current) {
		t.Fatal("simulation modified configuration")
	}
	for id, expected := range map[string]int{filter.ID: 11, single.ID: 1} {
		state, err := gateway.AppearanceStatus("camera", id)
		if err != nil || len(state.Appearances) != expected || len(state.Events) != 0 || len(state.Active) != 0 || len(state.Pending) != 0 {
			t.Fatalf("simulation unexpectedly mutated scheduler %q: %v, %d events", id, err, len(state.Events))
		}
		for _, rule := range state.Appearances {
			if rule.TodayRuns != 0 {
				t.Errorf("rule %q activated", rule.ID)
			}
		}
	}
	workers := gateway.ProcessingStatus()
	if len(workers) != len(local.Filters) {
		t.Fatalf("expected both filter branches, got %d", len(workers))
	}
	for _, worker := range workers {
		if worker.State != "idle" || worker.Starts != 0 || worker.PID != 0 {
			t.Error("simulation started a media worker")
		}
	}
}
