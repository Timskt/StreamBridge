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

	gosrt "github.com/datarhei/gosrt"

	"streambridge/internal/media"
)

const (
	writeTimeout = 5 * time.Second
	initialRetry = 250 * time.Millisecond
)

// Output owns one reconnecting SRT publisher. Close waits for its network
// connection and fanout subscription to be released.
type Output struct {
	*media.PublisherInput
	cancel context.CancelFunc
	done   chan struct{}
	close  sync.Once
}

// Start starts a reconnecting MPEG-TS publisher. The URL may contain gosrt
// connection options as query parameters. The source's 8 kHz mono G.711 track,
// when present, is carried as registered private PES data.
func Start(ctx context.Context, input *media.Fanout, address string) (*Output, error) {
	start, err := Prepare(ctx, input, address, "")
	if err != nil {
		return nil, err
	}
	return start(), nil
}

// Prepare validates a publisher without opening a connection or consuming
// media. Call the returned function once when the input graph is committed.
func Prepare(ctx context.Context, input *media.Fanout, address, id string) (func() *Output, error) {
	if ctx == nil || input == nil {
		return nil, errors.New("SRT output requires a context and media input")
	}
	if err := ValidateURL(address); err != nil {
		return nil, err
	}
	return func() *Output {
		workerCtx, cancel := context.WithCancel(ctx)
		out := &Output{PublisherInput: media.NewLivePublisher(input, "srt", id), cancel: cancel, done: make(chan struct{})}
		go func() {
			defer close(out.done)
			out.Run(workerCtx, initialRetry, func(ctx context.Context, source *media.Fanout, first media.AccessUnit) (media.UnitSender, error) {
				return openSession(ctx, source, first, address)
			})
		}()
		return out
	}, nil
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
	if config.PayloadSize < 188 {
		return errors.New("SRT payload capacity must fit one 188-byte MPEG-TS packet")
	}
	return nil
}

type session struct {
	conn   gosrt.Conn
	writer *transportWriter
	output *connectionWriter
}

func srtAudio(input *media.Fanout) media.Codec {
	codec, rate, channels := input.AudioFormat()
	if rate != 8000 || channels != 1 || codec != media.CodecG711A && codec != media.CodecG711U {
		return ""
	}
	return codec
}

func openSession(ctx context.Context, input *media.Fanout, first media.AccessUnit, address string) (*session, error) {
	config := gosrt.DefaultConfig()
	host, err := config.UnmarshalURL(address)
	if err != nil {
		return nil, errors.New("invalid SRT output options")
	}
	// SRT live loss drops complete messages. Keep every message aligned to TS
	// boundaries even when the configured capacity is not a multiple of 188.
	config.PayloadSize = config.PayloadSize / 188 * 188
	conn, err := gosrt.DialWithContext(ctx, "srt", host, config)
	if err != nil {
		return nil, errors.New("SRT output connection failed")
	}
	output := &connectionWriter{conn: conn}
	writer, err := newTransportWriter(output, first.Codec, srtAudio(input))
	if err != nil {
		_ = conn.Close()
		return nil, errors.New("initialize MPEG-TS output failed")
	}
	if err := writer.writeTables(); err != nil {
		_ = conn.Close()
		return nil, errors.New("write MPEG-TS tables failed")
	}
	return &session{conn: conn, writer: writer, output: output}, nil
}

func (s *session) Compatible(input *media.Fanout, unit media.AccessUnit) bool {
	return s.writer.video == unit.Codec && s.writer.audioCodec == srtAudio(input)
}

func (s *session) Send(unit media.AccessUnit, guard media.PublicationGuard) error {
	if !guard.Current() {
		return media.ErrPublicationSuperseded
	}
	s.output.guard = guard
	var err error
	if unit.IsVideo() {
		err = s.writer.writeVideo(unit)
	} else if s.writer.hasAudio && unit.Codec == s.writer.audioCodec {
		err = s.writer.writeAudio(unit)
	}
	s.output.guard = media.PublicationGuard{}
	if errors.Is(err, media.ErrPublicationSuperseded) {
		// Discard an incomplete PES batch and clear bufio's sticky write
		// error. The next usable video unit is a complete random access PES.
		s.writer.output.Reset(s.output)
		return media.ErrPublicationSuperseded
	}
	return err
}

func (s *session) Done() <-chan struct{} { return nil }
func (s *session) Close()                { _ = s.conn.Close() }

type connectionWriter struct {
	conn interface {
		io.Writer
		SetWriteDeadline(time.Time) error
	}
	guard media.PublicationGuard
}

func (w connectionWriter) Write(data []byte) (int, error) {
	if err := w.conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return 0, err
	}
	written := 0
	for len(data) > 0 {
		if !w.guard.Current() {
			return written, media.ErrPublicationSuperseded
		}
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
