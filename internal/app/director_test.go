//go:build !lite && !liteweb

package app

import (
	"testing"
	"testing/synctest"
	"time"

	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/status"
)

func TestDirectorOperatesOnVirtualChannelRendition(t *testing.T) {
	scene := config.DirectorScene{ID: "detail", Name: "Detail", Priority: 10, Layers: []config.FilterLayer{{
		Type: "crop", X: 100, Y: 50, Width: 320, Height: 180,
	}}}
	g, in := detectionGateway(t)
	virtualSpec := config.Filter{ID: "virtual-cam-detail", DirectorScenes: []config.DirectorScene{scene}}
	virtual := newVariant(in)
	if err := virtual.apply(virtualSpec, in.source.Fanout, g.filterLimiter); err != nil {
		t.Fatal(err)
	}
	in.virtualMu.Lock()
	in.virtuals = map[string]*variant{"detail": virtual}
	in.virtualMu.Unlock()
	t.Cleanup(virtual.close)

	command := DirectorCommand{Source: "cam#detail", Filter: virtualSpec.ID, Action: "trigger", ID: "digital-detail", Scene: scene.ID, Mode: "set"}
	status, err := g.DirectScene(command)
	if err != nil {
		t.Fatal(err)
	}
	if status.Scene != scene.ID || virtual.director == nil || virtual.applied.Layers[len(virtual.applied.Layers)-1] != scene.Layers[0] {
		t.Fatalf("virtual crop scene was not applied to its rendition: status=%+v applied=%+v", status, virtual.applied)
	}
	if _, err := g.DirectScene(DirectorCommand{Source: "cam#missing", Filter: virtualSpec.ID, Action: "status"}); err != ErrSceneUnavailable {
		t.Fatalf("unknown virtual channel error=%v, want unavailable", err)
	}
}

func TestDirectorKeepsBaselineMaskAndRestoresTemporaryScene(t *testing.T) {
	spec := config.Filter{ID: "main", Layers: []config.FilterLayer{{Type: "mask", Width: 48, Height: 48}}, DirectorScenes: []config.DirectorScene{
		{ID: "steady", Priority: 10, Audio: "camera", Layers: []config.FilterLayer{{Type: "clock"}}},
		{ID: "alarm", Priority: 90, Audio: "mute", Layers: []config.FilterLayer{{Type: "text", Text: "核实现场", X: 16, Y: 16}}},
	}}
	gateway, input := detectionGateway(t, spec)
	branch := input.variants[spec.ID].output

	set := DirectorCommand{Source: "cam", Filter: "main", Action: "trigger", ID: "normal", Scene: "steady", Mode: string(automation.DirectorSet)}
	current, err := gateway.DirectScene(set)
	if err != nil || current.Scene != "steady" || current.State != "idle" {
		t.Fatalf("persistent scene did not activate: %+v, %v", current, err)
	}
	effective := input.variants[spec.ID].effectiveSpec(time.Now())
	if len(effective.Layers) != 2 || effective.Layers[0].Type != "mask" || effective.Layers[1].Type != "clock" || effective.Mute {
		t.Fatalf("persistent scene lost its baseline mask or camera audio: %+v", effective)
	}
	if input.variants[spec.ID].output != branch {
		t.Fatal("scene activation replaced the shared output fanout")
	}

	insert := DirectorCommand{Source: "cam", Filter: "main", Action: "trigger", ID: "urgent", Scene: "alarm", Mode: string(automation.DirectorInsert), TTLSeconds: 1}
	current, err = gateway.DirectScene(insert)
	if err != nil || current.Scene != "alarm" || current.RestoreScene != "steady" || current.Mode != string(automation.DirectorInsert) {
		t.Fatalf("temporary priority scene did not expose its restoration target: %+v, %v", current, err)
	}
	effective = input.variants[spec.ID].effectiveSpec(time.Now())
	if len(effective.Layers) != 2 || effective.Layers[0].Type != "mask" || effective.Mute != true {
		t.Fatalf("temporary scene lost privacy or mute policy: %+v", effective)
	}
	current, err = gateway.DirectScene(DirectorCommand{Source: "cam", Filter: "main", Action: "cancel", ID: "urgent"})
	if err != nil || current.Scene != "steady" || current.RestoreScene != "" {
		t.Fatalf("cancel did not restore the persistent scene: %+v, %v", current, err)
	}
}

func TestDirectorDebounceAndExpiryApplyWithoutReplacingBranch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		spec := config.Filter{ID: "main", Layers: []config.FilterLayer{{Type: "mask", Width: 48, Height: 48}}, DirectorScenes: []config.DirectorScene{
			{ID: "alert", Audio: "camera", Priority: 80, DebounceMS: 500, Layers: []config.FilterLayer{{Type: "box", Width: 32, Height: 32}}},
		}}
		gateway, input := detectionGateway(t, spec)
		branch := input.variants[spec.ID].output
		command := DirectorCommand{Source: "cam", Filter: "main", Action: "trigger", ID: "event", Scene: "alert", Mode: string(automation.DirectorInsert), TTLSeconds: 1}
		current, err := gateway.DirectScene(command)
		if err != nil || current.Scene != "" || current.State != "pending" || len(current.Pending) != 1 {
			t.Fatalf("debounced scene did not remain pending: %+v, %v", current, err)
		}
		time.Sleep(500 * time.Millisecond)
		synctest.Wait()
		current, err = gateway.DirectScene(DirectorCommand{Source: "cam", Filter: "main", Action: "status"})
		if err != nil || current.Scene != "alert" || len(current.Pending) != 0 {
			t.Fatalf("debounced scene did not become active: %+v, %v", current, err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		current, err = gateway.DirectScene(DirectorCommand{Source: "cam", Filter: "main", Action: "status"})
		if err != nil || current.Scene != "" || len(current.Active) != 0 {
			t.Fatalf("expired scene failed to restore baseline: %+v, %v", current, err)
		}
		if input.variants[spec.ID].output != branch {
			t.Fatal("scene expiry replaced the shared output fanout")
		}
	})
}

func TestDirectorRejectsSecondActivationOfSameScene(t *testing.T) {
	spec := config.Filter{ID: "main", DirectorScenes: []config.DirectorScene{
		{ID: "one", Audio: "camera", Layers: []config.FilterLayer{{Type: "clock"}}},
	}}
	gateway, _ := detectionGateway(t, spec)
	first := DirectorCommand{Source: "cam", Filter: "main", Action: "trigger", ID: "first", Scene: "one", Mode: string(automation.DirectorSet)}
	if _, err := gateway.DirectScene(first); err != nil {
		t.Fatal(err)
	}
	second := first
	second.ID = "second"
	if current, err := gateway.DirectScene(second); err != nil || current.Activation != "second" {
		t.Fatalf("same-scene persistent replacement did not succeed: %+v, %v", current, err)
	}
	second.ID = "temporary"
	second.Mode = string(automation.DirectorInsert)
	second.TTLSeconds = 1
	if _, err := gateway.DirectScene(second); err != ErrSceneConflict {
		t.Fatalf("second scene activation got %v", err)
	}
}

func TestDirectorSceneEditsKeepActivationAndDeadline(t *testing.T) {
	spec := config.Filter{ID: "main", DirectorScenes: []config.DirectorScene{
		{ID: "alarm", Audio: "mute", Layers: []config.FilterLayer{{Type: "mask", Width: 32, Height: 32}}},
	}}
	gateway, input := detectionGateway(t, spec)
	current, err := gateway.DirectScene(DirectorCommand{Source: "cam", Filter: "main", Action: "trigger", ID: "active", Scene: "alarm", Mode: string(automation.DirectorInsert), TTLSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	expires := *current.Active[0].ExpiresAt
	v := input.variants["main"]
	oldOutput := v.output
	oldWorker := v.done

	updated := spec
	updated.DirectorScenes = append([]config.DirectorScene(nil), spec.DirectorScenes...)
	updated.DirectorScenes[0].Name = "告警说明"
	gateway.mu.Lock()
	err = v.apply(updated, input.source.Fanout, gateway.filterLimiter)
	v.refreshDirector(gateway, input, time.Now())
	gateway.mu.Unlock()
	if err != nil || v.done != oldWorker {
		t.Fatalf("display name edit restarted its media worker: %v", err)
	}
	updated.DirectorScenes[0].Layers = []config.FilterLayer{{Type: "mask", Width: 64, Height: 32}}
	gateway.mu.Lock()
	err = v.apply(updated, input.source.Fanout, gateway.filterLimiter)
	v.refreshDirector(gateway, input, time.Now())
	gateway.mu.Unlock()
	current, statusErr := gateway.DirectScene(DirectorCommand{Source: "cam", Filter: "main", Action: "status"})
	if err != nil || statusErr != nil || current.Activation != "active" || !current.Active[0].ExpiresAt.Equal(expires) || v.applied.Layers[0].Width != 64 || v.output != oldOutput {
		t.Fatalf("scene layer edit lost its active lifetime, media branch or pixels: %+v, %v, %v", current, err, statusErr)
	}
}

func TestDirectorConfiguredAlertsTriggerAndRecoverFaultScene(t *testing.T) {
	spec := config.Filter{ID: "main", DirectorScenes: []config.DirectorScene{
		{ID: "normal", Audio: "camera", Priority: 0, Layers: []config.FilterLayer{{Type: "clock"}}},
		{ID: "alarm", Audio: "mute", Priority: 90, TriggerAlerts: []string{"registration_retry", "output_stalled"}, Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}}},
	}}
	gateway, input := detectionGateway(t, spec)
	v := input.variants["main"]
	now := time.Now()
	alerts := []status.Alert{{Source: "cam", Target: "platform", Reason: "registration_retry"}}
	gateway.mu.Lock()
	gateway.syncAlertScenes(alerts, now)
	gateway.syncAlertScenes(alerts, now.Add(time.Second))
	gateway.mu.Unlock()
	current, err := gateway.DirectScene(DirectorCommand{Source: "cam", Filter: "main", Action: "status"})
	if err != nil || current.Scene != "alarm" || current.Mode != string(automation.DirectorFault) || len(current.Active) != 1 || !v.applied.Mute {
		t.Fatalf("operational alert did not activate the configured fault scene: %+v, %v", current, err)
	}
	gateway.mu.Lock()
	gateway.syncAlertScenes(nil, now.Add(2*time.Second))
	gateway.mu.Unlock()
	current, err = gateway.DirectScene(DirectorCommand{Source: "cam", Filter: "main", Action: "status"})
	if err != nil || current.Scene != "" || len(current.Active) != 0 || v.applied.Mute {
		t.Fatalf("alert recovery did not clear the fault scene and restore camera audio: %+v, %v", current, err)
	}
	if len(current.Events) != 2 || current.Events[0].Action != "alert_trigger" || current.Events[1].Action != "alert_clear" {
		t.Fatalf("expected bounded trigger and clear history: %+v", current.Events)
	}
}

func TestDirectorAlertRetriesAfterCooldownAndDoesNotFloodEvents(t *testing.T) {
	spec := config.Filter{ID: "main", DirectorScenes: []config.DirectorScene{{
		ID: "alarm", Audio: "mute", Priority: 90, CooldownMS: 10000,
		TriggerAlerts: []string{"registration_retry"}, Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}},
	}}}
	gateway, input := detectionGateway(t, spec)
	now := time.Now()
	if _, err := gateway.DirectScene(DirectorCommand{Source: "cam", Filter: "main", Action: "trigger", ID: "manual", Scene: "alarm", Mode: "fault"}); err != nil {
		t.Fatal(err)
	}
	if _, err := gateway.DirectScene(DirectorCommand{Source: "cam", Filter: "main", Action: "cancel", ID: "manual"}); err != nil {
		t.Fatal(err)
	}
	director := input.variants["main"].director
	initialEvents := len(director.events)
	deadline := director.engine.Snapshot(time.Now()).NextDeadline
	alerts := []status.Alert{{Source: "cam", Target: "platform", Reason: "registration_retry"}}
	gateway.mu.Lock()
	gateway.syncAlertScenes(alerts, now)
	gateway.syncAlertScenes(alerts, now.Add(time.Second))
	gateway.mu.Unlock()
	if got := len(director.events) - initialEvents; got != 1 {
		t.Fatalf("cooldown rejection event was duplicated: %d", got)
	}
	gateway.mu.Lock()
	gateway.syncAlertScenes(alerts, now.Add(9*time.Second))
	gateway.mu.Unlock()
	if current := input.variants["main"].director.engine.Snapshot(now.Add(9 * time.Second)); current.Scene != nil {
		t.Fatalf("alert scene activated before cooldown: %+v", current)
	}
	gateway.mu.Lock()
	gateway.syncAlertScenes(alerts, deadline)
	gateway.mu.Unlock()
	current := director.engine.Snapshot(deadline)
	if current.Scene == nil || current.Scene.SceneID != "alarm" {
		t.Fatalf("alert scene did not retry after cooldown: %+v", current)
	}
	if events := director.events[initialEvents:]; len(events) != 2 || events[0].Result != "rejected" || events[1].Result != "applied" {
		t.Fatalf("alert retry history was not bounded to state changes: %+v", events)
	}
}
