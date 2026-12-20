package gb28181

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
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
	cfg        config.SIPConfig
	ua         *sipgo.UserAgent
	client     *sipgo.Client
	server     *sipgo.Server
	dialogs    *dialogRegistry
	allocator  *PortAllocator
	logger     *slog.Logger
	ctx        context.Context
	ackTimeout time.Duration

	mu             sync.Mutex
	stopping       bool
	requestWG      sync.WaitGroup
	mediaWG        sync.WaitGroup
	targets        []*targetState
	controls       map[string]control.PTZ
	sourceMessages map[string]chan messageJob
	sourceReaders  map[string]func() status.Source
}

type messageJob struct {
	target  *targetState
	cmd     command
	control *deviceControlRequest
}

type targetState struct {
	manager            *Manager
	sourceID           string
	cfg                config.Platform
	fanout             *media.Fanout
	serverHost         string
	serverPort         int
	addressMu          sync.RWMutex
	serverIPs          []net.IP
	observedAddress    netip.AddrPort
	registrationMu     sync.Mutex
	registrationCallID string
	registrationCSeq   uint32
	registration       atomic.Pointer[registrationStatus]
	videoFrames        atomic.Uint64
	lastVideoSent      atomic.Int64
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
		ackTimeout:     5 * time.Second,
		controls:       make(map[string]control.PTZ),
		sourceMessages: make(map[string]chan messageJob),
	}
	server.OnNoRoute(m.wrapRequest(m.onNoRoute))
	server.OnAck(m.wrapRequest(m.onAck))
	server.OnBye(m.wrapRequest(m.onBye))
	server.OnInvite(m.wrapRequest(m.onInvite))
	server.OnMessage(m.wrapRequest(m.onMessage))
	server.OnOptions(m.wrapRequest(m.onOptions))
	return m, nil
}

func (m *Manager) acceptRequest() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopping {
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
		handler(req, tx)
	}
}

func (m *Manager) AddTarget(sourceID string, target config.Platform, fanout *media.Fanout) {
	host, portText, _ := net.SplitHostPort(target.Server)
	port, _ := strconv.Atoi(portText)
	state := &targetState{manager: m, sourceID: sourceID, cfg: target, fanout: fanout, serverHost: host, serverPort: port}
	if ip := net.ParseIP(host); ip != nil {
		state.serverIPs = []net.IP{ip}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sourceMessages == nil {
		m.sourceMessages = make(map[string]chan messageJob)
	}
	m.targets = append(m.targets, state)
	if m.sourceMessages[sourceID] == nil {
		m.sourceMessages[sourceID] = make(chan messageJob, 16)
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

func (m *Manager) Run(ctx context.Context) (result error) {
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
	targets := append([]*targetState(nil), m.targets...)
	queues := make([]chan messageJob, 0, len(m.sourceMessages))
	for _, queue := range m.sourceMessages {
		queues = append(queues, queue)
	}
	m.mu.Unlock()

	ready := make(chan struct{})
	listener := &sipListener{PacketConn: conn, manager: m, ready: ready}
	served := make(chan struct{})
	var serveErr error
	go func() {
		defer close(served)
		serveErr = m.server.ServeUDP(listener)
	}()
	var workers sync.WaitGroup
	select {
	case <-ready:
		for _, target := range targets {
			workers.Go(func() { m.registerLoop(runCtx, target) })
		}
		for _, queue := range queues {
			workers.Go(func() { m.messageWorker(runCtx, queue) })
		}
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
	m.mu.Lock()
	m.stopping = true
	m.mu.Unlock()
	m.requestWG.Wait()
	m.dialogs.stopAll()
	cancel()
	m.mediaWG.Wait()
	workers.Wait()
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
	job := messageJob{target: target, cmd: cmd}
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
	m.mu.Unlock()
	select {
	case queue <- job:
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
			switch job.cmd.CmdType {
			case "Catalog":
				body := catalogXML(job.target.cfg, job.cmd.SN, m.controller(job.target.sourceID) != nil)
				if err := m.sendMessage(ctx, job.target, body); err != nil {
					m.log("send Catalog response failed", "target", job.target.cfg.ID, "error", err)
				}
			case "DeviceControl":
				if job.control != nil {
					m.handleDeviceControl(ctx, job.target, *job.control)
				}
			}
		}
	}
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
func (t *targetState) dialogContactURI(recipient sip.Uri) string {
	t.addressMu.RLock()
	observed := t.observedAddress
	t.addressMu.RUnlock()
	port := recipient.Port
	if port == 0 && strings.EqualFold(recipient.Scheme, "sip") {
		port = sip.DefaultUdpPort
	}
	if observed.IsValid() && recipient.Host == observed.Addr().String() && port == int(observed.Port()) {
		return fmt.Sprintf("sip:%s@%s", t.registrationID(), observed)
	}
	return t.contactURI()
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
