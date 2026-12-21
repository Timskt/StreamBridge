package rtspout

import (
	"context"
	"errors"
	"net/url"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"streambridge/internal/media"
)

type publisher struct {
	owner  *Server
	route  Route
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

func newPublisher(owner *Server, route Route) *publisher {
	return &publisher{owner: owner, route: route}
}

func (p *publisher) start() {
	p.mu.Lock()
	ctx, cancel := context.WithCancel(p.owner.ctx)
	done := make(chan struct{})
	p.cancel = cancel
	p.done = done
	p.mu.Unlock()
	go func() { defer close(done); p.run(ctx) }()
}

func (p *publisher) close() {
	p.mu.Lock()
	cancel, done := p.cancel, p.done
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (p *publisher) run(ctx context.Context) {
	delay := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		if err := p.publishOnce(ctx); err == nil || ctx.Err() != nil {
			return
		}
		if time.Since(started) > 30*time.Second {
			delay = time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return
		case <-timer.C:
		}
		delay = min(delay*2, 15*time.Second)
	}
}

func (p *publisher) publishOnce(ctx context.Context) error {
	sub, ok := p.route.Input.SubscribeUnits(ctx)
	if !ok {
		return errors.New("source session limit reached")
	}
	defer sub.Stop()
	var initial *media.AccessUnit
	var params parameters
	for frame := range sub.Frames(ctx) {
		if frame.Unit != nil && frame.Unit.IsVideo() && frame.Unit.Random {
			var valid bool
			params, valid = readParameters(p.route.Input, frame.Unit)
			if valid {
				unit := *frame.Unit
				initial = &unit
				frame.Release()
				break
			}
		}
		frame.Release()
	}
	if initial == nil {
		return ctx.Err()
	}
	address, err := p.publishURL()
	if err != nil {
		return err
	}
	client := &gortsplib.Client{WriteTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second}
	desc := params.description()
	if err := client.StartRecording(address, desc); err != nil {
		client.Close()
		return errors.New("RTSP publish connection failed")
	}
	stop := context.AfterFunc(ctx, client.Close)
	defer func() { stop(); client.Close() }()
	video, audio := mediaTracks(desc)
	encoder := new(packetizer)
	if err := encoder.init(params); err != nil {
		return err
	}
	waitKeyframe := false
	write := func(unit *media.AccessUnit) error {
		packets, err := encoder.encode(params, unit)
		if err != nil {
			return err
		}
		m := video
		if unit.IsAudio() {
			m = audio
		}
		if m == nil {
			return nil
		}
		for _, pkt := range packets.packets {
			if err := client.WritePacketRTPWithNTP(m, pkt, packets.ntp); err != nil {
				return errors.New("RTSP publisher disconnected")
			}
		}
		return nil
	}
	if err := write(initial); err != nil {
		return err
	}
	for frame := range sub.Frames(ctx) {
		if frame.Unit == nil {
			frame.Release()
			continue
		}
		unit := frame.Unit
		if frame.Discontinuity || frame.RecoveryRequired {
			waitKeyframe = true
		}
		if waitKeyframe && !unit.Random {
			frame.Release()
			continue
		}
		if unit.IsVideo() && unit.Random {
			waitKeyframe = false
		}
		if unit.IsVideo() {
			current, valid := readParameters(p.route.Input, unit)
			if valid && !sameParameters(params, current) {
				frame.Release()
				return errors.New("RTSP source format changed")
			}
		}
		err := write(unit)
		frame.Release()
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (p *publisher) publishURL() (string, error) {
	u, err := url.Parse(p.route.Config.PublishURL)
	if err != nil {
		return "", errors.New("invalid RTSP publisher URL")
	}
	if p.route.Config.Username != "" {
		u.User = url.UserPassword(p.route.Config.Username, p.route.Config.Password)
	}
	return u.String(), nil
}

func mediaTracks(desc *description.Session) (*description.Media, *description.Media) {
	var video, audio *description.Media
	for _, m := range desc.Medias {
		if m.Type == description.MediaTypeVideo {
			video = m
		} else {
			audio = m
		}
	}
	return video, audio
}
