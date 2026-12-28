//go:build !lite && !liteweb

package app

import (
	"testing"
	"testing/synctest"
	"time"

	"streambridge/internal/config"
)

func TestDirectorCruisePersistsWithoutBrowser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		spec := config.Filter{ID: "view", Layers: []config.FilterLayer{{Type: "mask", Width: 16, Height: 16}}, DirectorScenes: []config.DirectorScene{
			{ID: "wide", Audio: "camera", Layers: []config.FilterLayer{{Type: "crop", Width: 320, Height: 180}}},
			{ID: "near", Audio: "camera", Layers: []config.FilterLayer{{Type: "crop", Width: 160, Height: 90}}},
			{ID: "alarm", Audio: "mute", Layers: []config.FilterLayer{{Type: "box", Width: 80, Height: 40}}},
		}}
		defaultPlan := config.DigitalCruise{Source: "cam", Filter: spec.ID, Enabled: true, IntervalSeconds: 5, Presets: []string{"wide", "near"}}
		gateway, in := detectionGateway(t, spec)
		gateway.cfg = &config.Config{DigitalCruises: []config.DigitalCruise{defaultPlan}}
		v := in.variants[spec.ID]
		output := v.output
		configure := func() {
			t.Helper()
			gateway.mu.Lock()
			defer gateway.mu.Unlock()
			if err := gateway.syncDigitalCruises(time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		configure()
		check := func(want string, width int) {
			t.Helper()
			synctest.Wait()
			gateway.mu.Lock()
			defer gateway.mu.Unlock()
			status := v.directorStatus(time.Now())
			if status.Scene != want || status.Cruise == nil || status.Cruise.Paused || status.Cruise.NextChange == nil || status.NextChange == nil || status.Mode != "cruise" {
				t.Fatalf("unexpected cruise status: %+v", status)
			}
			if v.output != output || len(v.applied.Layers) != 2 || v.applied.Layers[0].Type != "mask" || v.applied.Layers[1].Width != width {
				t.Fatalf("incorrect branch: %+v", v.applied.Layers)
			}
			if in.source.Fanout.Active() {
				t.Fatal("idle cruise subscribed to source")
			}
		}
		check("wide", 320)
		time.Sleep(4 * time.Second)
		configure()
		time.Sleep(time.Second)
		check("near", 160)
		current, err := gateway.DirectScene(DirectorCommand{Action: "trigger", Source: "cam", Filter: "view", Scene: "alarm", ID: "incident", Mode: "insert", TTLSeconds: 7})
		if err != nil || current.Scene != "alarm" || current.RestoreScene != "near" || !current.Cruise.Paused {
			t.Fatalf("foreground did not suppress cruise: %+v %v", current, err)
		}
		time.Sleep(7 * time.Second)
		check("near", 160)
		time.Sleep(5 * time.Second)
		check("wide", 320)
		gateway.cfg.DigitalCruises[0].Enabled = false
		configure()
		time.Sleep(30 * time.Second)
		synctest.Wait()
		if v.director.timer != nil || v.directorStatus(time.Now()).Cruise != nil || len(v.applied.Layers) != 1 || v.applied.Layers[0].Type != "mask" {
			t.Fatal("disabled cruise did not release timer and restore protected baseline")
		}
		gateway.cfg.DigitalCruises[0].Enabled = true
		configure()
		check("wide", 320)
		gateway.cfg.DigitalCruises = nil
		configure()
		if v.director.timer != nil || v.director.cruise != nil {
			t.Fatal("deleted route retained a deadline")
		}
	})
}

func TestDirectorCruiseVirtualChannelIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := config.Filter{ID: "template", DirectorScenes: []config.DirectorScene{
			{ID: "wide", Audio: "camera", Layers: []config.FilterLayer{{Type: "crop", Width: 320, Height: 180}}},
			{ID: "near", Audio: "camera", Layers: []config.FilterLayer{{Type: "crop", Width: 160, Height: 90}}},
		}}
		g, in := detectionGateway(t, base)
		channel := config.VirtualChannel{ID: "left", Filter: base.ID, Width: 640, Height: 360}
		v := newVariant(in)
		if err := v.apply(channel.FilterSpec("cam", base), in.source.Fanout, g.filterLimiter); err != nil {
			t.Fatal(err)
		}
		in.virtuals = map[string]*variant{"left": v}
		t.Cleanup(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			v.close()
		})
		g.cfg = &config.Config{DigitalCruises: []config.DigitalCruise{{Source: "cam#left", Filter: base.ID, Enabled: true, Presets: []string{"near", "wide"}, IntervalSeconds: 5}}}
		g.mu.Lock()
		err := g.syncDigitalCruises(time.Now())
		g.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		status, err := g.DirectScene(DirectorCommand{Action: "status", Source: "cam#left", Filter: "virtual-cam-left"})
		if err != nil || status.Scene != "wide" || status.Cruise == nil || status.Cruise.Position != 2 || in.variants[base.ID].director != nil {
			t.Fatalf("virtual route leaked to main branch: %+v %v", status, err)
		}
		if len(v.applied.Layers) != 2 || v.applied.Layers[0].Width != 640 || v.applied.Layers[1].Width != 320 {
			t.Fatal("virtual channel lost its original crop")
		}
	})
}
