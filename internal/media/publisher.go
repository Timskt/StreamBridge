package media

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

var ErrPublicationSuperseded = errors.New("media publication was superseded")

// PublicationGuard lets a sender stop submitting packets from an older
// rendition, including if its packetizer was still working during the switch.
// A zero guard allows writes. Already submitted packets belong to the transport.
type PublicationGuard struct {
	ctx     context.Context
	input   *Fanout
	queue   *queueObservation
	frame   uint32
	binding *atomic.Uint64
	epoch   uint64
}

func (s Subscriber) PublicationGuard(ctx context.Context, frame PSFrame) PublicationGuard {
	return PublicationGuard{ctx: ctx, input: s.fanout, queue: s.queue, frame: frame.generation}
}

func (g PublicationGuard) Current() bool {
	return (g.ctx == nil || g.ctx.Err() == nil) &&
		(g.input == nil || g.input.generation.Load() == g.frame) &&
		(g.binding == nil || g.binding.Load() == g.epoch)
}

// UnitSender owns a single negotiated output connection. Compatible is
// evaluated on complete random access units, where the source can change
// video parameters and audio tracks. Done may return nil for write-only I/O.
type UnitSender interface {
	Compatible(*Fanout, AccessUnit) bool
	// Check the guard immediately before submitting each packet or batch to
	// the transport and return ErrPublicationSuperseded if it has changed.
	Send(AccessUnit, PublicationGuard) error
	Done() <-chan struct{}
	Close()
}

type OpenSender func(context.Context, *Fanout, AccessUnit) (UnitSender, error)

// UnitGate is local to one output subscription. It starts closed and admits
// predictive pictures and audio only after a complete random access picture.
type UnitGate struct {
	ready, requested bool
	video            Codec
}

func (g *UnitGate) wait(sub Subscriber) {
	g.ready = false
	if !g.requested && sub.fanout != nil {
		sub.fanout.RequestKeyframe()
		g.requested = true
	}
}

func (g *UnitGate) Accept(sub Subscriber, frame PSFrame) bool {
	u := frame.Unit
	if frame.Unit == nil || sub.Superseded(frame) {
		return false // Flush marks the next queued frame for recovery.
	}
	if frame.Discontinuity || frame.RecoveryRequired {
		g.ready = false
	}
	if u.IsAudio() {
		if !g.ready {
			g.wait(sub)
			return false
		}
		return !u.Discontinuity && !sub.Expired(frame) && len(u.Payload) > 0 && len(u.Payload) <= 8<<20
	}
	if sub.Expired(frame) || !u.IsVideo() || !u.validNALUs() {
		g.wait(sub)
		return false
	}
	if u.Random {
		if !u.hasRandomAccessPicture() {
			g.wait(sub)
			return false
		}
		g.ready, g.requested, g.video = true, false, u.Codec
	}
	if !g.ready || g.video != u.Codec {
		g.wait(sub)
		return false
	}
	return true
}

// PublisherInput lets one outbound connection follow the active rendition.
// Changing the binding invalidates dequeued units without waiting for I/O.
type PublisherInput struct {
	mu        sync.Mutex
	input     *Fanout
	active    Subscriber
	changed   chan struct{}
	binding   atomic.Uint64
	target    DeliveryTarget
	defaultID string
}

func NewPublisherInput(input *Fanout) *PublisherInput {
	return &PublisherInput{input: input, changed: make(chan struct{}, 1)}
}

var publisherSerial atomic.Uint64

// NewLivePublisher labels an outbound connection without retaining or exposing
// the destination URL. The diagnostic number survives reconnects and rebinds.
func NewLivePublisher(input *Fanout, protocol, id string) *PublisherInput {
	p := NewPublisherInput(input)
	p.defaultID = "#" + strconv.FormatUint(publisherSerial.Add(1), 10)
	if id == "" {
		id = p.defaultID
	}
	p.target = DeliveryTarget{Protocol: protocol, ID: id}
	return p
}

// RequestKeyframe routes receiver feedback to the current subscription, even
// when the network connection outlives a change of source or filter.
func (p *PublisherInput) RequestKeyframe() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.active.C != nil {
		p.input.RequestKeyframe()
	}
}

func (p *PublisherInput) ReplaceInput(input *Fanout) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.replaceBinding(input, p.target.ID)
}

// ReplaceBinding switches the input and delivery identity together. A write
// from the previous binding cannot advance the new output's clock.
func (p *PublisherInput) ReplaceBinding(input *Fanout, id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if id == "" {
		id = p.defaultID
	}
	p.replaceBinding(input, id)
}

func (p *PublisherInput) replaceBinding(input *Fanout, id string) {
	if p.input == input && p.target.ID == id {
		return
	}
	p.binding.Add(1)
	p.target.ID = id
	p.input = input
	if p.active.C != nil {
		p.active.Stop() // drain queued references and wake a blocked reader
		p.active = Subscriber{}
	}
	select {
	case p.changed <- struct{}{}:
	default:
	}
}

// Run retries after connection errors or temporary subscription limits.
// Only one goroutine calls Run or Publish on any PublisherInput.
func (p *PublisherInput) Run(ctx context.Context, retry time.Duration, open OpenSender) {
	delay := retry
	for ctx.Err() == nil {
		started := time.Now()
		_ = p.Publish(ctx, open)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) >= 30*time.Second {
			delay = retry
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-p.changed:
			timer.Stop()
			delay = retry
		case <-timer.C:
			delay = min(2*delay, 15*time.Second)
		}
	}
}

func (p *PublisherInput) subscribe(ctx context.Context) (*Fanout, Subscriber, uint64, DeliveryTarget, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.changed:
	default:
	}
	if p.input == nil {
		return nil, Subscriber{}, 0, DeliveryTarget{}, errors.New("media publisher input is unavailable")
	}
	sub, ok := p.input.SubscribeUnits(ctx)
	if !ok {
		return nil, Subscriber{}, 0, DeliveryTarget{}, errors.New("media output session limit reached")
	}
	p.active = sub
	return p.input, sub, p.binding.Load(), p.target, nil
}

func (p *PublisherInput) release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.active.C != nil {
		p.active.Stop()
		p.active = Subscriber{}
	}
}

// Publish starts one connection attempt, preserving a compatible sender across
// input changes. A new codec/track configuration reuses its first decodable
// unit for renegotiation, instead of waiting for yet another GOP.
func (p *PublisherInput) Publish(ctx context.Context, open OpenSender) error {
	var sender UnitSender
	var disconnected <-chan struct{}
	defer func() {
		p.release()
		if sender != nil {
			sender.Close()
		}
	}()
	var clock PublicationClock
	for ctx.Err() == nil {
		input, sub, epoch, target, err := p.subscribe(ctx)
		if err != nil {
			return err
		}
		var gate UnitGate
		switched := sender != nil
	read:
		for {
			var frame PSFrame
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-disconnected:
				return errors.New("media publisher disconnected")
			case next, ok := <-sub.C:
				if !ok {
					break read
				}
				frame = next
			}
			// Copy the small AU header before returning its pooled reference.
			// Payload and NALU buffers remain immutable and shared.
			unitValue := *frame.Unit
			frame.Unit = &unitValue
			frame.Release()
			if !gate.Accept(sub, frame) {
				continue
			}
			guard := sub.PublicationGuard(ctx, frame)
			guard.binding, guard.epoch = &p.binding, epoch
			if !guard.Current() {
				gate.wait(sub)
				continue
			}
			unit := &unitValue
			if unit.Random {
				if sender != nil && !sender.Compatible(input, *unit) {
					sender.Close()
					sender = nil
				}
				if sender == nil {
					next, err := open(ctx, input, *unit)
					if err != nil {
						return err
					}
					sender = next
					disconnected = sender.Done()
				}
			}
			// The handshake may have outlived the queue budget or an edit
			// that flushed this same fanout. Never replay its old IDR.
			if !guard.Current() || unit.Random && sub.Expired(frame) {
				gate.wait(sub)
				continue
			}
			if adjusted, send := clock.Adjust(*unit, switched); send {
				err = sender.Send(adjusted, guard)
				if err == nil && adjusted.IsVideo() {
					guard.VideoDelivered(target)
				}
				switched = false
			}
			if errors.Is(err, ErrPublicationSuperseded) {
				// Part of this unit may already have been submitted. Keep the
				// clock forward and restart delivery on a complete keyframe.
				err = nil
				switched = true
				gate.wait(sub)
				continue
			}
			if err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

// DecodableKeyframe requires both the codec headers and a random access
// picture. A keyframe flag or parameter sets alone cannot start a decoder.
func (u AccessUnit) DecodableKeyframe() bool {
	return u.IsVideo() && u.Random && u.validNALUs() && u.hasRandomAccessPicture()
}

func (u AccessUnit) validNALUs() bool {
	if len(u.NALUs) == 0 {
		return false
	}
	remaining := MaxAccessUnitSize
	if len(u.Payload) > remaining {
		return false
	}
	remaining -= len(u.Payload)
	for _, nalu := range u.NALUs {
		startCodeSize := len(annexBStartCode)
		if len(nalu) == 0 || remaining < startCodeSize || len(nalu) > remaining-startCodeSize || u.Codec == CodecH265 && len(nalu) < 2 {
			return false
		}
		size := len(nalu) + startCodeSize
		remaining -= size
	}
	return true
}

func (u AccessUnit) hasRandomAccessPicture() bool {
	var vps, sps, pps bool
	for _, nalu := range u.NALUs {
		if u.Codec == CodecH264 {
			switch nalu[0] & 31 {
			case 5:
				return sps && pps && len(nalu) > 1
			case 7:
				sps = len(nalu) > 1
			case 8:
				pps = len(nalu) > 1
			}
		} else {
			switch nalu[0] >> 1 & 63 {
			case 16, 17, 18, 19, 20, 21:
				return vps && sps && pps && len(nalu) > 2
			case 32:
				vps = len(nalu) > 2
			case 33:
				sps = len(nalu) > 2
			case 34:
				pps = len(nalu) > 2
			}
		}
	}
	return false
}

// PublicationClock maps successive renditions to the same expanded 90 kHz
// timeline. Apply one offset to video, DTS, and audio to preserve B-frame
// ordering and A/V skew. Truncation to the wire clock happens downstream.
type PublicationClock struct {
	started, audioStarted bool
	offset, high, audio   int64
	arrival               time.Time
}

func (c *PublicationClock) Adjust(unit AccessUnit, switched bool) (AccessUnit, bool) {
	if c.started && unit.IsVideo() && unit.Random && (switched || unit.Discontinuity && unit.DTS90k+c.offset <= c.high) {
		gap := int64(1)
		if !c.arrival.IsZero() && !unit.Received.IsZero() {
			gap = max(1, unit.Received.Sub(c.arrival).Milliseconds())
		}
		c.offset = c.high + gap*90 - min(unit.PTS90k, unit.DTS90k)
	}
	unit.PTS90k += c.offset
	unit.DTS90k += c.offset
	if unit.IsAudio() {
		if unit.PTS90k < 0 || c.audioStarted && unit.PTS90k <= c.audio {
			return AccessUnit{}, false
		}
		c.audio, c.audioStarted = unit.PTS90k, true
	}
	c.high = max(c.high, unit.PTS90k, unit.DTS90k)
	c.arrival, c.started = unit.Received, true
	return unit, true
}
