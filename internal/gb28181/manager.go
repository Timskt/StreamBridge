package gb28181

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"

	"streambridge/internal/config"
	"streambridge/internal/control"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

type Manager struct {
	cfg              config.SIPConfig
	ua               *sipgo.UserAgent
	client           *sipgo.Client
	server           *sipgo.Server
	dialogs          *dialogRegistry
	playbacks        playbackHistory
	allocator        *PortAllocator
	logger           *slog.Logger
	ctx              context.Context
	ackTimeout       time.Duration
	unmatchedInvites atomic.Uint64
	oversizedInvites atomic.Uint64
	receivedACKs     atomic.Uint64
	scheduleInterval time.Duration

	mu             sync.Mutex
	lifecycle      sync.Mutex
	routes         sync.RWMutex
	workers        sync.WaitGroup
	ready          bool
	scheduleCancel context.CancelFunc
	started        chan struct{}
	stopping       bool
	requestWG      sync.WaitGroup
	mediaWG        sync.WaitGroup
	targets        []*targetState
	controls       map[string]control.PTZ
	sourceMessages map[string]*messageQueue
	sourceReaders  map[string]func() status.Source
}

type messageJob struct {
	ctx         context.Context
	target      *targetState
	cmd         command
	control     *deviceControlRequest
	controller  control.PTZ
	channels    []Channel
	catalogName string
}

type messageQueue struct {
	fanout   *media.Fanout
	messages chan messageJob
	cancel   context.CancelFunc
	done     chan struct{}
}

type targetState struct {
	generation         uint64
	manager            *Manager
	sourceID           string
	cfg                config.Platform
	fanout             *media.Fanout
	channels           []Channel // immutable slice published under routes and mu
	ctx                context.Context
	cancel             context.CancelFunc
	done               chan struct{}
	serverHost         string
	serverPort         int
	addressMu          sync.RWMutex
	serverIPs          []net.IP
	observedAddress    netip.AddrPort
	keepaliveAddress   netip.AddrPort
	registrationMu     sync.Mutex
	registrationCallID string
	registrationCSeq   uint32
	registration       atomic.Pointer[registrationStatus]
	routeStatus        atomic.Pointer[targetRouteStatus]
	playbackPolicy     atomic.Pointer[status.GBPlaybackPolicy]
	invites            atomic.Uint64
	accepted           atomic.Uint64
	rejected           atomic.Uint64
	lastRejection      atomic.Pointer[inviteRejection]
	confirmed          atomic.Uint64
	ackTimeouts        atomic.Uint64
	mediaErrors        atomic.Uint64
	videoFrames        atomic.Uint64
	bytesSent          atomic.Uint64
	lastPTS            atomic.Uint32
	lastVideoSent      status.Instant
	active             atomic.Bool
	disabled           atomic.Bool
	workerStarted      bool
	scheduleMatcher    *config.ScheduleMatcher
	scheduleErr        error
}

func NewManager(cfg config.SIPConfig, logger *slog.Logger) (*Manager, error) {
	advertised := cfg.AdvertisedIP
	if advertised == "" {
		host, _, err := net.SplitHostPort(cfg.ListenAddress)
		if err == nil && net.ParseIP(host) != nil && net.ParseIP(host).To4() != nil && host != "0.0.0.0" {
			advertised = host
		} else {
			advertised = "127.0.0.1"
		}
	}
	_, listenPortText, err := net.SplitHostPort(cfg.ListenAddress)
	if err != nil {
		return nil, fmt.Errorf("parse SIP listen address: %w", err)
	}
	listenPort, err := strconv.Atoi(listenPortText)
	if err != nil {
		return nil, fmt.Errorf("parse SIP listen port: %w", err)
	}
	ua, err := sipgo.NewUA(
		sipgo.WithUserAgent("StreamBridge"),
		sipgo.WithUserAgentHostname(advertised),
	)
	if err != nil {
		return nil, err
	}
	client, err := sipgo.NewClient(ua, sipgo.WithClientHostname(advertised), sipgo.WithClientPort(listenPort), sipgo.WithClientNAT())
	if err != nil {
		_ = ua.Close()
		return nil, err
	}
	server, err := sipgo.NewServer(ua)
	if err != nil {
		_ = ua.Close()
		return nil, err
	}
	m := &Manager{
		cfg: cfg, ua: ua, client: client, server: server, dialogs: newDialogRegistry(),
		allocator: NewPortAllocator(cfg.RTPPortMin, cfg.RTPPortMax), logger: logger,
		ackTimeout:       5 * time.Second,
		scheduleInterval: 15 * time.Second,
		started:          make(chan struct{}),
		controls:         make(map[string]control.PTZ),
		sourceMessages:   make(map[string]*messageQueue),
	}
	server.OnNoRoute(m.wrapRequest(m.onNoRoute))
	server.OnAck(m.wrapRequest(m.onAck))
	server.OnBye(m.wrapRequest(m.onBye))
	server.OnInvite(m.wrapRequest(m.onInvite))
	server.OnMessage(m.wrapRequest(m.onMessage))
	server.OnOptions(m.wrapRequest(m.onOptions))
	return m, nil
}

// NewLocalManager supplies status and the reload barrier for gateways with
// no GB routes. Such configurations require no SIP address, UA or socket.
func NewLocalManager(logger *slog.Logger) *Manager {
	return &Manager{logger: logger, dialogs: newDialogRegistry(), started: make(chan struct{}),
		controls: make(map[string]control.PTZ), sourceMessages: make(map[string]*messageQueue)}
}

func (m *Manager) acceptRequest() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.ready || m.stopping {
		return false
	}
	m.requestWG.Add(1)
	return true
}

func (m *Manager) wrapRequest(handler sipgo.RequestHandler) sipgo.RequestHandler {
	return func(req *sip.Request, tx sip.ServerTransaction) {
		if !m.acceptRequest() {
			return
		}
		defer m.requestWG.Done()
		m.routes.RLock()
		defer m.routes.RUnlock()
		handler(req, tx)
	}
}

func (m *Manager) newTarget(sourceID string, target config.Platform, fanout *media.Fanout) *targetState {
	target.MediaIPs = append([]string(nil), target.MediaIPs...)
	target.VirtualChannels = slices.Clone(target.VirtualChannels)
	if target.Schedule != nil {
		schedule := *target.Schedule
		schedule.Days = slices.Clone(schedule.Days)
		schedule.IncludeDates = slices.Clone(schedule.IncludeDates)
		schedule.ExcludeDates = slices.Clone(schedule.ExcludeDates)
		target.Schedule = &schedule
	}
	host, portText, _ := net.SplitHostPort(target.Server)
	port, _ := strconv.Atoi(portText)
	state := &targetState{manager: m, sourceID: sourceID, cfg: target, fanout: fanout, serverHost: host, serverPort: port}
	state.disabled.Store(target.Disabled)
	state.routeStatus.Store(&targetRouteStatus{name: target.Name, filter: target.Filter, virtualChannels: target.VirtualChannels})
	state.playbackPolicy.Store(newPlaybackPolicy(target.PlaybackPaused, ""))
	state.generation = status.NewGeneration()
	if ip := net.ParseIP(host); ip != nil {
		state.serverIPs = []net.IP{ip}
	}
	if target.Schedule != nil {
		state.scheduleMatcher, state.scheduleErr = config.CompileSchedule(*target.Schedule)
	}
	active, err := state.scheduleActiveAt(time.Now())
	state.active.Store(err == nil && active)
	return state
}

func (m *Manager) AddTarget(sourceID string, target config.Platform, fanout *media.Fanout) {
	state := m.newTarget(sourceID, target, fanout)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sourceMessages == nil {
		m.sourceMessages = make(map[string]*messageQueue)
	}
	m.targets = append(m.targets, state)
	if !target.Disabled && m.sourceMessages[sourceID] == nil {
		m.sourceMessages[sourceID] = newMessageQueue(fanout)
	}
}

func (m *Manager) AddControl(sourceID string, controller control.PTZ) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.controls[sourceID] = controller
}

func (m *Manager) controller(sourceID string) control.PTZ {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.controls[sourceID]
}

func (m *Manager) Started() <-chan struct{} { return m.started }

// CloseBeforeRun releases the SIP user agent if configuration failed before
// ownership of the manager and its bindings passed to Run.
func (m *Manager) CloseBeforeRun() error {
	if m.ua == nil {
		return nil
	}
	return m.ua.Close()
}

func (m *Manager) Run(ctx context.Context) (result error) {
	if m.ua == nil {
		m.lifecycle.Lock()
		m.mu.Lock()
		m.ctx = ctx
		m.ready = true
		m.mu.Unlock()
		close(m.started)
		m.lifecycle.Unlock()
		<-ctx.Done()
		m.lifecycle.Lock()
		m.mu.Lock()
		m.ready = false
		m.mu.Unlock()
		m.lifecycle.Unlock()
		m.workers.Wait()
		return m.closeControls()
	}
	defer func() {
		result = errors.Join(result, m.ua.Close(), m.closeControls())
	}()
	if ctx.Err() != nil {
		return nil
	}
	var lc net.ListenConfig
	conn, err := lc.ListenPacket(ctx, "udp", m.cfg.ListenAddress)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("listen SIP UDP: %w", err)
	}
	// Send REGISTER and MESSAGE on the bound socket, including behind NAT
	// where the advertised Via host differs from the local bind address.
	if err := sipgo.WithClientConnectionAddr(conn.LocalAddr().String())(m.client); err != nil {
		return errors.Join(err, conn.Close())
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	m.mu.Lock()
	m.ctx = runCtx
	m.mu.Unlock()

	ready := make(chan struct{})
	listener := &sipListener{PacketConn: conn, manager: m, ready: ready}
	served := make(chan struct{})
	var serveErr error
	go func() {
		defer close(served)
		serveErr = m.server.ServeUDP(listener)
	}()
	select {
	case <-ready:
		m.lifecycle.Lock()
		m.routes.Lock()
		for _, target := range m.targets {
			active, scheduleErr := target.scheduleActiveAt(time.Now())
			if scheduleErr != nil {
				m.log("GB target schedule is invalid", "target", target.cfg.ID, "error", scheduleErr)
				active = false
			}
			target.active.Store(active)
			if active {
				m.startTarget(target)
			}
		}
		for _, queue := range m.sourceMessages {
			m.startQueue(queue)
		}
		m.ensureScheduleLoopLocked()
		m.mu.Lock()
		m.ready = true
		m.mu.Unlock()
		m.routes.Unlock()
		close(m.started)
		m.lifecycle.Unlock()
	case <-served:
	}
	select {
	case <-ctx.Done():
	case <-served:
		if serveErr == nil {
			result = fmt.Errorf("SIP UDP listener stopped unexpectedly")
		}
	}
	// sipgo dispatches in goroutines. Close admission under the same lock as
	// Add, and leave the socket usable for responses while handlers drain.
	m.lifecycle.Lock()
	m.mu.Lock()
	m.ready = false
	m.stopping = true
	m.mu.Unlock()
	m.lifecycle.Unlock()
	m.requestWG.Wait()
	m.dialogs.stopAll()
	cancel()
	m.mediaWG.Wait()
	m.workers.Wait()
	closeErr := conn.Close()
	<-served
	return errors.Join(result, serveErr, closeErr)
}

func (m *Manager) onMessage(req *sip.Request, tx sip.ServerTransaction) {
	if req.From() == nil || req.From().Address.User == "" || req.To() == nil || req.CallID() == nil || req.CSeq() == nil || req.CSeq().MethodName != sip.MESSAGE {
		m.respond(tx, sip.NewResponseFromRequest(req, 400, "Incomplete MESSAGE identity", nil))
		return
	}
	if !sipRequestAllowed(req) {
		m.respond(tx, sip.NewResponseFromRequest(req, 413, "Request Entity Too Large", nil))
		return
	}
	cmd, err := parseCommand(req.Body())
	if err != nil {
		m.respond(tx, sip.NewResponseFromRequest(req, 400, "Bad MANSCDP XML", nil))
		return
	}
	target := m.findTarget(req, cmd.DeviceID)
	if target == nil {
		m.respond(tx, sip.NewResponseFromRequest(req, 403, "Unknown or untrusted GB target", nil))
		return
	}
	if cmd.CmdType != "Catalog" && cmd.CmdType != "DeviceControl" {
		if cmd.XMLName.Local == "Control" {
			m.respond(tx, sip.NewResponseFromRequest(req, 400, "Unsupported Control", nil))
			return
		}
		m.respond(tx, sip.NewResponseFromRequest(req, 200, "OK", nil))
		return
	}
	// A job belongs to the registration window that received it. A later
	// window must never execute a delayed motion from an expired window.
	channelID, ok := target.requestChannel(req)
	if !ok {
		m.respond(tx, sip.NewResponseFromRequest(req, 403, "Conflicting channel identities", nil))
		return
	}
	job := messageJob{ctx: target.ctx, target: target, cmd: cmd, channels: target.channels}
	if cmd.CmdType == "Catalog" {
		job.catalogName = target.routeStatus.Load().name
	}
	if cmd.CmdType == "DeviceControl" {
		deviceControl, err := parseDeviceControl(req.Body())
		if err != nil {
			m.respond(tx, sip.NewResponseFromRequest(req, 400, "Bad DeviceControl", nil))
			return
		}
		job.control = &deviceControl
	}
	m.mu.Lock()
	queue := m.sourceMessages[target.sourceID]
	job.controller = m.controls[target.sourceID]
	if job.control != nil && (channelID != "" || channelFanout(job.channels, cmd.DeviceID) != nil) {
		job.controller = nil
	}
	m.mu.Unlock()
	if queue == nil {
		m.respond(tx, sip.NewResponseFromRequest(req, 503, "Gateway Busy", nil))
		return
	}
	select {
	case queue.messages <- job:
		m.respond(tx, sip.NewResponseFromRequest(req, 200, "OK", nil))
	default:
		m.respond(tx, sip.NewResponseFromRequest(req, 503, "Gateway Busy", nil))
	}
}

func (m *Manager) messageWorker(ctx context.Context, messages <-chan messageJob) {
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-messages:
			if ctx.Err() != nil {
				return
			}
			if job.ctx.Err() != nil {
				continue
			}
			m.runMessageJob(ctx, job)
		}
	}
}

func (m *Manager) runMessageJob(queue context.Context, job messageJob) {
	ctx, cancel := context.WithCancel(job.ctx)
	stop := context.AfterFunc(queue, cancel)
	defer stop()
	defer cancel()
	switch job.cmd.CmdType {
	case "Catalog":
		if err := m.sendCatalog(ctx, job); err != nil && ctx.Err() == nil {
			m.log("send Catalog response failed", "target", job.target.cfg.ID, "error", err)
		}
	case "DeviceControl":
		if job.control != nil && queue.Err() == nil && ctx.Err() == nil {
			m.handleDeviceControl(ctx, job.target, job.controller, *job.control, job.channels...)
		}
	}
}

// Each page has the query's SN and the total channel count. The UDP budget
// includes SIP headers, which can grow on Digest retry. Only sipgo's local
// pre-write size rejection can safely shrink and retry an unaccepted page.
func (m *Manager) sendCatalog(ctx context.Context, job messageJob) error {
	cfg := job.target.cfg
	cfg.Name = job.catalogName
	if len(job.channels) == 0 {
		return m.sendMessage(ctx, job.target, catalogXML(cfg, job.cmd.SN, job.controller != nil))
	}
	// Keep the same overall deadline as a single MESSAGE, even for 32 views.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	total := 1 + len(job.channels)
	limit := 4 // typical UDP datagrams fit one to four XML items
	for first := 0; first < total; {
		count := min(limit, total-first)
		body := catalogPageXML(cfg, job.cmd.SN, job.controller != nil, job.channels, first, count)
		err := m.sendMessage(ctx, job.target, body)
		if errors.Is(err, sip.ErrUDPMTUCongestion) && count > 1 {
			limit = count - 1
			continue
		}
		if err != nil {
			return fmt.Errorf("Catalog item %d of %d: %w", first+1, total, err)
		}
		first += count
	}
	return nil
}

func (m *Manager) onOptions(req *sip.Request, tx sip.ServerTransaction) {
	if m.findTarget(req, "") == nil {
		m.respond(tx, sip.NewResponseFromRequest(req, 403, "Unknown or untrusted GB target", nil))
		return
	}
	m.respond(tx, sip.NewResponseFromRequest(req, 200, "OK", nil))
}

func sipRequestAllowed(req *sip.Request) bool {
	const maxSignalingBody = 256 * 1024
	return len(req.Body()) <= maxSignalingBody
}

func (m *Manager) onNoRoute(req *sip.Request, tx sip.ServerTransaction) {
	m.respond(tx, sip.NewResponseFromRequest(req, 404, "Not Found", nil))
}

func (m *Manager) respond(tx sip.ServerTransaction, res *sip.Response) {
	if err := tx.Respond(res); err != nil {
		m.log("SIP response failed", "status", res.StatusCode, "error", err)
	}
}

func (m *Manager) closeControls() error {
	m.mu.Lock()
	controls := m.controls
	m.controls = nil
	m.mu.Unlock()
	var result error
	for sourceID, controller := range controls {
		if err := controller.Close(); err != nil {
			result = errors.Join(result, fmt.Errorf("close camera control for %q: %w", sourceID, err))
		}
	}
	return result
}

func (m *Manager) advertisedIP() string {
	if m.cfg.AdvertisedIP != "" {
		return m.cfg.AdvertisedIP
	}
	host, _, err := net.SplitHostPort(m.cfg.ListenAddress)
	if err == nil && host != "" && host != "0.0.0.0" && host != "::" {
		return host
	}
	return "127.0.0.1"
}

func (t *targetState) recipient() (sip.Uri, error) {
	host, port, err := net.SplitHostPort(t.cfg.Server)
	if err != nil {
		return sip.Uri{}, fmt.Errorf("invalid SIP server %q: %w", t.cfg.Server, err)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil {
		return sip.Uri{}, fmt.Errorf("invalid SIP server port: %w", err)
	}
	return sip.Uri{Scheme: "sip", User: t.cfg.ServerID, Host: host, Port: portNumber}, nil
}

func (t *targetState) contactURI() string {
	port := "5060"
	if _, configuredPort, err := net.SplitHostPort(t.manager.cfg.ListenAddress); err == nil {
		port = configuredPort
	}
	return fmt.Sprintf("sip:%s@%s:%s", t.registrationID(), t.manager.advertisedIP(), port)
}

// When the registrar routes an INVITE to the binding it observed through
// NAT, return that same endpoint for in-dialog ACK and BYE requests.
func (t *targetState) dialogContact(recipient sip.Uri) (uri, mode string) {
	t.addressMu.RLock()
	registered, recent := t.observedAddress, t.keepaliveAddress
	t.addressMu.RUnlock()
	port := recipient.Port
	if port == 0 && strings.EqualFold(recipient.Scheme, "sip") {
		port = sip.DefaultUdpPort
	}
	matches := func(addr netip.AddrPort) bool {
		return addr.IsValid() && port == int(addr.Port()) && recipient.Host == addr.Addr().String()
	}
	if matches(registered) {
		return fmt.Sprintf("sip:%s@%s", t.registrationID(), registered), "register"
	}
	if matches(recent) {
		return fmt.Sprintf("sip:%s@%s", t.registrationID(), recent), "keepalive"
	}
	return t.contactURI(), "configured"
}

// sipgo preserves parameter spelling. SIP parameter names are insensitive
// to case, while values such as dialog tags must match exactly.
func headerParam(params sip.HeaderParams, name string) (string, bool) {
	for _, param := range params {
		if strings.EqualFold(param.K, name) {
			return param.V, true
		}
	}
	return "", false
}

func headerValue(msg interface{ GetHeader(string) sip.Header }, name string) string {
	header := msg.GetHeader(name)
	if header == nil {
		return ""
	}
	return strings.TrimSpace(header.Value())
}

func (m *Manager) log(message string, args ...any) {
	if m.logger != nil {
		m.logger.Info(message, args...)
	}
}
