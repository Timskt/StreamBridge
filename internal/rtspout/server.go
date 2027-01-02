// Package rtspout serves and publishes compressed media without transcoding.
package rtspout

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/auth"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/headers"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	"streambridge/internal/config"
	"streambridge/internal/media"
)

type Route struct {
	Config config.RTSPOutput
	Input  *media.Fanout
}

const writeQueueSize = 8192

type serverSession struct {
	route   *stream
	playing bool
	private *privateReader
}

type Server struct {
	ctx      context.Context
	cancel   context.CancelFunc
	listen   string
	change   sync.Mutex
	mu       sync.Mutex
	server   *gortsplib.Server
	routes   map[string]*stream
	pending  map[*gortsplib.ServerConn]*stream
	sessions map[*gortsplib.ServerSession]*serverSession
	pushes   map[string]*publisher
}

func Start(parent context.Context, listen string, routes []Route) (*Server, error) {
	return StartBeforeCommit(parent, listen, routes, nil)
}

// StartBeforeCommit reserves the listener before calling beforeCommit and
// publishes the routes only after the callback succeeds.
func StartBeforeCommit(parent context.Context, listen string, routes []Route, beforeCommit func() error) (*Server, error) {
	ctx, cancel := context.WithCancel(parent)
	s := &Server{ctx: ctx, cancel: cancel, listen: listen, routes: make(map[string]*stream), pending: make(map[*gortsplib.ServerConn]*stream), sessions: make(map[*gortsplib.ServerSession]*serverSession), pushes: make(map[string]*publisher)}
	if err := s.ReplaceBeforeCommit(routes, beforeCommit); err != nil {
		cancel()
		return nil, err
	}
	context.AfterFunc(ctx, s.Close)
	return s, nil
}

func (s *Server) Replace(routes []Route) error {
	return s.ReplaceBeforeCommit(routes, nil)
}

// ReplaceBeforeCommit calls beforeCommit after listener setup succeeds and
// before modifying any route. The callback runs under the change lock but
// outside the handler lock and must not call Replace or Close on this server.
func (s *Server) ReplaceBeforeCommit(routes []Route, beforeCommit func() error) error {
	outputs := make([]config.RTSPOutput, 0, len(routes))
	requested := make(map[string]Route)
	pushRequested := make(map[string]Route)
	for _, route := range routes {
		if route.Input == nil {
			return errors.New("RTSP output is missing its source")
		}
		outputs = append(outputs, route.Config)
		if route.Config.Path != "" {
			requested[routeKey(route.Config.Path)] = route
		} else {
			pushRequested[route.Config.PublishURL] = route
		}
	}
	if err := config.ValidateRTSP(s.listen, outputs); err != nil {
		return err
	}
	s.change.Lock()
	defer s.change.Unlock()
	if err := s.ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	srv := s.server
	s.mu.Unlock()
	var staged *gortsplib.Server
	if len(requested) > 0 && srv == nil {
		staged = &gortsplib.Server{RTSPAddress: s.listen, Handler: s, AuthMethods: []auth.Method{auth.MethodDigestMD5}, WriteQueueSize: writeQueueSize, ReadTimeout: 10 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
		if err := staged.Start(); err != nil {
			return err
		}
	}
	if beforeCommit != nil {
		if err := beforeCommit(); err != nil {
			if staged != nil {
				staged.Close()
			}
			return err
		}
	}
	s.mu.Lock()
	if staged != nil {
		s.server = staged
	}
	old := s.routes
	oldPushes := s.pushes
	next := make(map[string]*stream, len(requested))
	type routeSwitch struct {
		path  string
		route Route
	}
	var switches []routeSwitch
	for path, route := range requested {
		if current := old[path]; current != nil && sameEndpoint(current.route.Config, route.Config) {
			next[path] = current
			if current.currentInput() != route.Input {
				switches = append(switches, routeSwitch{path: path, route: route})
			}
			continue
		}
		next[path] = newStream(s, path, route)
	}
	var unused *gortsplib.Server
	if len(next) == 0 {
		unused = s.server
	}
	nextPushes := make(map[string]*publisher, len(pushRequested))
	var startPush []*publisher
	var pushSwitches []routeSwitch
	for destination, route := range pushRequested {
		if current := oldPushes[destination]; current != nil && sameEndpoint(current.config, route.Config) {
			nextPushes[destination] = current
			pushSwitches = append(pushSwitches, routeSwitch{path: destination, route: route})
		} else {
			push := newPublisher(s, route)
			nextPushes[destination] = push
			startPush = append(startPush, push)
		}
	}
	s.mu.Unlock()
	for _, change := range pushSwitches {
		nextPushes[change.path].input.ReplaceBinding(change.route.Input, change.route.Config.ID)
	}
	for _, change := range switches {
		if !next[change.path].replaceInput(change.route.Input) {
			// A saturated replacement can be served after a slot frees up.
			// Do not leave the previous stream reachable through this path.
			next[change.path].retire()
			next[change.path] = newStream(s, change.path, change.route)
		}
	}
	s.mu.Lock()
	s.routes = next
	s.pushes = nextPushes
	if unused != nil {
		s.server = nil
	}
	s.mu.Unlock()
	for path, route := range old {
		if next[path] != route {
			route.close()
		}
	}
	for destination, push := range oldPushes {
		if nextPushes[destination] != push {
			push.close()
		}
	}
	for _, push := range startPush {
		push.start()
	}
	if unused != nil {
		unused.Close()
	}
	return nil
}

func sameEndpoint(current, next config.RTSPOutput) bool {
	return current.Path == next.Path && current.PublishURL == next.PublishURL && current.Username == next.Username && current.Password == next.Password
}

func routeKey(path string) string { return "/" + strings.Trim(path, "/") }

func (s *Server) route(path string) *stream {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.routes[routeKey(path)]
}

func authorize(conn *gortsplib.ServerConn, req *base.Request, route *stream) (*base.Response, error) {
	if route == nil {
		return &base.Response{StatusCode: base.StatusNotFound}, nil
	}
	if !conn.VerifyCredentials(req, route.route.Config.Username, route.route.Config.Password) {
		return &base.Response{StatusCode: base.StatusUnauthorized}, liberrors.ErrServerAuth{}
	}
	return nil, nil
}

func (s *Server) OnDescribe(ctx *gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	route := s.route(ctx.Path)
	denied, err := authorize(ctx.Conn, ctx.Request, route)
	if denied != nil {
		return denied, nil, err
	}
	route.addPending(ctx.Conn)
	ready, err := route.ensure()
	if err != nil {
		route.removePending(ctx.Conn)
		return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil, nil
	}
	return &base.Response{StatusCode: base.StatusOK}, ready, nil
}

func (s *Server) OnSetup(ctx *gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	route := s.route(ctx.Path)
	denied, err := authorize(ctx.Conn, ctx.Request, route)
	if denied != nil {
		return denied, nil, err
	}
	ready, err := route.ensure()
	if err != nil {
		return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil, nil
	}
	s.mu.Lock()
	if s.sessions[ctx.Session] == nil {
		pending := s.pending[ctx.Conn]
		delete(s.pending, ctx.Conn)
		if pending != route {
			if pending != nil {
				pending.removePendingCount()
			}
			route.addPendingCount()
		}
		s.sessions[ctx.Session] = &serverSession{route: route}
	}
	s.mu.Unlock()
	return &base.Response{StatusCode: base.StatusOK}, ready, nil
}

func (s *Server) OnPlay(ctx *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	route := s.route(ctx.Path)
	denied, err := authorize(ctx.Conn, ctx.Request, route)
	if denied != nil {
		return denied, err
	}
	s.mu.Lock()
	state := s.sessions[ctx.Session]
	if state == nil || state.route != route {
		s.mu.Unlock()
		return &base.Response{StatusCode: base.StatusNotFound}, nil
	}
	if !state.playing {
		if !route.addViewer(ctx.Session, state) {
			s.mu.Unlock()
			return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil
		}
		state.playing = true
	}
	s.mu.Unlock()
	return &base.Response{StatusCode: base.StatusOK}, nil
}

// gortsplib activates the reader in ServerStream after OnPlay and adds
// RTP-Info to the initial PLAY response. Only then can a broadcast reach it.
func (s *Server) OnResponse(conn *gortsplib.ServerConn, res *base.Response) {
	info := res.Header["RTP-Info"]
	if res.StatusCode != base.StatusOK || len(info) == 0 {
		return
	}
	session := conn.Session()
	s.mu.Lock()
	if state := s.sessions[session]; state != nil && state.playing {
		if state.private != nil {
			state.private.activate()
		} else {
			state.route.activateViewer(session)
		}
	}
	s.mu.Unlock()

	// The library predicts the next shared packet. A joining reader skips
	// packets until a future keyframe, so only the track URLs are known.
	var tracks headers.RTPInfo
	if err := tracks.Unmarshal(info); err == nil {
		for _, track := range tracks {
			track.SequenceNumber, track.Timestamp = nil, nil
		}
		res.Header["RTP-Info"] = tracks.Marshal()
	}
}

func (s *Server) OnStreamWriteError(ctx *gortsplib.ServerHandlerOnStreamWriteErrorCtx) {
	// A full writer queue loses packets even on TCP. Drop this session only.
	ctx.Session.Close()
}

func (s *Server) OnPause(ctx *gortsplib.ServerHandlerOnPauseCtx) (*base.Response, error) {
	route := s.route(ctx.Path)
	denied, err := authorize(ctx.Conn, ctx.Request, route)
	if denied != nil {
		return denied, err
	}
	var stopped <-chan struct{}
	s.mu.Lock()
	if state := s.sessions[ctx.Session]; state != nil && state.route == route && state.playing {
		state.playing = false
		stopped = state.stop(ctx.Session, true)
	}
	s.mu.Unlock()
	if stopped != nil {
		// Release the private slot before the client can send PLAY again.
		<-stopped
	}
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func (state *serverSession) stop(session *gortsplib.ServerSession, paused bool) <-chan struct{} {
	if state.private == nil {
		state.route.removeViewer(session, paused)
		return nil
	}
	if paused {
		state.route.addPendingCount()
	}
	return state.private.stop()
}

func (s *Server) OnSessionClose(ctx *gortsplib.ServerHandlerOnSessionCloseCtx) {
	var stopped <-chan struct{}
	s.mu.Lock()
	state := s.sessions[ctx.Session]
	delete(s.sessions, ctx.Session)
	if state != nil {
		if state.playing {
			stopped = state.stop(ctx.Session, false)
		} else {
			state.route.removePendingCount()
		}
	}
	s.mu.Unlock()
	if stopped != nil {
		<-stopped
	}
}

func (s *Server) OnConnClose(ctx *gortsplib.ServerHandlerOnConnCloseCtx) {
	s.mu.Lock()
	route := s.pending[ctx.Conn]
	delete(s.pending, ctx.Conn)
	if route != nil {
		route.removePendingCount()
	}
	s.mu.Unlock()
}

func (s *Server) Close() {
	s.change.Lock()
	defer s.change.Unlock()
	s.cancel()
	s.mu.Lock()
	srv := s.server
	s.server = nil
	routes := s.routes
	pushes := s.pushes
	s.routes = nil
	s.pending = make(map[*gortsplib.ServerConn]*stream)
	s.sessions = make(map[*gortsplib.ServerSession]*serverSession)
	s.pushes = make(map[string]*publisher)
	s.mu.Unlock()
	if srv != nil {
		srv.Close()
	}
	for _, route := range routes {
		route.close()
	}
	for _, push := range pushes {
		push.close()
	}
}
