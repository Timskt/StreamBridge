package onvif

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"streambridge/internal/control"
)

const (
	maxOpticalPresets = 64
	maxOpticalToken   = 128
	opticalCacheTTL   = 5 * time.Second
	opticalOptionsTTL = time.Minute
	imagingNamespace  = "http://www.onvif.org/ver20/imaging/wsdl"
	schemaNamespace   = "http://www.onvif.org/ver10/schema"
)

type opticalState struct {
	capabilities control.PTZCapabilities
	probed       time.Time
	optionsRead  time.Time
	imaging      string
	presets      []control.PTZPreset
	presetLimit  int
	presetsRead  time.Time
}

func (c *Controller) OpticalCapabilities(ctx context.Context) control.PTZCapabilities {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || !c.cfg.WebControl || ctx.Err() != nil || c.initialize(ctx) != nil {
		return control.PTZCapabilities{}
	}
	if c.watching != stationary || time.Since(c.optics.probed) < opticalCacheTTL {
		return c.optics.capabilities
	}
	if time.Since(c.optics.optionsRead) >= opticalOptionsTTL {
		if c.node != "" {
			if node, err := c.client.GetNode(ctx, c.node); err == nil && node != nil && node.Token == c.node {
				c.optics.presetLimit = min(node.MaximumNumberOfPresets, maxOpticalPresets)
			} else {
				c.optics.presetLimit = 0
			}
		}
		if c.videoSource != "" && c.optics.imaging == "" {
			if caps, err := c.client.GetCapabilities(ctx); err == nil && caps != nil && caps.Imaging != nil {
				c.optics.imaging = c.imagingEndpoint(caps.Imaging.XAddr)
			}
		}
		if ctx.Err() == nil {
			c.optics.optionsRead = time.Now()
		}
	}
	caps := control.PTZCapabilities{Presets: c.optics.presetLimit > 0}
	if c.optics.imaging != "" && ctx.Err() == nil {
		mode, err := c.imagingMode(ctx)
		if err == nil && mode.focus == "MANUAL" {
			caps.FocusAbsolute = c.focusRange(ctx)
		}
		if err == nil && mode.exposure == "MANUAL" {
			caps.Iris = c.irisRange(ctx)
		}
	}
	c.optics.probed = time.Now()
	c.optics.capabilities = caps
	return caps
}

func (c *Controller) Presets(ctx context.Context) ([]control.PTZPreset, error) {
	if !c.OpticalCapabilities(ctx).Presets {
		return nil, control.ErrPTZUnavailable
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.watching != stationary {
		return nil, control.ErrPTZBusy
	}
	return c.readPresets(ctx)
}

func (c *Controller) readPresets(ctx context.Context) ([]control.PTZPreset, error) {
	c.optics.presets = nil
	c.optics.presetsRead = time.Time{}
	results, err := c.client.GetPresets(ctx, c.profile)
	if err != nil {
		return nil, err
	}
	if len(results) > c.optics.presetLimit {
		return nil, errors.New("camera returned too many ONVIF presets")
	}
	presets := make([]control.PTZPreset, 0, len(results))
	for _, preset := range results {
		if preset == nil || !validOpticalToken(preset.Token) {
			continue
		}
		if slices.ContainsFunc(presets, func(p control.PTZPreset) bool { return p.Token == preset.Token }) {
			return nil, errors.New("camera returned duplicate ONVIF preset tokens")
		}
		name := preset.Name
		if len(name) > 192 || name == "" || strings.ContainsFunc(name, unicode.IsControl) {
			name = preset.Token
		}
		presets = append(presets, control.PTZPreset{Token: preset.Token, Name: name})
	}
	c.optics.presets = slices.Clone(presets)
	c.optics.presetsRead = time.Now()
	return presets, nil
}

func validOpticalToken(token string) bool {
	return token != "" && len(token) <= maxOpticalToken && utf8.ValidString(token) && !strings.ContainsFunc(token, unicode.IsControl)
}

func (c *Controller) Optical(ctx context.Context, command control.OpticalCommand) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if c.closed || !c.cfg.WebControl {
		return false, control.ErrPTZUnavailable
	}
	if c.watching != stationary {
		return false, control.ErrPTZBusy
	}
	if err := command.Check(c.optics.capabilities); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if command.Action == "goto_preset" && !validOpticalToken(command.Preset) {
		return false, control.ErrPTZMotion
	}
	var stop motionService
	var send func() error
	switch command.Action {
	case "goto_preset":
		if time.Since(c.optics.presetsRead) >= opticalOptionsTTL {
			if _, err := c.readPresets(ctx); err != nil {
				return false, err
			}
		}
		if !slices.ContainsFunc(c.optics.presets, func(p control.PTZPreset) bool { return p.Token == command.Preset }) {
			return false, control.ErrPTZMotion
		}
		stop = ptzService
		send = func() error { return c.client.GotoPreset(ctx, c.profile, command.Preset, nil) }
	case "focus":
		mode, err := c.imagingMode(ctx)
		if err != nil {
			return false, err
		}
		if mode.focus != "MANUAL" {
			return false, control.ErrPTZUnavailable
		}
		stop = imagingService
		send = func() error { return c.moveFocus(ctx, command.Value) }
	case "iris":
		mode, err := c.imagingMode(ctx)
		if err != nil {
			return false, err
		}
		if mode.exposure != "MANUAL" {
			return false, control.ErrPTZUnavailable
		}
		return false, c.setIris(ctx, command.Value)
	}
	// These finite operations carry no native duration field. Confirm the
	// camera accepts the matching Stop before allowing either to move.
	if err := c.stopMotion(ctx, stop); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	c.armWatchdog(stop, control.WebPTZOpticalTimeout, time.Second)
	return true, send()
}

func (c *Controller) StopOptical(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return control.ErrPTZUnavailable
	}
	if err := c.stopMotion(ctx, c.watching); err != nil {
		return err
	}
	c.clearMovement()
	return nil
}

func (c *Controller) imagingEndpoint(discovered string) string {
	u, err := url.Parse(discovered)
	if err != nil || u.User != nil || u.Hostname() == "" || !strings.EqualFold(u.Scheme, c.digest.allowedScheme) {
		return ""
	}
	port := servicePort(u.Scheme, u.Port())
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "0.0.0.0", "::1":
		if u.Port() == "" {
			port = servicePort(c.digest.allowedScheme, c.digest.allowedPort)
		}
		u.Host = net.JoinHostPort(c.digest.allowedHost, port)
	}
	if !strings.EqualFold(u.Hostname(), c.digest.allowedHost) || port != servicePort(c.digest.allowedScheme, c.digest.allowedPort) {
		return ""
	}
	return u.String()
}

type opticalRange struct {
	Min *float64 `xml:"Min"`
	Max *float64 `xml:"Max"`
}

func (r *opticalRange) value() *control.PTZRange {
	if r == nil || r.Min == nil || r.Max == nil || !(*r.Min < *r.Max) || math.IsInf(*r.Min, 0) || math.IsInf(*r.Max, 0) {
		return nil
	}
	return &control.PTZRange{Min: *r.Min, Max: *r.Max}
}

func (c *Controller) focusRange(ctx context.Context) *control.PTZRange {
	var response struct {
		Position *opticalRange `xml:"Body>GetMoveOptionsResponse>MoveOptions>Absolute>Position"`
	}
	if c.imagingCall(ctx, "GetMoveOptions", nil, &response) != nil {
		return nil
	}
	return response.Position.value()
}

func (c *Controller) irisRange(ctx context.Context) *control.PTZRange {
	var response struct {
		Exposure struct {
			Modes []string      `xml:"Mode"`
			Iris  *opticalRange `xml:"Iris"`
		} `xml:"Body>GetOptionsResponse>ImagingOptions>Exposure"`
	}
	if c.imagingCall(ctx, "GetOptions", nil, &response) != nil || !slices.Contains(response.Exposure.Modes, "MANUAL") {
		return nil
	}
	return response.Exposure.Iris.value()
}

type imagingMode struct {
	focus    string
	exposure string
}

func (c *Controller) imagingMode(ctx context.Context) (imagingMode, error) {
	var response struct {
		Focus    string `xml:"Body>GetImagingSettingsResponse>ImagingSettings>Focus>AutoFocusMode"`
		Exposure string `xml:"Body>GetImagingSettingsResponse>ImagingSettings>Exposure>Mode"`
	}
	if err := c.imagingCall(ctx, "GetImagingSettings", nil, &response); err != nil {
		return imagingMode{}, err
	}
	return imagingMode{focus: response.Focus, exposure: response.Exposure}, nil
}

func (c *Controller) moveFocus(ctx context.Context, position float64) error {
	request := struct {
		XMLName  xml.Name `xml:"timg:Focus"`
		Position float64  `xml:"tt:Absolute>tt:Position"`
	}{Position: position}
	return c.imagingCall(ctx, "Move", request, nil)
}

func (c *Controller) stopFocus(ctx context.Context) error {
	return c.imagingCall(ctx, "Stop", nil, nil)
}

func (c *Controller) setIris(ctx context.Context, value float64) error {
	request := struct {
		XMLName xml.Name `xml:"timg:ImagingSettings"`
		Mode    string   `xml:"tt:Exposure>tt:Mode"`
		Iris    float64  `xml:"tt:Exposure>tt:Iris"`
	}{Mode: "MANUAL", Iris: value}
	return c.imagingCall(ctx, "SetImagingSettings", request, nil)
}

// onvif-go v1.3 leaves FocusMove empty and drops an explicitly zero Iris.
// Use the same HTTP transport for typed requests with those fields present.
func (c *Controller) imagingCall(ctx context.Context, action string, payload, response any) error {
	if c.optics.imaging == "" || c.videoSource == "" {
		return control.ErrPTZUnavailable
	}
	request := struct {
		XMLName     xml.Name
		SourceToken string `xml:"timg:VideoSourceToken"`
		Payload     any    `xml:",omitempty"`
		Persistence *bool  `xml:"timg:ForcePersistence,omitempty"`
	}{XMLName: xml.Name{Local: "timg:" + action}, SourceToken: c.videoSource, Payload: payload}
	if action == "SetImagingSettings" {
		request.Persistence = new(bool)
	}
	const soapNamespace = "http://www.w3.org/2003/05/soap-envelope"
	message := struct {
		XMLName xml.Name      `xml:"s:Envelope"`
		SOAP    string        `xml:"xmlns:s,attr"`
		Imaging string        `xml:"xmlns:timg,attr"`
		Schema  string        `xml:"xmlns:tt,attr"`
		Header  imagingHeader `xml:"s:Header"`
		Body    any           `xml:"s:Body>Command"`
	}{SOAP: soapNamespace, Imaging: imagingNamespace, Schema: schemaNamespace, Header: c.imagingHeader(), Body: request}
	data, err := xml.Marshal(message)
	if err != nil {
		return errors.New("could not encode ONVIF imaging request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.optics.imaging, bytes.NewReader(data))
	if err != nil {
		return errors.New("could not create ONVIF imaging request")
	}
	req.Header.Set("Content-Type", `application/soap+xml; charset=utf-8; action="`+imagingNamespace+"/"+action+`"`)
	result, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("ONVIF imaging request failed")
	}
	defer result.Body.Close()
	if response != nil {
		if err := xml.NewDecoder(result.Body).Decode(response); err != nil {
			return errors.New("invalid ONVIF imaging response")
		}
	}
	return nil
}

type imagingHeader struct {
	SecurityNS string `xml:"xmlns:wsse,attr"`
	UtilityNS  string `xml:"xmlns:wsu,attr"`
	Username   string `xml:"wsse:Security>wsse:UsernameToken>wsse:Username"`
	Password   struct {
		Type  string `xml:"Type,attr"`
		Value string `xml:",chardata"`
	} `xml:"wsse:Security>wsse:UsernameToken>wsse:Password"`
	Nonce struct {
		Type  string `xml:"EncodingType,attr"`
		Value string `xml:",chardata"`
	} `xml:"wsse:Security>wsse:UsernameToken>wsse:Nonce"`
	Created string `xml:"wsse:Security>wsse:UsernameToken>wsu:Created"`
}

func (c *Controller) imagingHeader() imagingHeader {
	const oasis = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-"
	var nonce [16]byte
	rand.Read(nonce[:])
	created := time.Now().UTC().Format(time.RFC3339)
	// WS-Security UsernameToken specifies SHA-1 for its password digest.
	hash := sha1.New()
	hash.Write(nonce[:])
	hash.Write([]byte(created))
	hash.Write([]byte(c.cfg.Password))
	header := imagingHeader{SecurityNS: oasis + "wssecurity-secext-1.0.xsd", UtilityNS: oasis + "wssecurity-utility-1.0.xsd",
		Username: c.cfg.Username, Created: created}
	header.Password.Type = oasis + "username-token-profile-1.0#PasswordDigest"
	header.Password.Value = base64.StdEncoding.EncodeToString(hash.Sum(nil))
	header.Nonce.Type = oasis + "soap-message-security-1.0#Base64Binary"
	header.Nonce.Value = base64.StdEncoding.EncodeToString(nonce[:])
	return header
}
