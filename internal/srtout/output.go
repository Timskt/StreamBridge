// Package srtout publishes encoded video as MPEG-TS over SRT.
//go:build !lite && !liteweb

package srtout

import (
	"context"
	"errors"
	"io"
	"net/url"
	"sync"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts/codecs"
	gosrt "github.com/datarhei/gosrt"

	"streambridge/internal/media"
)

const (
	writeTimeout = 5 * time.Second
	initialRetry = 250 * time.Millisecond
	maxRetry     = 15 * time.Second
)

// Output owns one reconnecting SRT publisher. Close waits for its network
// connection and fanout subscription to be released.
type Output struct {
	cancel context.CancelFunc
	done   chan struct{}
	close  sync.Once
}

// Start starts a reconnecting MPEG-TS video publisher. The URL may contain
// gosrt connection options as query parameters. G.711 audio is omitted because
// the MPEG-TS writer used here has no G.711 stream mapping.
func Start(ctx context.Context, input *media.Fanout, address string) (*Output, error) {
	if ctx == nil || input == nil {
		return nil, errors.New("SRT output requires a context and media input")
	}
	if err := ValidateURL(address); err != nil {
		return nil, err
	}
	workerCtx, cancel := context.WithCancel(ctx)
	out := &Output{cancel: cancel, done: make(chan struct{})}
	go out.run(workerCtx, input, address)
	return out, nil
}

// Close stops the publisher and waits for all resources owned by it to close.
func (o *Output) Close() {
	if o == nil {
		return
	}
	o.close.Do(o.cancel)
	<-o.done
}

// ValidateURL checks the SRT scheme, destination and gosrt options without
// including the original URL in any error.
func ValidateURL(address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "srt" || u.Hostname() == "" || u.Port() == "" || u.User != nil {
		return errors.New("invalid SRT output URL")
	}
	config := gosrt.DefaultConfig()
	if _, err := config.UnmarshalURL(address); err != nil {
		return errors.New("invalid SRT output options")
	}
	if err := config.Validate(); err != nil {
		return errors.New("invalid SRT output options")
	}
	return nil
}

func (o *Output) run(ctx context.Context, input *media.Fanout, address string) {
	defer close(o.done)
	delay := initialRetry
	for ctx.Err() == nil {
		started := time.Now()
		err := publishOnce(ctx, input, address)
		if ctx.Err() != nil {
			return
		}
		if err == nil || time.Since(started) >= 30*time.Second {
			delay = initialRetry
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
		delay = min(delay*2, maxRetry)
	}
}

func publishOnce(ctx context.Context, input *media.Fanout, address string) error {
	sub, ok := input.SubscribeUnits(ctx)
	if !ok {
		return errors.New("media output session limit reached")
	}
	defer sub.Stop()

	frames := unitFrames{ctx: ctx, sub: sub, input: input}
	var first media.AccessUnit
	for {
		frame, available := frames.next()
		if !available {
			break
		}
		if frame.Unit != nil && frame.Unit.Random && hasParameterSets(*frame.Unit) {
			first = *frame.Unit
			frame.Release()
			break
		}
		frame.Release()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(first.NALUs) == 0 {
		return errors.New("SRT output stopped before a decodable keyframe")
	}

	config := gosrt.DefaultConfig()
	host, err := config.UnmarshalURL(address)
	if err != nil {
		return errors.New("invalid SRT output options")
	}
	conn, err := gosrt.DialWithContext(ctx, "srt", host, config)
	if err != nil {
		return errors.New("SRT output connection failed")
	}
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer func() {
		stopClose()
		_ = conn.Close()
	}()

	var codec codecs.Codec
	switch first.Codec {
	case media.CodecH264:
		codec = &codecs.H264{}
	case media.CodecH265:
		codec = &codecs.H265{}
	default:
		return errors.New("SRT output requires H.264 or H.265 video")
	}
	writer := &mpegts.Writer{W: connectionWriter{conn: conn}, Tracks: []*mpegts.Track{{Codec: codec}}}
	if err := writer.Initialize(); err != nil {
		return errors.New("initialize MPEG-TS output failed")
	}
	if _, err := writer.WriteTables(); err != nil {
		return errors.New("write MPEG-TS tables failed")
	}
	videoTrack := writer.Tracks[0]
	if err := writeVideo(writer, videoTrack, first); err != nil {
		return errors.New("write MPEG-TS keyframe failed")
	}

	waitKeyframe := false
	for {
		frame, available := frames.next()
		if !available {
			break
		}
		unit := frame.Unit
		if unit == nil || !unit.IsVideo() {
			frame.Release()
			continue
		}
		if frame.Discontinuity || frame.RecoveryRequired {
			waitKeyframe = true
		}
		if waitKeyframe {
			if !unit.Random || !hasParameterSets(*unit) {
				frame.Release()
				continue
			}
			waitKeyframe = false
		}
		if unit.Codec != first.Codec {
			frame.Release()
			return errors.New("SRT video codec changed")
		}
		if err := writeVideo(writer, videoTrack, *unit); err != nil {
			frame.Release()
			return errors.New("write MPEG-TS media failed")
		}
		frame.Release()
	}
	return ctx.Err()
}

// unitFrames mirrors Subscriber.Frames' queue expiry and recovery behavior
// while keeping frame ownership explicit at every caller branch.
type unitFrames struct {
	ctx       context.Context
	sub       media.Subscriber
	input     *media.Fanout
	expired   bool
	requested bool
}

func (r *unitFrames) next() (media.PSFrame, bool) {
	for {
		select {
		case <-r.ctx.Done():
			return media.PSFrame{}, false
		case frame, ok := <-r.sub.C:
			if !ok {
				return media.PSFrame{}, false
			}
			if r.ctx.Err() != nil {
				frame.Release()
				return media.PSFrame{}, false
			}
			if frame.Expired() {
				frame.Release()
				r.expired = true
				continue
			}
			if r.expired {
				frame.Discontinuity = true
				frame.RecoveryRequired = true
				r.expired = false
			}
			if frame.Random {
				r.requested = false
			} else if frame.RecoveryRequired && !r.requested {
				r.input.RequestKeyframe()
				r.requested = true
			}
			return frame, true
		}
	}
}

func writeVideo(writer *mpegts.Writer, track *mpegts.Track, unit media.AccessUnit) error {
	if unit.PTS90k < 0 || unit.DTS90k < 0 || len(unit.NALUs) == 0 {
		return errors.New("invalid video timestamps or access unit")
	}
	for _, nalu := range unit.NALUs {
		if len(nalu) == 0 {
			return errors.New("video access unit contains an empty NAL unit")
		}
	}
	if unit.Codec == media.CodecH264 {
		return writer.WriteH264(track, unit.PTS90k, unit.DTS90k, unit.NALUs)
	}
	return writer.WriteH265(track, unit.PTS90k, unit.DTS90k, unit.NALUs)
}

func hasParameterSets(unit media.AccessUnit) bool {
	if !unit.Random {
		return false
	}
	var h264SPS, h264PPS bool
	var h265VPS, h265SPS, h265PPS bool
	for _, nalu := range unit.NALUs {
		if len(nalu) == 0 {
			continue
		}
		switch unit.Codec {
		case media.CodecH264:
			switch nalu[0] & 0x1f {
			case 7:
				h264SPS = true
			case 8:
				h264PPS = true
			}
		case media.CodecH265:
			switch nalu[0] >> 1 & 0x3f {
			case 32:
				h265VPS = true
			case 33:
				h265SPS = true
			case 34:
				h265PPS = true
			}
		}
	}
	switch unit.Codec {
	case media.CodecH264:
		return h264SPS && h264PPS
	case media.CodecH265:
		return h265VPS && h265SPS && h265PPS
	default:
		return false
	}
}

type connectionWriter struct {
	conn interface {
		io.Writer
		SetWriteDeadline(time.Time) error
	}
}

func (w connectionWriter) Write(data []byte) (int, error) {
	if err := w.conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return 0, err
	}
	written := 0
	for len(data) > 0 {
		n, err := w.conn.Write(data)
		if n < 0 || n > len(data) {
			return written, io.ErrShortWrite
		}
		written += n
		data = data[n:]
		if err != nil {
			return written, err
		}
		if n == 0 {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}
