package editor

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/quality"
	"streambridge/internal/status"
)

//go:embed web/*.html web/*.js web/*.css
var pages embed.FS

type Server struct {
	path               string
	code               string
	readOnlyCode       string
	accounts           []monitorAccount
	listener           net.Listener
	secure             bool
	authLimiter        *loginLimiter
	loginBrand         loginBrandCache
	mu                 sync.Mutex
	snapshot           func() status.Snapshot
	gateway            *app.Gateway
	snapshotMu         sync.Mutex
	previewSlots       previewSlots
	replayMu           sync.Mutex
	configImportMu     sync.Mutex
	saveMu             sync.Mutex
	historyMu          sync.RWMutex
	history            []configRevision
	variableMu         sync.Mutex
	variableMutationMu sync.Mutex
	variableStore      *automation.Variables
	variablePersist    bool
	variableRoot       context.Context
	variableWatch      map[string]variableOverlayDeadline
	variableWake       chan struct{}
	variableStop       context.CancelFunc
	variableDone       chan struct{}
	workflowMu         sync.Mutex
	workflow           *automation.Workflow
	workflowInput      workflowInputStats
	workflowGraphs     *workflowGraphState
	workflowSimulateMu sync.Mutex
	workflowSchedule   workflowScheduler
}

func Listen(path string, port int) (*Server, error) {
	return ListenWithCode(path, port, "sbw-"+rand.Text())
}

func ListenWithCode(path string, port int, code string) (*Server, error) {
	return ListenWithCodeAt(path, net.JoinHostPort("127.0.0.1", fmt.Sprint(port)), code)
}

// ListenWithAddress binds the editor to an explicit IPv4 address and creates
// an independent random login code. Use the loopback default for local work.
func ListenWithAddress(path, address string) (*Server, error) {
	return ListenWithCodeAt(path, address, "sbw-"+rand.Text())
}

// ListenWithReadOnlyCodeAt creates a normal random editor login and an
// independent read-only login for an explicit IPv4 listener.
func ListenWithReadOnlyCodeAt(path, address, readOnlyCode string) (*Server, error) {
	return ListenWithCodesAt(path, address, "sbw-"+rand.Text(), readOnlyCode)
}

// ListenWithCodeAt binds the editor to an explicit IPv4 address and port.
func ListenWithCodeAt(path, address, code string) (*Server, error) {
	return ListenWithCodesAt(path, address, code, "")
}

// ListenWithCodesAt adds an optional independent code for read-only monitoring.
// The default constructor continues to create the normal single-editor server.
func ListenWithCodesAt(path, address, editCode, readOnlyCode string) (*Server, error) {
	if !validLoginCode(editCode) || readOnlyCode != "" && !validLoginCode(readOnlyCode) {
		return nil, errors.New("editor login requires 8-128 printable ASCII characters without whitespace")
	}
	if readOnlyCode != "" && subtle.ConstantTimeCompare([]byte(editCode), []byte(readOnlyCode)) == 1 {
		return nil, errors.New("read-only and editor login codes must be different")
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil || net.ParseIP(host) == nil {
		return nil, errors.New("web listen address must contain an IPv4 or IPv6 literal")
	}
	if net.ParseIP(host).To4() == nil {
		return nil, errors.New("web listener supports IPv4 addresses")
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort(host, port))
	if err != nil {
		return nil, fmt.Errorf("listen for editor: %w", err)
	}
	server := &Server{path: path, code: editCode, readOnlyCode: readOnlyCode, listener: listener, authLimiter: newLoginLimiter(), variablePersist: variablePersistenceEnabled()}
	if err := server.loadHistory(); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return server, nil
}

func validLoginCode(code string) bool {
	return len(code) >= 8 && len(code) <= 128 && strings.IndexFunc(code, func(r rune) bool { return r < '!' || r > '~' }) < 0
}

func (s *Server) Address() string {
	address := s.listener.Addr().(*net.TCPAddr)
	scheme := "http"
	if s.secure {
		scheme = "https"
	}
	if address.IP.IsUnspecified() {
		if hosts := localIPv4Addresses(); len(hosts) != 0 {
			return scheme + "://" + net.JoinHostPort(hosts[0], fmt.Sprint(address.Port))
		}
		return scheme + "://" + net.JoinHostPort("127.0.0.1", fmt.Sprint(address.Port))
	}
	return scheme + "://" + address.String()
}

// Addresses lists the IPv4 URLs of an explicit or wildcard binding.
func (s *Server) Addresses() []string {
	address := s.listener.Addr().(*net.TCPAddr)
	scheme := "http"
	if s.secure {
		scheme = "https"
	}
	if !address.IP.IsUnspecified() {
		return []string{scheme + "://" + address.String()}
	}
	hosts := localIPv4Addresses()
	if len(hosts) == 0 {
		return []string{s.Address()}
	}
	urls := make([]string, 0, len(hosts))
	for _, host := range hosts {
		urls = append(urls, scheme+"://"+net.JoinHostPort(host, fmt.Sprint(address.Port)))
	}
	return urls
}

func localIPv4Addresses() []string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	addresses := make(map[string]struct{})
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		items, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, item := range items {
			ip, _, err := net.ParseCIDR(item.String())
			if err == nil && ip.To4() != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() && ip.IsGlobalUnicast() {
				addresses[ip.String()] = struct{}{}
			}
		}
	}
	result := make([]string, 0, len(addresses))
	for address := range addresses {
		result = append(result, address)
	}
	slices.Sort(result)
	return result
}

func (s *Server) allowedHost(hostPort string) bool {
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil || port != fmt.Sprint(s.listener.Addr().(*net.TCPAddr).Port) {
		return false
	}
	ip := net.ParseIP(host)
	listenerIP := s.listener.Addr().(*net.TCPAddr).IP
	if ip == nil {
		return strings.EqualFold(host, "localhost") && listenerIP.IsUnspecified()
	}
	if !listenerIP.IsUnspecified() {
		return listenerIP.Equal(ip)
	}
	if ip.IsLoopback() {
		return true
	}
	for _, address := range localIPv4Addresses() {
		if ip.Equal(net.ParseIP(address)) {
			return true
		}
	}
	return false
}

func sameOrigin(r *http.Request) bool {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return r.Header.Get("Origin") == scheme+"://"+r.Host
}
func (s *Server) Code() string { return s.code }

// SetSecureScheme updates the URL scheme shown before RunTLS starts. It is
// intended for command-line setup, before the server is serving requests.
func (s *Server) SetSecureScheme(secure bool) { s.secure = secure }

func (s *Server) Close() error { return s.listener.Close() }

func (s *Server) Run(ctx context.Context, gateway *app.Gateway) error {
	return s.run(ctx, gateway, "", "")
}

// RunTLS serves the same authenticated editor over HTTPS using an operator
// supplied certificate and private key. The HTTP listener is retained as the
// default so LAN deployments can use the lightweight MJPEG fallback.
func (s *Server) RunTLS(ctx context.Context, gateway *app.Gateway, certFile, keyFile string) error {
	if certFile == "" || keyFile == "" {
		return errors.New("HTTPS requires both certificate and private key files")
	}
	s.secure = true
	return s.run(ctx, gateway, certFile, keyFile)
}

func (s *Server) run(ctx context.Context, gateway *app.Gateway, certFile, keyFile string) error {
	s.gateway = gateway
	s.variableMu.Lock()
	s.variableRoot = ctx
	s.variableMu.Unlock()
	defer s.stopVariableOverlayWatcher()
	if gateway != nil {
		s.snapshot = gateway.Monitor.Current
		if !app.Lite {
			s.syncVariableOverlays()
		}
	}
	s.startWorkflowScheduler(ctx)
	defer s.stopWorkflowScheduler()
	if gateway != nil && !app.Lite {
		unbindMQTT := gateway.BindMQTTWorkflow(s.mqttWorkflowInput)
		defer unbindMQTT()
	}
	server := &http.Server{
		BaseContext: func(net.Listener) context.Context { return ctx },
		// Asset import and range reads set their own deadlines. Retain the
		// short request-read timeout for ordinary API bodies, while leaving
		// response writes to bounded handlers so slow preview clients do not
		// inherit a single global deadline.
		Handler: s, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 8 * time.Second,
		IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192,
	}
	done := make(chan error, 1)
	go func() {
		if certFile != "" {
			done <- server.ServeTLS(s.listener, certFile, keyFile)
			return
		}
		done <- server.Serve(s.listener)
	}()
	updates := gateway.WatchUpdates()
	for {
		select {
		case <-updates:
			s.syncVariableOverlays()
		case err := <-done:
			return err
		case <-ctx.Done():
			shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := server.Shutdown(shutdown); err != nil {
				return errors.Join(err, server.Close())
			}
			if err := <-done; !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		}
	}
}

func (s *Server) stopVariableOverlayWatcher() {
	s.variableMu.Lock()
	stop := s.variableStop
	done := s.variableDone
	s.variableStop = nil
	s.variableDone = nil
	s.variableRoot = nil
	s.variableWatch = nil
	s.variableWake = nil
	s.variableMu.Unlock()
	if stop != nil {
		stop()
	}
	if done != nil {
		<-done
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src blob:; media-src blob:; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	if s.secure {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	}
	// Also check Host to exclude DNS rebinding to this loopback listener.
	origin := r.Header.Get("Origin")
	site := r.Header.Get("Sec-Fetch-Site")
	if !s.allowedHost(r.Host) || (origin != "" && !sameOrigin(r)) || (site != "" && site != "same-origin" && site != "none") {
		fail(w, 403, "请从终端显示的本机地址访问")
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		s.page(w, r)
		return
	}
	source := loginSource(r.RemoteAddr)
	if s.authLimiter != nil {
		if remaining := s.authLimiter.remaining(source); remaining > 0 {
			writeLoginRateLimit(w, remaining)
			return
		}
	}
	authorization := []byte(r.Header.Get("Authorization"))
	editAuthorized := subtle.ConstantTimeCompare(authorization, []byte("Bearer "+s.code)) == 1
	readOnlyAuthorized := s.readOnlyCode != "" && subtle.ConstantTimeCompare(authorization, []byte("Bearer "+s.readOnlyCode)) == 1
	if !editAuthorized && !readOnlyAuthorized {
		if account := s.monitorAccount(authorization); account != nil {
			if s.authLimiter != nil {
				s.authLimiter.success(source)
			}
			s.serveAccount(w, r, account)
			return
		}
		if s.authLimiter != nil {
			if remaining := s.authLimiter.fail(source); remaining > 0 {
				writeLoginRateLimit(w, remaining)
				return
			}
		}
		fail(w, 401, "编辑码无效")
		return
	}
	if r.URL.Path == "/api/preview/rate" {
		s.previewSlots.reduceRate(w, r)
		return
	}
	if readOnlyAuthorized {
		if r.Method != http.MethodGet || !readOnlyAPIPath(r.URL.Path) {
			fail(w, http.StatusForbidden, "只读账号不能修改配置或执行业务操作")
			return
		}
		w.Header().Set("X-StreamBridge-Role", "read_only")
	} else {
		w.Header().Set("X-StreamBridge-Role", "editor")
	}
	if s.authLimiter != nil {
		s.authLimiter.success(source)
	}
	if r.URL.Path == "/api/status" && r.Method == http.MethodGet {
		var live status.Snapshot
		if s.snapshot != nil {
			live = s.snapshot()
		}
		if s.gateway == nil {
			respond(w, http.StatusOK, map[string]any{
				"running": live.Running, "uptime_seconds": live.UptimeSeconds, "health_score": live.HealthScore, "sources": live.Sources,
				"filter_enabled": !app.LiteWeb, "onvif_enabled": !app.LiteWeb,
				"recording_enabled": !app.Lite, "variables_enabled": !app.Lite,
			})
			return
		}
		var findings map[string][]quality.Finding
		for _, source := range live.Sources {
			items := quality.Analyze(source)
			if len(items) == 0 {
				continue
			}
			if findings == nil {
				findings = make(map[string][]quality.Finding)
			}
			findings[source.ID] = items
		}
		respond(w, 200, map[string]any{
			"running": live.Running, "uptime_seconds": live.UptimeSeconds, "health_score": live.HealthScore,
			"alerts": live.Alerts, "sources": live.Sources, "quality": findings,
			"playbacks":         live.Playbacks,
			"received_acks":     live.ReceivedACKs,
			"unmatched_invites": live.UnmatchedInvites, "oversized_invites": live.OversizedInvites,
			"recordings": s.gateway.RecordingStatus(), "webhook": s.gateway.WebhookStatus(), "webhooks": s.gateway.WebhookStatuses(),
			"webhook_enabled": s.gateway.WebhookEnabled(), "filter_limit": s.gateway.FilterLimitStatus(),
			"preview_decoders": s.previewSlots.snapshot(),
			"processing":       s.gateway.ProcessingStatus(),
			"resources":        s.gateway.ResourceStatus(), "filter_enabled": !app.LiteWeb,
			"onvif_enabled": !app.LiteWeb, "recording_enabled": !app.Lite, "variables_enabled": !app.Lite,
			"workflow_input": s.workflowInput.snapshot().json(),
		})
		return
	}
	if r.URL.Path == "/api/virtual-channels" && r.Method == http.MethodGet {
		var live status.Snapshot
		if s.snapshot != nil {
			live = s.snapshot()
		}
		type sourceCatalog struct {
			Source       string                  `json:"source"`
			Channels     []status.VirtualChannel `json:"channels"`
			Capabilities map[string]bool         `json:"capabilities"`
		}
		catalog := make([]sourceCatalog, 0)
		anyIndependentTargets := false
		for _, source := range live.Sources {
			if len(source.VirtualChannels) == 0 {
				continue
			}
			// Other requests and the diagnostic history share the monitor sample.
			channels := slices.Clone(source.VirtualChannels)
			independentTargets := false
			independentRecording := false
			for index := range channels {
				channels[index].Targets = slices.Clip(channels[index].Targets)
				virtualID := source.ID + "#" + channels[index].ID
				for _, virtualSource := range live.Sources {
					if virtualSource.ID == virtualID && len(virtualSource.Targets) > 0 {
						channels[index].Targets = append(channels[index].Targets, virtualSource.Targets...)
						independentTargets = true
					}
				}
				for _, target := range source.Targets {
					if slices.Contains(target.VirtualChannels, channels[index].ID) {
						channels[index].Targets = append(channels[index].Targets, target)
						independentTargets = true
					}
				}
				independentRecording = independentRecording || channels[index].Recording
			}
			anyIndependentTargets = anyIndependentTargets || independentTargets
			catalog = append(catalog, sourceCatalog{Source: source.ID, Channels: channels, Capabilities: map[string]bool{
				"source_variant": true, "shared_rtsp_input": true, "independent_gb_catalog": independentTargets, "independent_targets": independentTargets, "independent_recording": independentRecording && !app.Lite,
			}})
		}
		note := "虚拟通道复用来源级媒体和状态。"
		if !anyIndependentTargets {
			note += "当前未配置独立 GB 目标。"
		} else {
			note += "已配置独立 GB 目标，物理 ONVIF PTZ 仍未绑定到虚拟通道。"
		}
		respond(w, http.StatusOK, map[string]any{"sources": catalog, "gb_catalog": anyIndependentTargets, "independent_targets": anyIndependentTargets, "note": note})
		return
	}
	if r.URL.Path == "/api/source-history" && r.Method == http.MethodGet {
		if s.gateway == nil {
			fail(w, http.StatusConflict, "请随网关启动工作台")
			return
		}
		sourceID := r.URL.Query().Get("source")
		seconds := 10
		offsetSeconds := 0
		if raw := r.URL.Query().Get("seconds"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 || parsed > 3600 {
				fail(w, http.StatusBadRequest, "seconds 必须是 1-3600")
				return
			}
			seconds = parsed
		}
		if raw := r.URL.Query().Get("offset_seconds"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 0 || parsed > 3600 {
				fail(w, http.StatusBadRequest, "offset_seconds 必须是 0-3600")
				return
			}
			offsetSeconds = parsed
		}
		until := time.Now().Add(-time.Duration(offsetSeconds) * time.Second)
		frames, ok := s.gateway.SourceHistoryRange(sourceID, until.Add(-time.Duration(seconds)*time.Second), until)
		if !ok {
			fail(w, http.StatusNotFound, "该来源未启用历史缓存")
			return
		}
		respond(w, http.StatusOK, map[string]any{"source": sourceID, "seconds": seconds, "offset_seconds": offsetSeconds, "frames": frames})
		return
	}
	if r.URL.Path == "/api/source-history/replay" && r.Method == http.MethodGet {
		if s.gateway == nil {
			fail(w, http.StatusConflict, "请随网关启动工作台")
			return
		}
		if !s.replayMu.TryLock() {
			w.Header().Set("Retry-After", "1")
			fail(w, http.StatusTooManyRequests, "已有历史导出正在处理，请稍后重试")
			return
		}
		defer s.replayMu.Unlock()
		sourceID := r.URL.Query().Get("source")
		seconds := 10
		offsetSeconds := 0
		if raw := r.URL.Query().Get("seconds"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 || parsed > 3600 {
				fail(w, http.StatusBadRequest, "seconds 必须是 1-3600")
				return
			}
			seconds = parsed
		}
		if raw := r.URL.Query().Get("offset_seconds"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 0 || parsed > 3600 {
				fail(w, http.StatusBadRequest, "offset_seconds 必须是 0-3600")
				return
			}
			offsetSeconds = parsed
		}
		const maxReplayBytes = 64 << 20
		until := time.Now().Add(-time.Duration(offsetSeconds) * time.Second)
		since := until.Add(-time.Duration(seconds) * time.Second)
		format := r.URL.Query().Get("format")
		if format != "" && format != "preview" && format != "mjpeg" {
			fail(w, http.StatusBadRequest, "format 只支持 preview 或 mjpeg")
			return
		}
		if format == "preview" || format == "mjpeg" {
			units, ok, err := s.gateway.SourceHistoryUnitsRangeLimited(sourceID, since, until, maxReplayBytes)
			if !ok {
				fail(w, http.StatusNotFound, "该来源未启用历史缓存")
				return
			}
			if err != nil {
				w.Header().Set("Retry-After", "1")
				fail(w, http.StatusRequestEntityTooLarge, "历史预览超过 64 MiB 输出上限，请缩短时间范围")
				return
			}
			if format == "preview" {
				s.streamHistoryPreview(w, r, units)
			} else if !hasHistoryVideo(units) {
				w.WriteHeader(http.StatusNoContent)
			} else {
				s.streamHistoryMJPEG(w, r, units)
			}
			return
		}
		data, ok, err := s.gateway.SourceHistoryPSRange(sourceID, since, until, maxReplayBytes)
		if !ok {
			fail(w, http.StatusNotFound, "该来源未启用历史缓存")
			return
		}
		if err != nil {
			if errors.Is(err, app.ErrHistoryReplayLimit) {
				w.Header().Set("Retry-After", "1")
				fail(w, http.StatusRequestEntityTooLarge, "历史回放超过 64 MiB 输出上限，请缩短时间范围")
				return
			}
			fail(w, http.StatusUnprocessableEntity, "历史回放无法封装，请检查关键帧和时间戳")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "video/mpeg")
		w.Header().Set("Content-Disposition", "attachment; filename=streambridge-history.ps")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		if len(data) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = w.Write(data)
		return
	}
	if r.URL.Path == "/api/preview" && (r.Method == http.MethodGet || r.Method == http.MethodPost && r.URL.Query().Get("source") != "") {
		s.runtime(w, r)
		return
	}
	var input document
	switch r.URL.Path {
	case "/api/filter/import":
		kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if app.Lite || r.Method != http.MethodPost || !sameOrigin(r) || kind != "application/json" {
			fail(w, 403, "仅允许标准版同源提交模板")
			return
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
		decoder.DisallowUnknownFields()
		var template config.Filter
		if decoder.Decode(&template) != nil || decoder.Decode(new(any)) != io.EOF || config.ValidateFilter(template) != nil {
			fail(w, 422, "模板结构或图层参数无效")
			return
		}
		respond(w, 200, map[string]any{"filter": template})
		return
	case "/api/detections":
		s.detections(w, r)
		return
	case "/api/detections/status":
		s.detectionStatus(w, r)
		return
	case "/api/director":
		s.director(w, r)
		return
	case "/api/ptz":
		s.physicalPTZ(w, r)
		return
	case "/api/appearance", "/api/appearance/simulate":
		s.appearance(w, r)
		return
	case "/api/rollback":
		kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if r.Method != http.MethodPost || !sameOrigin(r) || err != nil || kind != "application/json" {
			fail(w, http.StatusForbidden, "仅允许同源 JSON 回滚")
			return
		}
		var input document
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || input.Revision == "" || input.Restore == "" {
			fail(w, http.StatusBadRequest, "请检查回滚版本和磁盘 revision")
			return
		}
		s.rollbackRevision(w, input)
		return
	case "/api/assets", "/api/assets/probe", "/api/assets/content", "/api/assets/import", "/api/assets/delete":
		s.assets(w, r)
		return
	case "/api/variables":
		s.variables(w, r)
		return
	case "/api/workflow":
		s.workflowAPI(w, r)
		return
	case "/api/workflow/graphs":
		s.workflowGraphsAPI(w, r)
		return
	case "/api/workflow/input":
		s.workflowInputAPI(w, r, nil)
		return
	case "/api/bundle/export":
		s.exportBundle(w, r)
		return
	case "/api/bundle/import":
		s.importConfig(w, r, true)
		return
	case "/api/config/import":
		s.importConfig(w, r, false)
		return
	case "/api/recording/trigger":
		s.triggerRecordingAPI(w, r, nil)
		return
	case "/api/overlay", "/api/overlay/data":
		if s.gateway == nil {
			fail(w, 409, "请随网关启动工作台")
			return
		}
		kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if r.Method != http.MethodPost || !sameOrigin(r) || kind != "application/json" {
			fail(w, 403, "仅允许同源 JSON 提交")
			return
		}
		var command struct {
			FilterID string          `json:"filter_id"`
			Filename string          `json:"filename"`
			Text     *string         `json:"text"`
			Data     json.RawMessage `json:"data"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&command) != nil || decoder.Decode(new(any)) != io.EOF {
			fail(w, 400, "请检查动态文字内容和字段")
			return
		}
		var payload []byte
		if r.URL.Path == "/api/overlay/data" {
			if command.Text != nil || len(command.Data) == 0 || command.Data[0] != '{' || !strings.HasSuffix(strings.ToLower(command.Filename), ".json") {
				fail(w, 400, "请提供 JSON 数据对象和对应的 .json 文件名")
				return
			}
			payload = command.Data
		} else {
			if command.Data != nil || !strings.HasSuffix(strings.ToLower(command.Filename), ".txt") {
				fail(w, 400, "请提供文字和对应的 .txt 文件名")
				return
			}
			if command.Text != nil {
				payload = []byte(*command.Text)
			}
		}
		if err := s.gateway.UpdateOverlay(command.FilterID, command.Filename, payload); err != nil {
			fail(w, 422, "动态文字未应用，请检查模板和素材目录")
			return
		}
		respond(w, 200, map[string]bool{"ok": true})
		return
	case "/api/health", "/api/metrics", "/api/diagnostics", "/api/snapshot":
		s.runtime(w, r)
		return
	case "/api/config", "/api/history":
		if r.Method != http.MethodGet {
			fail(w, 405, "请使用 GET")
			return
		}
	case "/api/save", "/api/validate", "/api/preview", "/api/export", "/api/reload", "/api/restore", "/api/trial":
		kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if r.Method != http.MethodPost || !sameOrigin(r) || kind != "application/json" {
			fail(w, 403, "仅允许同源 JSON 提交")
			return
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
			fail(w, 400, "请检查配置字段、类型和文件大小")
			return
		}
	default:
		http.NotFound(w, r)
		return
	}
	s.handleDocument(w, r.URL.Path, input)
}

func readOnlyAPIPath(path string) bool {
	switch path {
	case "/api/config", "/api/status", "/api/health", "/api/metrics", "/api/diagnostics", "/api/snapshot",
		"/api/virtual-channels", "/api/source-history", "/api/source-history/replay", "/api/preview",
		"/api/assets", "/api/assets/content", "/api/appearance", "/api/detections/status":
		return true
	default:
		return false
	}
}

func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", 405)
		return
	}
	name := r.URL.Path
	switch name {
	case "/":
		name = "/index.html"
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	case "/login-brand.json", "/login-logo":
		s.serveLoginBrand(w, r)
		return
	case "/style.css", "/workflow-extra.css", "/timeline.css", "/asset-library.css", "/appearance.css", "/live-console.css", "/script-studio.css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case "/app.js", "/controls.js", "/assets.js", "/asset-library.js", "/composite.js", "/preview.js", "/filters.js", "/appearance.js", "/operations.js", "/director.js", "/digital-view.js", "/live-console.js", "/live-console-gestures.js", "/live-console-motion.js", "/live-console-tracking.js", "/live-console-ptz.js", "/branding.js", "/variables.js", "/workflow.js", "/script-studio.js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	case "/favicon.ico":
		w.WriteHeader(http.StatusNoContent)
		return
	default:
		http.NotFound(w, r)
		return
	}
	body, err := pages.ReadFile("web" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write(body)
}

func (s *Server) runtime(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && !(r.URL.Path == "/api/preview" && r.Method == http.MethodPost) {
		fail(w, 405, "请使用 GET")
		return
	}
	if s.gateway == nil {
		fail(w, 409, "请随网关启动工作台")
		return
	}
	current := status.Snapshot{}
	if s.snapshot != nil && (r.URL.Path == "/api/health" || r.URL.Path == "/api/metrics") {
		current = s.snapshot()
	}
	switch r.URL.Path {
	case "/api/health":
		healthy := current.Healthy()
		code := http.StatusOK
		if !healthy {
			code = http.StatusServiceUnavailable
		}
		respond(w, code, map[string]any{
			"healthy": healthy, "running": current.Running, "health_score": current.Score(),
			"uptime_seconds": current.UptimeSeconds, "alerts": current.Alerts, "sources": healthSources(current.Sources),
		})
	case "/api/metrics":
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		if err := current.Metrics(w); err != nil {
			return
		}
	case "/api/diagnostics":
		if s.gateway.Monitor == nil {
			fail(w, http.StatusConflict, "诊断采样尚未启动")
			return
		}
		w.Header().Set("Content-Disposition", "attachment; filename=streambridge-diagnostics.json")
		respond(w, 200, s.gateway.Monitor.Diagnostics())
	case "/api/snapshot":
		s.jpeg(w, r, nil, nil)
	case "/api/preview":
		if r.Method == http.MethodPost {
			s.draftFilterPreview(w, r)
			return
		}
		if r.Method != http.MethodGet {
			fail(w, http.StatusMethodNotAllowed, "请使用 GET 或 POST")
			return
		}
		if s.gateway == nil {
			fail(w, http.StatusConflict, "请随网关启动工作台")
			return
		}
		query := r.URL.Query()
		if query.Get("format") == "mjpeg" && query.Get("compare_id") == "" {
			s.liveMJPEG(w, r)
			return
		}
		sub, ok := s.gateway.Preview(query.Get("source"))
		if !ok {
			fail(w, 409, "摄像机已移除或已达到会话上限")
			return
		}
		switch r.URL.Query().Get("format") {
		case "":
			streamPreview(w, r, sub)
		case "mjpeg":
			s.streamPreviewMJPEG(w, r, sub)
		default:
			sub.Stop()
			fail(w, 400, "不支持的预览格式")
		}
	}
}

type healthSource struct {
	ID               string         `json:"id"`
	State            string         `json:"state"`
	UsingBackup      bool           `json:"using_backup,omitempty"`
	VideoFrames      uint64         `json:"video_frames,omitempty"`
	LastFrameSeconds int64          `json:"last_frame_seconds"`
	Sessions         int            `json:"sessions"`
	Targets          []healthTarget `json:"targets"`
}

type healthTarget struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Sessions  int    `json:"sessions"`
	ExpiresIn int64  `json:"expires_in"`
}

func healthSources(sources []status.Source) []healthSource {
	result := make([]healthSource, 0, len(sources))
	for _, source := range sources {
		item := healthSource{ID: source.ID, State: source.State, UsingBackup: source.UsingBackup, VideoFrames: source.VideoFrames, LastFrameSeconds: source.LastFrameSeconds, Sessions: source.Sessions, Targets: make([]healthTarget, 0, len(source.Targets))}
		for _, target := range source.Targets {
			item.Targets = append(item.Targets, healthTarget{ID: target.ID, State: target.State, Sessions: target.Sessions, ExpiresIn: target.ExpiresIn})
		}
		result = append(result, item)
	}
	return result
}

func respond(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}

func fail(w http.ResponseWriter, code int, reason string) {
	respond(w, code, map[string]string{"error": reason})
}

func (s *Server) triggerRecordingAPI(w http.ResponseWriter, r *http.Request, account *monitorAccount) {
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || !sameOrigin(r) || kind != "application/json" {
		fail(w, 403, "仅允许同源 JSON 提交")
		return
	}
	var command struct {
		Source string `json:"source"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&command) != nil || decoder.Decode(new(any)) != io.EOF {
		fail(w, 400, "请检查摄像机 ID")
		return
	}
	if account != nil && !slices.Contains(account.Recordings, command.Source) {
		fail(w, http.StatusForbidden, "此账号无权触发该录像")
		return
	}
	if err := s.gateway.TriggerRecording(command.Source); err != nil {
		fail(w, 409, "该摄像机未启用事件录像或触发队列已满")
		return
	}
	respond(w, 202, map[string]bool{"accepted": true})

}
