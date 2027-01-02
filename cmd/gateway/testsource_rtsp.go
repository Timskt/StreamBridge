package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/auth"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"

	"streambridge/internal/app"
)

const (
	virtualRTSPPath            = "test/live"
	virtualRTSPUsername        = "streambridge-test"
	virtualRTSPFrameRate       = 10
	virtualRTSPMaxClients      = 4
	virtualRTSPMaxFixtureBytes = 256 << 10
	virtualRTSPMaxFrameBytes   = 8 << 20
)

// virtualSourceFixture is an H.264 Annex-B stream generated from FFmpeg's
// synthetic lavfi testsrc2 pattern with libx264, 320x180 at 10 fps, Baseline
// profile, no B-frames, fixed 1-second GOP and repeated SPS/PPS. It is a small,
// self-contained motion fixture, not a camera recording. No FFmpeg process is
// used at runtime.
//
//go:embed testdata/virtual-source.h264
var virtualSourceFixture []byte

type virtualRTSPSource struct {
	server   *gortsplib.Server
	stream   *gortsplib.ServerStream
	listener net.Listener
	token    string
	media    *description.Media
	frames   [][][]byte
	encoder  *format.H264

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	publishErr error // available after done closes
	mu         sync.Mutex
	sessions   map[*gortsplib.ServerSession]bool // SETUP, true once PLAY is active in a drill
	drill      *virtualRTSPDrill
	requests   []string
	close      sync.Once
}

func startVirtualRTSPSource(listen, token string, faults ...virtualRTSPFault) (*virtualRTSPSource, error) {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return nil, fmt.Errorf("invalid RTSP listen address: %w", err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return nil, errors.New("virtual RTSP source must bind to a loopback IP address")
	}
	if len(token) < 8 || len(token) > 128 {
		return nil, errors.New("virtual RTSP bearer token must be 8-128 characters")
	}
	frames, sps, pps, err := parseVirtualH264Fixture(virtualSourceFixture)
	if err != nil {
		return nil, err
	}
	if len(virtualSourceFixture) > virtualRTSPMaxFixtureBytes {
		return nil, fmt.Errorf("virtual H.264 fixture exceeds %d KiB", virtualRTSPMaxFixtureBytes>>10)
	}
	ctx, cancel := context.WithCancel(context.Background())
	source := &virtualRTSPSource{
		token:    token,
		frames:   frames,
		ctx:      ctx,
		cancel:   cancel,
		done:     make(chan struct{}),
		sessions: make(map[*gortsplib.ServerSession]bool),
	}
	source.encoder = &format.H264{PayloadTyp: 96, PacketizationMode: 1, SPS: sps, PPS: pps}
	source.media = &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{source.encoder}}
	medias := []*description.Media{source.media}
	if !app.Lite && len(faults) > 0 {
		source.drill = newVirtualRTSPDrill(faults)
		medias = append(medias, source.drill.audio)
	}
	source.server = &gortsplib.Server{
		RTSPAddress:    listen,
		Handler:        source,
		AuthMethods:    []auth.Method{auth.MethodBasic, auth.MethodDigestMD5},
		WriteQueueSize: 64,
		ReadTimeout:    5 * time.Second,
		WriteTimeout:   5 * time.Second,
		IdleTimeout:    15 * time.Second,
		Listen: func(network, address string) (net.Listener, error) {
			listener, err := net.Listen(network, address)
			if err == nil {
				source.listener = listener
			}
			return listener, err
		},
	}
	if err := source.server.Start(); err != nil {
		cancel()
		return nil, err
	}
	stream := &gortsplib.ServerStream{
		Server: source.server,
		Desc:   &description.Session{Medias: medias},
	}
	if err := stream.Initialize(); err != nil {
		source.server.Close()
		cancel()
		return nil, err
	}
	source.mu.Lock()
	source.stream = stream
	source.mu.Unlock()
	go func() {
		defer close(source.done)
		source.publishErr = source.publish()
	}()
	return source, nil
}

func (s *virtualRTSPSource) Addr() string {
	if s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

func (s *virtualRTSPSource) Close() {
	s.close.Do(func() {
		s.cancel()
		<-s.done
		if s.stream != nil {
			s.stream.Close()
		}
		if s.server != nil {
			s.server.Close()
		}
	})
}

func (s *virtualRTSPSource) authorized(conn *gortsplib.ServerConn, request *base.Request) bool {
	values := request.Header["Authorization"]
	if len(values) == 1 && strings.TrimSpace(values[0]) == "Bearer "+s.token {
		return true
	}
	return conn.VerifyCredentials(request, virtualRTSPUsername, s.token)
}

func (s *virtualRTSPSource) OnRequest(_ *gortsplib.ServerConn, request *base.Request) {
	s.mu.Lock()
	if len(s.requests) < 32 {
		s.requests = append(s.requests, string(request.Method))
	}
	s.mu.Unlock()
}

func (s *virtualRTSPSource) validPath(path string) bool {
	return strings.Trim(path, "/") == virtualRTSPPath
}

func (s *virtualRTSPSource) authorizationFailure() (*base.Response, error) {
	return &base.Response{StatusCode: base.StatusUnauthorized}, liberrors.ErrServerAuth{}
}

func (s *virtualRTSPSource) OnDescribe(ctx *gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	if !s.authorized(ctx.Conn, ctx.Request) {
		response, err := s.authorizationFailure()
		return response, nil, err
	}
	if !s.validPath(ctx.Path) {
		return &base.Response{StatusCode: base.StatusNotFound}, nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable() {
		return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil, nil
	}
	return &base.Response{StatusCode: base.StatusOK}, s.stream, nil
}

func (s *virtualRTSPSource) OnSetup(ctx *gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	if !s.authorized(ctx.Conn, ctx.Request) {
		response, err := s.authorizationFailure()
		return response, nil, err
	}
	if !s.validPath(ctx.Path) {
		return &base.Response{StatusCode: base.StatusNotFound}, nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable() {
		return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil, nil
	}
	if _, ok := s.sessions[ctx.Session]; !ok {
		if len(s.sessions) >= virtualRTSPMaxClients {
			return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil, nil
		}
		s.sessions[ctx.Session] = false
	}
	return &base.Response{StatusCode: base.StatusOK}, s.stream, nil
}

func (s *virtualRTSPSource) OnPlay(ctx *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	if !s.authorized(ctx.Conn, ctx.Request) {
		return s.authorizationFailure()
	}
	if !s.validPath(ctx.Path) {
		return &base.Response{StatusCode: base.StatusNotFound}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable() {
		return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil
	}
	if _, ok := s.sessions[ctx.Session]; !ok {
		return &base.Response{StatusCode: base.StatusSessionNotFound}, nil
	}
	return &base.Response{StatusCode: base.StatusOK}, nil
}

// Called with mu held. The server starts accepting before stream initialization.
func (s *virtualRTSPSource) unavailable() bool {
	return s.stream == nil || s.drill != nil && s.drill.stats.Offline
}

func (s *virtualRTSPSource) OnSessionClose(ctx *gortsplib.ServerHandlerOnSessionCloseCtx) {
	s.mu.Lock()
	if s.drill != nil && s.sessions[ctx.Session] {
		s.drill.stats.Playing--
	}
	delete(s.sessions, ctx.Session)
	s.mu.Unlock()
}

func (s *virtualRTSPSource) publish() error {
	encoder, err := s.encoder.CreateEncoder()
	if err != nil {
		return err
	}
	if !app.Lite && s.drill != nil {
		return s.publishDrill(encoder)
	}
	ticker := time.NewTicker(time.Second / virtualRTSPFrameRate)
	defer ticker.Stop()
	var pts uint32
	for frame := 0; ; frame++ {
		select {
		case <-s.ctx.Done():
			return nil
		case <-ticker.C:
		}
		pts += 90000 / virtualRTSPFrameRate
		if err := s.writeVideo(encoder, frame%len(s.frames), pts, ""); err != nil {
			return err
		}
	}
}

func (s *virtualRTSPSource) writeVideo(encoder *rtph264.Encoder, frame int, pts uint32, fault string) error {
	packets, err := encoder.Encode(s.frames[frame])
	if err != nil {
		return err
	}
	if !app.Lite {
		switch fault {
		case "video-loss":
			packets = packets[1:]
		case "reorder":
			if len(packets) < 2 {
				return errors.New("virtual RTP reorder needs two packets")
			}
			packets[0], packets[1] = packets[1], packets[0]
		}
	}
	for _, packet := range packets {
		packet.Timestamp = pts
		if err := s.stream.WritePacketRTP(s.media, packet); err != nil {
			return err
		}
	}
	return nil
}

func parseVirtualH264Fixture(data []byte) ([][][]byte, []byte, []byte, error) {
	if len(data) == 0 || len(data) > virtualRTSPMaxFixtureBytes {
		return nil, nil, nil, errors.New("virtual H.264 fixture size is outside the allowed range")
	}
	nalus, err := splitVirtualH264AnnexB(data)
	if err != nil {
		return nil, nil, nil, err
	}
	var frames [][][]byte
	var current [][]byte
	var sps, pps []byte
	hasIDR := false
	for _, nalu := range nalus {
		typ := nalu[0] & 0x1f
		if typ == 9 && len(current) > 0 {
			frames = append(frames, current)
			current = nil
		}
		current = append(current, nalu)
		if typ == 7 && sps == nil {
			sps = append([]byte(nil), nalu...)
		}
		if typ == 8 && pps == nil {
			pps = append([]byte(nil), nalu...)
		}
		if typ == 5 {
			hasIDR = true
		}
		if accessUnitSize(current) > virtualRTSPMaxFrameBytes {
			return nil, nil, nil, errors.New("virtual H.264 access unit exceeds 8 MiB")
		}
	}
	if len(current) > 0 {
		frames = append(frames, current)
	}
	if len(frames) < 2 || sps == nil || pps == nil || !hasIDR {
		return nil, nil, nil, errors.New("virtual H.264 fixture must contain multiple access units, SPS, PPS, and an IDR frame")
	}
	return frames, sps, pps, nil
}

func accessUnitSize(nalus [][]byte) int {
	size := 0
	for _, nalu := range nalus {
		size += len(nalu)
	}
	return size
}

func splitVirtualH264AnnexB(data []byte) ([][]byte, error) {
	var nalus [][]byte
	start := -1
	for index := 0; index < len(data); {
		startCode := virtualH264StartCodeLength(data, index)
		if startCode == 0 {
			index++
			continue
		}
		if start >= 0 {
			end := index
			for end > start && data[end-1] == 0 {
				end--
			}
			if end > start {
				nalus = append(nalus, append([]byte(nil), data[start:end]...))
			}
		}
		start = index + startCode
		index += startCode
	}
	if start < 0 {
		return nil, errors.New("virtual H.264 fixture has no Annex-B start code")
	}
	end := len(data)
	for end > start && data[end-1] == 0 {
		end--
	}
	if end > start {
		nalus = append(nalus, append([]byte(nil), data[start:end]...))
	}
	if len(nalus) == 0 {
		return nil, errors.New("virtual H.264 fixture has no NAL units")
	}
	return nalus, nil
}

func virtualH264StartCodeLength(data []byte, index int) int {
	if index+4 <= len(data) && data[index] == 0 && data[index+1] == 0 && data[index+2] == 0 && data[index+3] == 1 {
		return 4
	}
	if index+3 <= len(data) && data[index] == 0 && data[index+1] == 0 && data[index+2] == 1 {
		return 3
	}
	return 0
}
