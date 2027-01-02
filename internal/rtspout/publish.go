package rtspout

import (
	"context"
	"errors"
	"net/url"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"streambridge/internal/config"
	"streambridge/internal/media"
)

type publisher struct {
	owner  *Server
	config config.RTSPOutput
	input  *media.PublisherInput
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

func newPublisher(owner *Server, route Route) *publisher {
	return &publisher{owner: owner, config: route.Config, input: media.NewLivePublisher(route.Input, "rtsp_publish", route.Config.ID)}
}

func (p *publisher) start() {
	p.mu.Lock()
	ctx, cancel := context.WithCancel(p.owner.ctx)
	done := make(chan struct{})
	p.cancel = cancel
	p.done = done
	p.mu.Unlock()
	go func() {
		defer close(done)
		p.input.Run(ctx, time.Second, p.openSession)
	}()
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

type publishSession struct {
	client       *gortsplib.Client
	stop         func() bool
	disconnected chan struct{}
	params       parameters
	encoder      packetizer
	target       *target
}

func (s *publishSession) Done() <-chan struct{} { return s.disconnected }

func (s *publishSession) Close() {
	s.stop()
	s.client.Close()
	<-s.disconnected
}

func (s *publishSession) Compatible(input *media.Fanout, unit media.AccessUnit) bool {
	// New SPS/PPS/VPS travel in-band with the keyframe. Re-ANNOUNCE only
	// when the next stream changes the negotiated audio or video tracks.
	audio, rate, channels := input.AudioFormat()
	return unit.Codec == s.params.video && audio == s.params.audio &&
		(audio == "" || rate == s.params.rate && channels == s.params.channels)
}

func (s *publishSession) Send(unit media.AccessUnit, guard media.PublicationGuard) error {
	if unit.IsVideo() && unit.Codec != s.params.video {
		return errors.New("RTSP video track changed")
	}
	packets, err := s.encoder.encode(s.params, &unit)
	if err != nil {
		return err
	}
	if err := s.target.write(packets, guard); err != nil {
		if errors.Is(err, media.ErrPublicationSuperseded) {
			return err
		}
		return errors.New("RTSP publisher disconnected")
	}
	return nil
}

func (p *publisher) openSession(ctx context.Context, input *media.Fanout, first media.AccessUnit) (media.UnitSender, error) {
	params, valid := readParameters(input, &first)
	if !valid {
		return nil, errors.New("invalid RTSP publishing tracks")
	}
	address, err := p.publishURL()
	if err != nil {
		return nil, err
	}
	u, err := base.ParseURL(address)
	if err != nil {
		return nil, errors.New("invalid RTSP publisher URL")
	}
	client := &gortsplib.Client{
		Scheme: u.Scheme, Host: u.Host, WriteTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteQueueSize: writeQueueSize,
	}
	desc := params.description()
	session := &publishSession{client: client, params: params, target: newTarget(client, desc.Medias), disconnected: make(chan struct{})}
	if err := session.encoder.init(params); err != nil {
		return nil, err
	}
	if err := client.Start(); err != nil {
		return nil, errors.New("start RTSP publisher failed")
	}
	// Register shutdown before ANNOUNCE so slow connection setup can be
	// cancelled just like an active stream. Wait observes idle disconnects.
	session.stop = context.AfterFunc(ctx, client.Close)
	go func() {
		defer close(session.disconnected)
		_ = client.Wait()
	}()
	if _, err = client.Announce(u, desc); err == nil {
		err = client.SetupAll(u, desc.Medias)
	}
	if err == nil {
		_, err = client.Record()
	}
	if err != nil {
		session.Close()
		return nil, errors.New("RTSP publish connection failed")
	}
	return session, nil
}

func (p *publisher) publishURL() (string, error) {
	u, err := url.Parse(p.config.PublishURL)
	if err != nil {
		return "", errors.New("invalid RTSP publisher URL")
	}
	if p.config.Username != "" {
		u.User = url.UserPassword(p.config.Username, p.config.Password)
	}
	return u.String(), nil
}
