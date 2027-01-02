package onvif

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	onvif "github.com/0x524a/onvif-go"
	"github.com/icholy/digest"

	"streambridge/internal/config"
	"streambridge/internal/control"
)

type Controller struct {
	cfg config.ONVIFConfig

	mu          sync.Mutex
	client      *onvif.Client
	httpClient  *http.Client
	profile     string
	ptzProfile  bool
	node        string
	videoSource string
	panTilt     *onvif.Space2DDescription
	zoom        *onvif.Space1DDescription
	timeout     *onvif.DurationRange
	initialized bool
	closed      bool
	watchdog    *time.Timer
	watching    motionService
	stopAt      time.Time
	generation  uint64
	stopRetries int
	stopTimeout time.Duration
	digest      *digestTransport
	optics      opticalState
}

type motionService uint8

const (
	stationary motionService = iota
	ptzService
	imagingService
)

func New(cfg config.ONVIFConfig) (*Controller, error) {
	if cfg.Endpoint == "" || cfg.Username == "" || cfg.Password == "" {
		return nil, fmt.Errorf("ONVIF endpoint and credentials are required")
	}
	transport, err := newDigestTransport(cfg.Username, cfg.Password)
	if err != nil {
		return nil, err
	}
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil {
		return nil, fmt.Errorf("invalid ONVIF endpoint")
	}
	if endpoint.Scheme != "http" && endpoint.Scheme != "https" {
		return nil, fmt.Errorf("ONVIF endpoint scheme must be HTTP or HTTPS")
	}
	httpClient := &http.Client{
		Transport: transport,
		Timeout:   time.Duration(cfg.RequestTimeoutSecs) * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	client, err := onvif.NewClient(cfg.Endpoint,
		onvif.WithCredentials(cfg.Username, cfg.Password),
		onvif.WithHTTPClient(httpClient),
	)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, fmt.Errorf("create ONVIF client: %w", err)
	}
	transport.allowedHost = strings.ToLower(endpoint.Hostname())
	transport.allowedScheme = strings.ToLower(endpoint.Scheme)
	transport.allowedPort = endpoint.Port()
	return &Controller{cfg: cfg, client: client, httpClient: httpClient, digest: transport}, nil
}

func (c *Controller) Execute(ctx context.Context, motion control.PTZMotion) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return fmt.Errorf("ONVIF controller is closed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, axis := range []float64{motion.Pan, motion.Tilt, motion.Zoom} {
		if math.IsNaN(axis) || math.Abs(axis) > 1 {
			return fmt.Errorf("requested PTZ velocity is outside the normalized range")
		}
	}
	if err := c.initialize(ctx); err != nil {
		return err
	}
	if !c.ptzProfile {
		return control.ErrPTZUnavailable
	}
	if c.watching == imagingService {
		return control.ErrPTZBusy
	}
	if motion.Stop || (motion.Pan == 0 && motion.Tilt == 0 && motion.Zoom == 0) {
		if err := c.stopMotion(ctx, ptzService); err != nil {
			return fmt.Errorf("ONVIF stop failed: %w", err)
		}
		c.clearMovement()
		return nil
	}

	web := motion.MaxDuration > 0
	watchdog := time.Duration(c.cfg.WatchdogSecs) * time.Second
	if web {
		timeout, ok := safeMoveTimeout(c.timeout, min(watchdog, motion.MaxDuration))
		if !ok {
			return control.ErrPTZUnavailable
		}
		watchdog = timeout
	}
	velocity := &onvif.PTZSpeed{}
	// ContinuousMove leaves omitted axes running. Reset released axes on
	// every Web gesture and when a GB command replaces a pending move.
	resetAxes := web || c.watching == ptzService
	if motion.Pan != 0 || motion.Tilt != 0 || resetAxes && c.panTilt != nil {
		if c.panTilt == nil || c.panTilt.XRange == nil || c.panTilt.YRange == nil {
			return fmt.Errorf("camera has no usable continuous pan/tilt velocity space: %w", control.ErrPTZMotion)
		}
		pan, err := scaledVelocity(motion.Pan, c.panTilt.XRange.Min, c.panTilt.XRange.Max, c.cfg.SpeedScale)
		if err != nil {
			return fmt.Errorf("camera pan direction is unsupported: %w", control.ErrPTZMotion)
		}
		tilt, err := scaledVelocity(motion.Tilt, c.panTilt.YRange.Min, c.panTilt.YRange.Max, c.cfg.SpeedScale)
		if err != nil {
			return fmt.Errorf("camera tilt direction is unsupported: %w", control.ErrPTZMotion)
		}
		velocity.PanTilt = &onvif.Vector2D{X: pan, Y: tilt, Space: c.panTilt.URI}
	}
	if motion.Zoom != 0 || resetAxes && c.zoom != nil {
		if c.zoom == nil || c.zoom.XRange == nil {
			return fmt.Errorf("camera has no usable continuous zoom velocity space: %w", control.ErrPTZMotion)
		}
		zoom, err := scaledVelocity(motion.Zoom, c.zoom.XRange.Min, c.zoom.XRange.Max, c.cfg.SpeedScale)
		if err != nil {
			return fmt.Errorf("camera zoom direction is unsupported: %w", control.ErrPTZMotion)
		}
		velocity.Zoom = &onvif.Vector1D{X: zoom, Space: c.zoom.URI}
	}
	timeout := "PT" + strconv.FormatFloat(watchdog.Seconds(), 'f', -1, 64) + "S"
	// A lost response can leave the camera moving. Arm the safety stop
	// before sending, with the same timeout on the camera itself.
	stopTimeout := time.Duration(c.cfg.RequestTimeoutSecs) * time.Second
	if web {
		stopTimeout = min(stopTimeout, time.Second)
	}
	c.armWatchdog(ptzService, watchdog, stopTimeout)
	if err := c.client.ContinuousMove(ctx, c.profile, velocity, &timeout); err != nil {
		return fmt.Errorf("ONVIF continuous move failed: %w", err)
	}
	return nil
}

func (c *Controller) Capabilities(ctx context.Context) (control.PTZCapabilities, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return control.PTZCapabilities{}, fmt.Errorf("ONVIF controller is closed")
	}
	if err := c.initialize(ctx); err != nil {
		return control.PTZCapabilities{}, err
	}
	_, safe := safeMoveTimeout(c.timeout, min(time.Duration(c.cfg.WatchdogSecs)*time.Second, control.WebPTZMoveTimeout))
	return control.PTZCapabilities{PanTilt: safe && c.panTilt != nil, Zoom: safe && c.zoom != nil}, nil
}

func safeMoveTimeout(limits *onvif.DurationRange, maximum time.Duration) (time.Duration, bool) {
	if limits == nil || limits.Min < 0 || limits.Max <= 0 {
		return 0, false
	}
	duration := min(maximum, limits.Max)
	return duration, duration >= limits.Min && duration > 0
}

func (c *Controller) Position(ctx context.Context) (control.PTZPosition, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var position control.PTZPosition
	if c.closed {
		return position, fmt.Errorf("ONVIF controller is closed")
	}
	if err := c.initialize(ctx); err != nil {
		return position, err
	}
	if !c.ptzProfile {
		return position, control.ErrPTZUnavailable
	}
	if !c.stopAt.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, c.stopAt)
		defer cancel()
	}
	status, err := c.client.GetStatus(ctx, c.profile)
	if err != nil {
		return position, fmt.Errorf("ONVIF PTZ status query failed: %w", err)
	}
	if status != nil && status.Position != nil {
		if axis := status.Position.PanTilt; axis != nil {
			position.Pan, position.Tilt = finite(axis.X), finite(axis.Y)
		}
		if axis := status.Position.Zoom; axis != nil {
			position.Zoom = finite(axis.X)
		}
	}
	return position, nil
}

func finite(value float64) *float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return nil
	}
	return &value
}

func (c *Controller) initialize(ctx context.Context) error {
	if c.initialized {
		return nil
	}
	if err := c.client.Initialize(ctx); err != nil {
		return fmt.Errorf("ONVIF capability query failed: %w", err)
	}
	profiles, err := c.client.GetProfiles(ctx)
	if err != nil {
		return fmt.Errorf("ONVIF profile query failed: %w", err)
	}
	var selected *onvif.Profile
	var imagingOnly *onvif.Profile
	for _, profile := range profiles {
		if profile == nil || profile.Token == "" || c.cfg.ProfileToken != "" && profile.Token != c.cfg.ProfileToken {
			continue
		}
		if profile.PTZConfiguration != nil && profile.PTZConfiguration.Token != "" {
			selected = profile
			break
		}
		if imagingOnly == nil && profile.VideoSourceConfiguration != nil && profile.VideoSourceConfiguration.SourceToken != "" {
			imagingOnly = profile
		}
	}
	if selected == nil {
		if !c.cfg.WebControl || imagingOnly == nil {
			return fmt.Errorf("ONVIF profile with PTZ configuration was not found")
		}
		selected = imagingOnly
	}
	if profile := selected.PTZConfiguration; profile != nil && profile.Token != "" {
		if err := c.initializePTZ(ctx, profile.Token); err != nil {
			return err
		}
		c.ptzProfile = true
		c.node = profile.NodeToken
	}
	if video := selected.VideoSourceConfiguration; video != nil {
		c.videoSource = video.SourceToken
	}
	c.profile = selected.Token
	c.initialized = true
	return nil
}

func (c *Controller) initializePTZ(ctx context.Context, token string) error {
	options, err := c.client.GetConfigurationOptions(ctx, token)
	if err != nil {
		return fmt.Errorf("ONVIF PTZ options query failed: %w", err)
	}
	if options == nil {
		return fmt.Errorf("ONVIF PTZ options were empty")
	}
	c.timeout = options.PTZTimeout
	if options.Spaces == nil {
		return nil
	}
	for _, space := range options.Spaces.ContinuousPanTiltVelocitySpace {
		if space != nil && space.URI != "" && usableRange(space.XRange) && usableRange(space.YRange) {
			c.panTilt = space
			break
		}
	}
	for _, space := range options.Spaces.ContinuousZoomVelocitySpace {
		if space != nil && space.URI != "" && usableRange(space.XRange) {
			c.zoom = space
			break
		}
	}
	return nil
}

func usableRange(r *onvif.FloatRange) bool {
	return r != nil && finite(r.Min) != nil && finite(r.Max) != nil && r.Min <= 0 && r.Max >= 0 && r.Min < r.Max
}

func scaledVelocity(value, minimum, maximum, scale float64) (float64, error) {
	if math.IsNaN(value) || math.IsInf(value, 0) || math.IsNaN(scale) || math.IsInf(scale, 0) || scale <= 0 || scale > 1 {
		return 0, fmt.Errorf("invalid requested PTZ velocity")
	}
	if math.IsNaN(minimum) || math.IsNaN(maximum) || math.IsInf(minimum, 0) || math.IsInf(maximum, 0) || minimum > maximum {
		return 0, fmt.Errorf("camera advertised an invalid velocity range")
	}
	if minimum > 0 || maximum < 0 {
		return 0, fmt.Errorf("camera velocity range excludes zero")
	}
	if value > 0 {
		if maximum <= 0 {
			return 0, fmt.Errorf("positive movement is outside the advertised velocity range")
		}
		return value * maximum * scale, nil
	}
	if value < 0 {
		if minimum >= 0 {
			return 0, fmt.Errorf("negative movement is outside the advertised velocity range")
		}
		return value * -minimum * scale, nil
	}
	return 0, nil
}

func (c *Controller) stopAfterTimeout(generation uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || generation != c.generation || !c.initialized {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.stopTimeout)
	defer cancel()
	if err := c.stopMotion(ctx, c.watching); err != nil {
		const maxRetries = 2
		if c.stopRetries < maxRetries {
			c.stopRetries++
			slog.Warn("ONVIF watchdog Stop failed, retrying")
			c.stopAt = time.Now().Add(c.stopTimeout)
			c.watchdog = time.AfterFunc(c.stopTimeout, func() { c.stopAfterTimeout(generation) })
			return
		}
		slog.Warn("ONVIF watchdog Stop failed")
		return
	}
	c.clearMovement()
}

func (c *Controller) armWatchdog(service motionService, duration, requestTimeout time.Duration) {
	c.generation++
	generation := c.generation
	c.stopWatchdog()
	c.watching = service
	c.stopRetries = 0
	c.stopTimeout = requestTimeout
	c.stopAt = time.Now().Add(duration)
	c.watchdog = time.AfterFunc(duration, func() { c.stopAfterTimeout(generation) })
}

func (c *Controller) clearMovement() {
	c.generation++
	c.stopWatchdog()
	c.watching = stationary
	c.stopAt = time.Time{}
}

func (c *Controller) stopMotion(ctx context.Context, service motionService) error {
	switch service {
	case ptzService:
		return c.client.Stop(ctx, c.profile, true, true)
	case imagingService:
		return c.stopFocus(ctx)
	}
	return nil
}

func (c *Controller) stopWatchdog() {
	if c.watchdog != nil {
		c.watchdog.Stop()
		c.watchdog = nil
	}
}

func (c *Controller) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	moving := c.watching
	c.clearMovement()
	var err error
	if moving != stationary {
		ctx, cancel := context.WithTimeout(context.Background(), c.stopTimeout)
		defer cancel()
		err = c.stopMotion(ctx, moving)
	}
	if c.digest != nil {
		c.digest.CloseIdleConnections()
	}
	return err
}

type digestTransport struct {
	base          http.RoundTripper
	username      string
	password      string
	allowedHost   string
	allowedScheme string
	allowedPort   string
	mu            sync.Mutex
	nonce         string
	nonceCount    int
}

func newDigestTransport(username, password string) (*digestTransport, error) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("default HTTP transport cannot be cloned")
	}
	return &digestTransport{base: base.Clone(), username: username, password: password}, nil
}

func servicePort(scheme, port string) string {
	if port != "" {
		return port
	}
	if scheme == "https" {
		return "443"
	}
	return "80"
}

func (t *digestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.User != nil || !strings.EqualFold(req.URL.Hostname(), t.allowedHost) {
		return nil, fmt.Errorf("ONVIF service endpoint host differs from configured camera")
	}
	if !strings.EqualFold(req.URL.Scheme, t.allowedScheme) {
		return nil, fmt.Errorf("ONVIF service endpoint scheme differs from configured camera")
	}
	if servicePort(t.allowedScheme, req.URL.Port()) != servicePort(t.allowedScheme, t.allowedPort) {
		return nil, fmt.Errorf("ONVIF service endpoint port differs from configured camera")
	}
	resp, err := t.doWithDigest(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	// onvif-go skips SOAP decoding for commands with no response object,
	// including Stop and ContinuousMove. Check the body even for HTTP 200.
	// Never pass a raw camera error page or SOAP fault detail to the logger.
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ONVIF returned HTTP %d", resp.StatusCode)
	}
	const maxSOAP = 4 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSOAP+1))
	if err != nil || len(data) > maxSOAP {
		return nil, fmt.Errorf("unreadable or oversized ONVIF response")
	}
	action, err := soapAction(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if action == "Fault" {
		return nil, fmt.Errorf("ONVIF SOAP fault")
	}
	if req.GetBody == nil {
		return nil, fmt.Errorf("missing ONVIF request body")
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, fmt.Errorf("read ONVIF request body: %w", err)
	}
	defer body.Close()
	requestAction, err := soapAction(body)
	if err != nil || action != requestAction+"Response" {
		return nil, fmt.Errorf("unexpected ONVIF SOAP action")
	}
	resp.Body = io.NopCloser(bytes.NewReader(data))
	return resp, nil
}

func soapAction(body io.Reader) (string, error) {
	var envelope struct {
		XMLName xml.Name `xml:"http://www.w3.org/2003/05/soap-envelope Envelope"`
		Body    struct {
			Actions []struct{ XMLName xml.Name } `xml:",any"`
		} `xml:"Body"`
	}
	if err := xml.NewDecoder(body).Decode(&envelope); err != nil || len(envelope.Body.Actions) != 1 {
		return "", fmt.Errorf("invalid ONVIF SOAP envelope")
	}
	return envelope.Body.Actions[0].XMLName.Local, nil
}

func (t *digestTransport) doWithDigest(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	resp.Body.Close()
	challenge, err := digest.FindChallenge(resp.Header)
	if err != nil {
		return nil, fmt.Errorf("camera returned 401 without a supported Digest challenge")
	}
	if req.GetBody == nil && req.Body != nil && req.Body != http.NoBody {
		return nil, fmt.Errorf("cannot retry ONVIF request after Digest challenge")
	}
	t.mu.Lock()
	if challenge.Nonce != t.nonce {
		t.nonce = challenge.Nonce
		t.nonceCount = 0
	}
	t.nonceCount++
	count := t.nonceCount
	t.mu.Unlock()
	credentials, err := digest.Digest(challenge, digest.Options{
		Method: req.Method, URI: req.URL.RequestURI(), GetBody: req.GetBody,
		Username: t.username, Password: t.password, Count: count,
	})
	if err != nil {
		return nil, fmt.Errorf("calculate camera Digest response: %w", err)
	}
	retry := req.Clone(req.Context())
	retry.Header.Set("Authorization", credentials.String())
	if req.GetBody != nil {
		retry.Body, err = req.GetBody()
		if err != nil {
			return nil, fmt.Errorf("recreate ONVIF request body: %w", err)
		}
	}
	return t.base.RoundTrip(retry)
}

func (t *digestTransport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}
