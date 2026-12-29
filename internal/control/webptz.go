package control

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"math"
	"sync"
	"time"
)

var (
	ErrPTZUnavailable = errors.New("physical PTZ is unavailable")
	ErrPTZBusy        = errors.New("physical PTZ is busy")
	ErrPTZLease       = errors.New("physical PTZ lease is inactive")
	ErrPTZRate        = errors.New("physical PTZ rate limit")
	ErrPTZMotion      = errors.New("invalid physical PTZ velocity")
)

const (
	webLeaseDuration = 2 * time.Second
	webMoveInterval  = 250 * time.Millisecond
	webMoveDeadline  = 750 * time.Millisecond
	webStopDeadline  = time.Second
	webReadDeadline  = 3 * time.Second
	webPositionRate  = time.Second
)

// WebPTZMoveTimeout is the maximum duration a camera may apply a Web gesture.
const WebPTZMoveTimeout = time.Second

// ONVIF absolute focus and GotoPreset have no native timeout field.
// Their independent device controller watchdog uses this deadline.
const WebPTZOpticalTimeout = 2 * time.Second

type ptzMovement uint8

const (
	noPTZMovement ptzMovement = iota
	ptzContinuous
	ptzOptical
)

type PTZLease struct {
	Token         string `json:"lease"`
	ExpiresInMS   int64  `json:"expires_in_ms"`
	MinIntervalMS int64  `json:"min_interval_ms"`
}

// WebPTZ admits one Web lease or existing GB28181 control for a camera. It
// serializes camera I/O with op. mu protects lease state and lets stop,
// expiry and retirement interrupt an in-flight Web move without waiting
// for the network. Never hold mu while entering op or calling the camera.
type WebPTZ struct {
	camera     PTZDevice
	gbDuration time.Duration
	op         sync.Mutex
	mu         sync.Mutex
	closed     bool
	closeDone  chan struct{}
	lease      *ptzLease
	needsStop  ptzMovement
	gbMoving   time.Time
	quarantine time.Time

	// These values are accessed only while holding op.
	capabilities *PTZCapabilities
	optical      PTZCapabilities
	lastProbe    time.Time
	lastOptical  time.Time
	lastPresets  time.Time
	lastPosition time.Time
	lastMove     time.Time
}

type ptzLease struct {
	token    string
	deadline time.Time
	timer    *time.Timer
	cancel   context.CancelFunc
	moving   ptzMovement
	ending   bool
}

func NewWebPTZ(camera PTZDevice, gbDuration time.Duration) *WebPTZ {
	return &WebPTZ{camera: camera, gbDuration: gbDuration}
}

func (c *WebPTZ) tryOperation() error {
	if !c.op.TryLock() {
		return ErrPTZBusy
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		c.op.Unlock()
		return ErrPTZUnavailable
	}
	return nil
}

// Execute is the existing SIP control entry point. A Web lease owns the
// complete PTZ session, including Stop. If the last command left a move
// uncertain, Web requires an acknowledged Stop before granting its lease.
func (c *WebPTZ) Execute(ctx context.Context, motion PTZMotion) error {
	if err := c.tryOperation(); err != nil {
		return err
	}
	defer c.op.Unlock()
	c.mu.Lock()
	stop := motion.Stop || (motion.Pan == 0 && motion.Tilt == 0 && motion.Zoom == 0)
	needsOpticalStop := c.needsStop == ptzOptical
	busy := c.lease != nil || (!stop || needsOpticalStop) && time.Now().Before(c.quarantine)
	c.mu.Unlock()
	if busy {
		return ErrPTZBusy
	}
	if needsOpticalStop {
		// If the optical watchdog has not already confirmed Stop, require it
		// before accepting SIP movement. Rate-limit retries from either owner.
		stopCtx, cancel := context.WithTimeout(ctx, webStopDeadline)
		err := c.stopMotion(stopCtx, ptzOptical)
		cancel()
		c.mu.Lock()
		if err != nil {
			c.quarantine = time.Now().Add(WebPTZMoveTimeout)
		} else {
			c.needsStop = noPTZMovement
			c.quarantine = time.Time{}
		}
		c.mu.Unlock()
		if err != nil || stop {
			return err
		}
	}
	err := c.camera.Execute(ctx, motion)
	c.mu.Lock()
	// A timeout can leave the camera moving even without a reply.
	if stop && err == nil {
		c.gbMoving = time.Time{}
		c.quarantine = time.Time{}
		c.needsStop = noPTZMovement
	} else if !stop && !motionRejected(err) {
		c.gbMoving = time.Now().Add(c.gbDuration)
		c.needsStop = ptzContinuous
	}
	c.mu.Unlock()
	return err
}

func (c *WebPTZ) probe(ctx context.Context) (PTZCapabilities, error) {
	if c.capabilities != nil {
		return *c.capabilities, nil
	}
	if time.Since(c.lastProbe) < webPositionRate {
		return PTZCapabilities{}, ErrPTZRate
	}
	c.lastProbe = time.Now()
	ctx, cancel := context.WithTimeout(ctx, webReadDeadline)
	defer cancel()
	supported, err := c.camera.Capabilities(ctx)
	if err == nil {
		c.capabilities = &supported
	}
	return supported, err
}

func (c *WebPTZ) Capabilities(ctx context.Context) (PTZCapabilities, error) {
	if err := c.tryOperation(); err != nil {
		return PTZCapabilities{}, err
	}
	defer c.op.Unlock()
	base, err := c.probe(ctx)
	if err != nil {
		return base, err
	}
	return c.withOptical(ctx, base), nil
}

func (c *WebPTZ) withOptical(ctx context.Context, base PTZCapabilities) PTZCapabilities {
	c.mu.Lock()
	leased := c.lease != nil
	c.mu.Unlock()
	if device, ok := c.camera.(OpticalPTZDevice); ok && !leased && time.Since(c.lastOptical) >= webPositionRate {
		c.lastOptical = time.Now()
		ctx, cancel := context.WithTimeout(ctx, webReadDeadline)
		c.optical = device.OpticalCapabilities(ctx)
		cancel()
	}
	base.Presets, base.FocusAbsolute, base.Iris = c.optical.Presets, c.optical.FocusAbsolute, c.optical.Iris
	return base
}

func (c *WebPTZ) Presets(ctx context.Context) ([]PTZPreset, error) {
	if err := c.tryOperation(); err != nil {
		return nil, err
	}
	defer c.op.Unlock()
	c.mu.Lock()
	leased := c.lease != nil
	c.mu.Unlock()
	if leased {
		return nil, ErrPTZBusy
	}
	device, ok := c.camera.(OpticalPTZDevice)
	if !ok {
		return nil, ErrPTZUnavailable
	}
	if time.Since(c.lastPresets) < webPositionRate {
		return nil, ErrPTZRate
	}
	c.lastPresets = time.Now()
	ctx, cancel := context.WithTimeout(ctx, webReadDeadline)
	defer cancel()
	return device.Presets(ctx)
}

func (c *WebPTZ) Position(ctx context.Context) (PTZPosition, error) {
	if err := c.tryOperation(); err != nil {
		return PTZPosition{}, err
	}
	defer c.op.Unlock()
	if _, err := c.probe(ctx); err != nil {
		return PTZPosition{}, err
	}
	if time.Since(c.lastPosition) < webPositionRate {
		return PTZPosition{}, ErrPTZRate
	}
	c.lastPosition = time.Now()
	// A status read must not hold Stop behind a long RPC when a lease is active.
	ctx, cancel := context.WithTimeout(ctx, webMoveDeadline)
	defer cancel()
	return c.camera.Position(ctx)
}

func (c *WebPTZ) Acquire(ctx context.Context) (PTZLease, error) {
	if err := c.tryOperation(); err != nil {
		return PTZLease{}, err
	}
	defer c.op.Unlock()
	c.mu.Lock()
	now := time.Now()
	busy, needsStop := c.lease != nil || now.Before(c.gbMoving) || now.Before(c.quarantine), c.needsStop
	c.mu.Unlock()
	if busy {
		return PTZLease{}, ErrPTZBusy
	}
	capabilities, err := c.probe(ctx)
	if err != nil {
		return PTZLease{}, err
	}
	if !capabilities.PanTilt && !capabilities.Zoom {
		capabilities = c.withOptical(ctx, capabilities)
		if !capabilities.Presets && capabilities.FocusAbsolute == nil && capabilities.Iris == nil {
			return PTZLease{}, ErrPTZUnavailable
		}
	}
	if needsStop != noPTZMovement {
		ctx, cancel := context.WithTimeout(ctx, webStopDeadline)
		err = c.stopMotion(ctx, needsStop)
		cancel()
		if err != nil {
			if needsStop == ptzOptical {
				c.mu.Lock()
				c.quarantine = time.Now().Add(WebPTZMoveTimeout)
				c.mu.Unlock()
			}
			return PTZLease{}, err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || ctx.Err() != nil {
		return PTZLease{}, ErrPTZUnavailable
	}
	c.needsStop = noPTZMovement
	lease := &ptzLease{token: rand.Text(), deadline: time.Now().Add(webLeaseDuration)}
	c.lease = lease
	lease.timer = time.AfterFunc(webLeaseDuration, func() { c.expire(lease) })
	return lease.snapshot(), nil
}

func (l *ptzLease) snapshot() PTZLease {
	return PTZLease{Token: l.token, ExpiresInMS: max(0, time.Until(l.deadline).Milliseconds()), MinIntervalMS: webMoveInterval.Milliseconds()}
}

func (l *ptzLease) owns(token string) bool {
	return l != nil && subtle.ConstantTimeCompare([]byte(l.token), []byte(token)) == 1
}

func webMotionValid(motion PTZMotion) bool {
	if motion.Stop || (motion.Pan == 0 && motion.Tilt == 0 && motion.Zoom == 0) {
		return false
	}
	for _, axis := range [...]float64{motion.Pan, motion.Tilt, motion.Zoom} {
		if math.IsNaN(axis) || math.Abs(axis) > 1 {
			return false
		}
	}
	return true
}

func motionRejected(err error) bool {
	return errors.Is(err, ErrPTZMotion) || errors.Is(err, ErrPTZUnavailable) || errors.Is(err, ErrPTZBusy)
}

func (c *WebPTZ) Move(ctx context.Context, token string, motion PTZMotion) (PTZLease, error) {
	if !webMotionValid(motion) {
		return PTZLease{}, ErrPTZMotion
	}
	motion.MaxDuration = WebPTZMoveTimeout
	return c.move(ctx, token, ptzContinuous, func(ctx context.Context) (bool, error) {
		if (motion.Pan != 0 || motion.Tilt != 0) && !c.capabilities.PanTilt || motion.Zoom != 0 && !c.capabilities.Zoom {
			return false, ErrPTZMotion
		}
		err := c.camera.Execute(ctx, motion)
		return !motionRejected(err), err
	})
}

func (c *WebPTZ) Optical(ctx context.Context, token string, command OpticalCommand) (PTZLease, error) {
	device, ok := c.camera.(OpticalPTZDevice)
	if !ok {
		return PTZLease{}, ErrPTZUnavailable
	}
	return c.move(ctx, token, ptzOptical, func(ctx context.Context) (bool, error) {
		if err := command.Check(c.optical); err != nil {
			return false, err
		}
		// An unknown preset may require a bounded list refresh. Rate-limit
		// optical requests before any device read.
		c.lastMove = time.Now()
		return device.Optical(ctx, command)
	})
}

func (c *WebPTZ) move(ctx context.Context, token string, movement ptzMovement, send func(context.Context) (bool, error)) (PTZLease, error) {
	if err := c.tryOperation(); err != nil {
		return PTZLease{}, err
	}
	defer c.op.Unlock()
	c.mu.Lock()
	lease := c.lease
	if !lease.owns(token) || lease.ending || !time.Now().Before(lease.deadline) {
		c.mu.Unlock()
		return PTZLease{}, ErrPTZLease
	}
	if lease.moving == ptzOptical || lease.moving != noPTZMovement && movement != lease.moving {
		c.mu.Unlock()
		return PTZLease{}, ErrPTZBusy
	}
	if time.Since(c.lastMove) < webMoveInterval {
		c.mu.Unlock()
		return PTZLease{}, ErrPTZRate
	}
	ctx, cancel := context.WithTimeout(ctx, min(webMoveDeadline, time.Until(lease.deadline)))
	lease.cancel = cancel
	c.mu.Unlock()
	moving, err := send(ctx)
	if err == nil {
		err = ctx.Err()
	}
	cancel()
	c.mu.Lock()
	lease.cancel = nil
	if moving {
		lease.moving = movement
	}
	if moving || !motionRejected(err) {
		c.lastMove = time.Now()
	}
	if c.closed || lease.ending || !time.Now().Before(lease.deadline) {
		c.mu.Unlock()
		return PTZLease{}, ErrPTZLease
	}
	if err == nil {
		lease.deadline = time.Now().Add(webLeaseDuration)
		result := lease.snapshot()
		c.mu.Unlock()
		return result, nil
	}
	if !moving && motionRejected(err) {
		c.mu.Unlock()
		return PTZLease{}, err
	}
	// A move may be applied despite an HTTP error. Revoke the lease and
	// send Stop using an independent context before another owner can move.
	lease.ending = true
	lease.timer.Stop()
	c.mu.Unlock()
	return PTZLease{}, errors.Join(err, c.finish(lease, false))
}

func (c *WebPTZ) stopMotion(ctx context.Context, movement ptzMovement) error {
	if movement == ptzOptical {
		return c.camera.(OpticalPTZDevice).StopOptical(ctx)
	}
	return c.camera.Execute(ctx, PTZMotion{Stop: true})
}

func (c *WebPTZ) Stop(token string, release bool) error {
	c.mu.Lock()
	lease := c.lease
	if c.closed || !lease.owns(token) || lease.ending {
		c.mu.Unlock()
		return ErrPTZLease
	}
	return c.endLocked(lease, !release && time.Now().Before(lease.deadline))
}

func (c *WebPTZ) expire(lease *ptzLease) {
	c.mu.Lock()
	if c.closed || c.lease != lease || lease.ending {
		c.mu.Unlock()
		return
	}
	if remaining := time.Until(lease.deadline); remaining > 0 {
		lease.timer.Reset(remaining)
		c.mu.Unlock()
		return
	}
	_ = c.endLocked(lease, false)
}

// endLocked consumes mu, marks the lease closed to new moves, and wakes an
// executing move first. There is at most one waiter per camera.
func (c *WebPTZ) endLocked(lease *ptzLease, retain bool) error {
	lease.ending = true
	lease.timer.Stop()
	if lease.cancel != nil {
		lease.cancel()
	}
	c.mu.Unlock()
	c.op.Lock()
	defer c.op.Unlock()
	return c.finish(lease, retain)
}

// finish requires op. A failed stop revokes the lease, leaves the camera
// watchdog armed, and requires confirmation before granting a new Web lease.
// A disposed controller owns its own Stop.
func (c *WebPTZ) finish(lease *ptzLease, retain bool) error {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return ErrPTZUnavailable
	}
	var err error
	if lease.moving != noPTZMovement {
		ctx, cancel := context.WithTimeout(context.Background(), webStopDeadline)
		err = c.stopMotion(ctx, lease.moving)
		cancel()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.needsStop = lease.moving
		c.quarantine = time.Now().Add(WebPTZMoveTimeout)
	} else {
		c.needsStop = noPTZMovement
	}
	if retain && !c.closed && err == nil {
		lease.deadline = time.Now().Add(webLeaseDuration)
		lease.ending, lease.moving = false, noPTZMovement
		lease.timer.Reset(webLeaseDuration)
	} else {
		c.lease = nil
	}
	return err
}

func (c *WebPTZ) Close() error {
	c.mu.Lock()
	if c.closed {
		done := c.closeDone
		c.mu.Unlock()
		<-done
		return nil
	}
	c.closed = true
	c.closeDone = make(chan struct{})
	if lease := c.lease; lease != nil {
		lease.timer.Stop()
		if lease.cancel != nil {
			lease.cancel()
		}
		c.lease = nil
	}
	c.mu.Unlock()
	defer close(c.closeDone)
	c.op.Lock()
	defer c.op.Unlock()
	return c.camera.Close()
}
