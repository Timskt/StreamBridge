package control

import (
	"context"
	"errors"
	"math"
	"sync/atomic"
	"testing"
	"time"
)

type testPTZDevice struct {
	moves, stops, reads, closes atomic.Int32
	move                        func(context.Context) error
	stop                        func(context.Context) error
}

func (d *testPTZDevice) Capabilities(context.Context) (PTZCapabilities, error) {
	return PTZCapabilities{PanTilt: true, Zoom: true}, nil
}

func (d *testPTZDevice) Position(context.Context) (PTZPosition, error) {
	d.reads.Add(1)
	pan := .125
	return PTZPosition{Pan: &pan}, nil
}

func (d *testPTZDevice) Execute(ctx context.Context, m PTZMotion) error {
	if m.Stop {
		d.stops.Add(1)
		if d.stop != nil {
			return d.stop(ctx)
		}
		return ctx.Err()
	}
	d.moves.Add(1)
	if d.move != nil {
		return d.move(ctx)
	}
	return ctx.Err()
}

func (d *testPTZDevice) Close() error {
	d.closes.Add(1)
	return nil
}

func TestWebPTZExclusiveLeaseAndSIP(t *testing.T) {
	device := new(testPTZDevice)
	c := NewWebPTZ(device, time.Second)
	t.Cleanup(func() { _ = c.Close() })
	ctx := t.Context()
	motion := PTZMotion{Pan: .2}
	if err := c.Execute(ctx, motion); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Acquire(ctx); !errors.Is(err, ErrPTZBusy) {
		t.Fatalf("Web acquired during SIP move: %v", err)
	}
	if err := c.Execute(ctx, PTZMotion{Stop: true}); err != nil {
		t.Fatal(err)
	}
	lease, err := c.Acquire(ctx)
	if err != nil || len(lease.Token) < 26 || lease.ExpiresInMS < 1000 || lease.MinIntervalMS != 250 {
		t.Fatalf("invalid lease metadata: expires=%d interval=%d err=%v", lease.ExpiresInMS, lease.MinIntervalMS, err)
	}
	if _, err := c.Acquire(ctx); !errors.Is(err, ErrPTZBusy) {
		t.Fatalf("second lease: %v", err)
	}
	for _, blocked := range []PTZMotion{motion, {Stop: true}, {}} {
		if err := c.Execute(ctx, blocked); !errors.Is(err, ErrPTZBusy) {
			t.Fatalf("SIP bypassed Web lease: %v", err)
		}
	}
	if err := c.Stop("incorrect-lease", true); !errors.Is(err, ErrPTZLease) {
		t.Fatalf("release by non-owner: %v", err)
	}
	for _, invalid := range []PTZMotion{{}, {Pan: 2}, {Zoom: math.Inf(1)}, {Tilt: math.NaN()}} {
		if _, err := c.Move(ctx, lease.Token, invalid); !errors.Is(err, ErrPTZMotion) {
			t.Fatalf("accepted invalid velocity: %v", err)
		}
	}
	if position, err := c.Position(ctx); err != nil || position.Pan == nil || *position.Pan != .125 || position.Zoom != nil {
		t.Fatalf("position: %+v %v", position, err)
	}
	if _, err := c.Position(ctx); !errors.Is(err, ErrPTZRate) || device.reads.Load() != 1 {
		t.Fatalf("status read escaped rate limit: %v", err)
	}
	if renewal, err := c.Move(ctx, lease.Token, motion); err != nil || renewal.Token != lease.Token || renewal.ExpiresInMS < 1000 {
		t.Fatalf("move did not renew lease: %v", err)
	}
	if _, err := c.Move(ctx, lease.Token, motion); !errors.Is(err, ErrPTZRate) {
		t.Fatalf("move escaped rate limit: %v", err)
	}
	if err := c.Stop(lease.Token, false); err != nil || device.stops.Load() != 2 {
		t.Fatalf("Stop did not stop while retaining ownership: %v", err)
	}
	if _, err := c.Acquire(ctx); !errors.Is(err, ErrPTZBusy) {
		t.Fatalf("Stop incorrectly released lease: %v", err)
	}
	if err := c.Stop(lease.Token, true); err != nil || device.stops.Load() != 2 {
		t.Fatalf("release after Stop sent an unnecessary motion: %v", err)
	}
	replacement, err := c.Acquire(ctx)
	if err != nil || replacement.Token == lease.Token {
		t.Fatalf("replacement lease did not invalidate owner: %v", err)
	}
	if _, err := c.Move(ctx, replacement.Token, motion); !errors.Is(err, ErrPTZRate) {
		t.Fatalf("new lease bypassed per-camera rate limit: %v", err)
	}
}

func TestWebPTZCancellationAndStopOrdering(t *testing.T) {
	for _, trigger := range []string{"release", "request_cancel", "lease_expiry", "close"} {
		t.Run(trigger, func(t *testing.T) {
			moving := make(chan struct{})
			stopping := make(chan struct{})
			confirm := make(chan struct{})
			device := &testPTZDevice{
				move: func(ctx context.Context) error {
					close(moving)
					<-ctx.Done()
					return ctx.Err()
				},
				stop: func(ctx context.Context) error {
					close(stopping)
					select {
					case <-confirm:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				},
			}
			c := NewWebPTZ(device, 2*time.Second)
			t.Cleanup(func() { _ = c.Close() })
			lease, err := c.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			moveDone := make(chan error, 1)
			go func() { _, err := c.Move(ctx, lease.Token, PTZMotion{Zoom: .5}); moveDone <- err }()
			waitTestPTZ(t, moving, "move")
			operation := make(chan error, 1)
			switch trigger {
			case "release":
				go func() { operation <- c.Stop(lease.Token, true) }()
			case "request_cancel":
				cancel()
			case "lease_expiry":
				// Exercise the actual timer callback without waiting two seconds.
				c.mu.Lock()
				c.lease.deadline = time.Now().Add(10 * time.Millisecond)
				c.lease.timer.Reset(10 * time.Millisecond)
				c.mu.Unlock()
			case "close":
				go func() { operation <- c.Close() }()
			}
			if trigger != "close" {
				waitTestPTZ(t, stopping, "Stop with independent context")
				if _, err = c.Acquire(t.Context()); !errors.Is(err, ErrPTZBusy) {
					t.Fatalf("granted second lease before Stop completed: %v", err)
				}
			}
			close(confirm)
			select {
			case err := <-moveDone:
				if !errors.Is(err, ErrPTZLease) && !errors.Is(err, context.Canceled) {
					t.Fatalf("cancelled move: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("move did not finish")
			}
			if trigger == "release" || trigger == "close" {
				select {
				case err := <-operation:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("operation did not finish")
				}
			}
			if trigger == "close" {
				if _, err = c.Acquire(t.Context()); !errors.Is(err, ErrPTZUnavailable) || device.closes.Load() != 1 {
					t.Fatalf("closed controller remained available: %v", err)
				}
				return
			}
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				if next, err := c.Acquire(t.Context()); err == nil && next.Token != lease.Token {
					return
				}
				time.Sleep(time.Millisecond)
			}
			t.Fatal("controller did not release after Stop")
		})
	}
}

func TestWebPTZFailedStopRequiresConfirmation(t *testing.T) {
	fault := errors.New("fake Stop failed")
	var blocked atomic.Bool
	device := &testPTZDevice{stop: func(ctx context.Context) error {
		if blocked.Load() {
			return fault
		}
		return ctx.Err()
	}}
	c := NewWebPTZ(device, time.Second)
	t.Cleanup(func() { _ = c.Close() })
	lease, err := c.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Move(t.Context(), lease.Token, PTZMotion{Tilt: .5}); err != nil {
		t.Fatal(err)
	}
	blocked.Store(true)
	if err = c.Stop(lease.Token, false); !errors.Is(err, fault) {
		t.Fatalf("failed Stop: %v", err)
	}
	if err = c.Stop(lease.Token, true); !errors.Is(err, ErrPTZLease) {
		t.Fatalf("failed Stop retained lease: %v", err)
	}
	if err = c.Execute(t.Context(), PTZMotion{Pan: .5}); !errors.Is(err, ErrPTZBusy) {
		t.Fatalf("SIP moved before Web camera watchdog window elapsed: %v", err)
	}
	c.mu.Lock()
	c.quarantine = time.Time{}
	c.mu.Unlock()
	if _, err = c.Acquire(t.Context()); !errors.Is(err, fault) {
		t.Fatalf("acquire without confirmed Stop: %v", err)
	}
	blocked.Store(false)
	if _, err = c.Acquire(t.Context()); err != nil {
		t.Fatalf("acquire after confirmed Stop: %v", err)
	}
	if device.stops.Load() != 3 || device.moves.Load() != 1 {
		t.Fatalf("unexpected camera calls: %d stops, %d moves", device.stops.Load(), device.moves.Load())
	}
}

func TestWebPTZStopCannotRenewExpiredLease(t *testing.T) {
	device := new(testPTZDevice)
	c := NewWebPTZ(device, time.Second)
	t.Cleanup(func() { _ = c.Close() })
	lease, err := c.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Move(t.Context(), lease.Token, PTZMotion{Tilt: .5}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.lease.deadline = time.Now().Add(-time.Millisecond)
	c.mu.Unlock()
	if err := c.Stop(lease.Token, false); err != nil || device.stops.Load() != 1 {
		t.Fatalf("expired lease must still be able to stop safely: %v", err)
	}
	if acquired, err := c.Acquire(t.Context()); err != nil || acquired.Token == lease.Token {
		t.Fatalf("expired lease retained ownership after Stop: %v", err)
	}
}

type testOpticalPTZ struct {
	testPTZDevice
	opticalStops atomic.Int32
	stopOptical  func(context.Context) error
}

func (device *testOpticalPTZ) OpticalCapabilities(context.Context) PTZCapabilities {
	return PTZCapabilities{FocusAbsolute: &PTZRange{Min: 0, Max: 2}}
}

func (device *testOpticalPTZ) Presets(context.Context) ([]PTZPreset, error) {
	return nil, ErrPTZUnavailable
}

func (device *testOpticalPTZ) Optical(ctx context.Context, command OpticalCommand) (bool, error) {
	return true, ctx.Err()
}

func (device *testOpticalPTZ) StopOptical(ctx context.Context) error {
	device.opticalStops.Add(1)
	return device.stopOptical(ctx)
}

func TestWebPTZOpticalTimeoutAndFailedStopKeepBothOwnersSafe(t *testing.T) {
	fault := errors.New("fake focus Stop failed")
	stopAttempt := make(chan struct{}, 8)
	var blocked atomic.Bool
	blocked.Store(true)
	device := &testOpticalPTZ{stopOptical: func(ctx context.Context) error {
		stopAttempt <- struct{}{}
		if blocked.Load() {
			return fault
		}
		return ctx.Err()
	}}
	c := NewWebPTZ(device, time.Second)
	t.Cleanup(func() { _ = c.Close() })
	ctx := t.Context()
	if caps, err := c.Capabilities(ctx); err != nil || caps.FocusAbsolute == nil {
		t.Fatalf("optical capability: %v", err)
	}
	lease, err := c.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Optical(ctx, lease.Token, OpticalCommand{Action: "focus", Value: 1}); err != nil {
		t.Fatal(err)
	}
	motion := PTZMotion{Pan: .5}
	if _, err := c.Move(ctx, lease.Token, motion); !errors.Is(err, ErrPTZBusy) {
		t.Fatalf("continuous motion interrupted an optical action: %v", err)
	}
	if err := c.Execute(ctx, motion); !errors.Is(err, ErrPTZBusy) {
		t.Fatalf("SIP motion bypassed optical lease: %v", err)
	}
	c.mu.Lock()
	c.lease.deadline = time.Now().Add(5 * time.Millisecond)
	c.lease.timer.Reset(5 * time.Millisecond)
	c.mu.Unlock()
	waitTestPTZ(t, stopAttempt, "optical lease expiry Stop")
	// Wait for expiry's bounded Stop attempt to publish the failure state.
	c.op.Lock()
	c.op.Unlock()
	if _, err := c.Acquire(ctx); !errors.Is(err, ErrPTZBusy) {
		t.Fatalf("Web bypassed quarantine after a failed optical Stop: %v", err)
	}
	if err := c.Execute(ctx, motion); !errors.Is(err, ErrPTZBusy) {
		t.Fatalf("SIP bypassed failed optical Stop: %v", err)
	}
	c.mu.Lock()
	c.quarantine = time.Time{}
	c.mu.Unlock()
	if err := c.Execute(ctx, motion); !errors.Is(err, fault) {
		t.Fatalf("SIP did not require Stop confirmation: %v", err)
	}
	if device.moves.Load() != 0 || device.stops.Load() != 0 {
		t.Fatal("used PTZ service to clear an unresolved focus move")
	}
	blocked.Store(false)
	c.mu.Lock()
	c.quarantine = time.Time{}
	c.mu.Unlock()
	if err := c.Execute(ctx, motion); err != nil || device.moves.Load() != 1 || device.opticalStops.Load() != 3 {
		t.Fatalf("SIP could not resume after optical Stop confirmation: %v", err)
	}
}

func waitTestPTZ(t *testing.T, event <-chan struct{}, name string) {
	t.Helper()
	select {
	case <-event:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s was not observed", name)
	}
}
