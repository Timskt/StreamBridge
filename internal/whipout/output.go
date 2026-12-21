//go:build !lite && !liteweb

// Package whipout publishes H.264 video to a WHIP endpoint. The first
// implementation is video-only and does not map H.265 or G.711 audio.
package whipout

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"

	"streambridge/internal/media"
)

const (
	initialRetry      = 250 * time.Millisecond
	maxRetry          = 15 * time.Second
	connectTimeout    = 15 * time.Second
	deleteTimeout     = 3 * time.Second
	maxSDPBytes       = 64 << 10
	maxAccessUnitSize = 8 << 20
	rtpMTU            = 1200
)

// Output owns one reconnecting WHIP publisher. Close waits until its WebRTC
// peer, HTTP requests and media subscription have been released.
type Output struct {
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// Start begins one WHIP publisher. WHIP is HTTP-based WebRTC ingestion. The
// URL may contain server-specific query parameters, which callers should
// inject through an environment variable. Errors never include the URL.
func Start(parent context.Context, input *media.Fanout, endpoint string) (*Output, error) {
	if parent == nil || input == nil {
		return nil, errors.New("WHIP output requires a context and media input")
	}
	if err := ValidateURL(endpoint); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	output := &Output{cancel: cancel, done: make(chan struct{})}
	go output.run(ctx, input, endpoint)
	return output, nil
}

// Close cancels the publisher and waits for its peer connection, WHIP resource
// and fanout subscriber to be released. It is safe to call more than once.
func (o *Output) Close() {
	if o == nil {
		return
	}
	o.once.Do(o.cancel)
	<-o.done
}

// ValidateURL accepts HTTP(S) WHIP endpoints without URL user information or
// fragments. Query parameters are allowed for server-specific authorization.
func ValidateURL(address string) error {
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" || strings.HasSuffix(u.Host, ":") {
		return errors.New("invalid WHIP endpoint URL")
	}
	if port := u.Port(); port != "" {
		if err := validPort(port); err != nil {
			return errors.New("invalid WHIP endpoint URL")
		}
	}
	return nil
}

func validPort(port string) error {
	value, err := strconv.Atoi(port)
	if err != nil || value < 1 || value > 65535 {
		return errors.New("invalid port")
	}
	return nil
}

func (o *Output) run(ctx context.Context, input *media.Fanout, endpoint string) {
	defer close(o.done)
	delay := initialRetry
	for ctx.Err() == nil {
		started := time.Now()
		err := publishOnce(ctx, input, endpoint)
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

func publishOnce(ctx context.Context, input *media.Fanout, endpoint string) error {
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
			return ctx.Err()
		}
		if frame.Unit != nil && hasParameterizedIDR(*frame.Unit) {
			first, available = cloneUnit(*frame.Unit)
			frame.Release()
			if !available {
				return errors.New("WHIP H.264 access unit exceeds the 8 MiB limit")
			}
			break
		}
		frame.Release()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	profile, err := profileLevelID(first)
	if err != nil {
		return err
	}
	peer, err := newPeerConnection(endpoint)
	if err != nil {
		return errors.New("create WHIP WebRTC peer failed")
	}
	var resource string
	var rtcpDone <-chan struct{}
	defer func() {
		if resource != "" {
			deleteResource(resource)
		}
		_ = peer.Close()
		if rtcpDone != nil {
			<-rtcpDone
		}
	}()
	states := make(chan webrtc.PeerConnectionState, 8)
	peer.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		select {
		case states <- state:
		default:
			select {
			case <-states:
			default:
			}
			select {
			case states <- state:
			default:
			}
		}
	})

	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{
		MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
		SDPFmtpLine: "packetization-mode=1;level-asymmetry-allowed=1;profile-level-id=" + profile,
	}, "video", "streambridge")
	if err != nil {
		return errors.New("create WHIP H.264 track failed")
	}
	sender, err := peer.AddTrack(track)
	if err != nil {
		return errors.New("add WHIP H.264 track failed")
	}
	rtcpFinished := make(chan struct{})
	rtcpDone = rtcpFinished
	go func() {
		defer close(rtcpFinished)
		for {
			if _, _, readErr := sender.ReadRTCP(); readErr != nil {
				return
			}
		}
	}()
	resource, err = negotiate(ctx, peer, states, endpoint)
	if err != nil {
		return err
	}

	packetizer := rtp.NewPacketizer(rtpMTU, 96, 0, &codecs.H264Payloader{}, rtp.NewRandomSequencer(), 90000)
	if err := writeAccessUnit(track, packetizer, first); err != nil {
		return errors.New("write first WHIP H.264 keyframe failed")
	}
	return publishFrames(ctx, input, frames, track, packetizer, first.Codec, states)
}

func newPeerConnection(endpoint string) (*webrtc.PeerConnection, error) {
	endpointURL, err := url.Parse(endpoint)
	if err != nil {
		return nil, errors.New("invalid WHIP endpoint URL")
	}
	port := endpointURL.Port()
	if port == "" {
		if endpointURL.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	route, err := (&net.Dialer{Timeout: time.Second}).Dial("udp", net.JoinHostPort(endpointURL.Hostname(), port))
	if err != nil {
		return nil, errors.New("cannot select a local WHIP network path")
	}
	localIP := route.LocalAddr().(*net.UDPAddr).IP
	_ = route.Close()
	settings := webrtc.SettingEngine{}
	// WHIP servers cannot resolve browser-style mDNS candidate names. ICE host
	// candidates are therefore gathered as numeric addresses on the interface
	// selected by the route to this endpoint. This avoids advertising every
	// container and VPN interface on small multi-homed edge systems.
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	settings.SetIPFilter(func(candidate net.IP) bool { return candidate.Equal(localIP) })
	settings.SetIncludeLoopbackCandidate(true)
	api := webrtc.NewAPI(webrtc.WithSettingEngine(settings))
	return api.NewPeerConnection(webrtc.Configuration{})
}

func negotiate(ctx context.Context, peer *webrtc.PeerConnection, states <-chan webrtc.PeerConnectionState, endpoint string) (string, error) {
	offer, err := peer.CreateOffer(nil)
	if err != nil {
		return "", errors.New("create WHIP SDP offer failed")
	}
	gathered := webrtc.GatheringCompletePromise(peer)
	if err := peer.SetLocalDescription(offer); err != nil {
		return "", errors.New("set WHIP SDP offer failed")
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(connectTimeout):
		return "", errors.New("WHIP ICE gathering timed out")
	case <-gathered:
	}
	local := peer.LocalDescription()
	if local == nil || local.SDP == "" {
		return "", errors.New("WHIP SDP offer is empty")
	}

	requestCtx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, endpoint, strings.NewReader(local.SDP))
	if err != nil {
		return "", errors.New("create WHIP request failed")
	}
	req.Header.Set("Content-Type", "application/sdp")
	req.Header.Set("Accept", "application/sdp")
	client := &http.Client{
		Timeout:       connectTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := client.Do(req)
	if err != nil {
		return "", errors.New("WHIP endpoint request failed")
	}
	answer, readErr := io.ReadAll(io.LimitReader(response.Body, maxSDPBytes+1))
	closeErr := response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		return "", errors.New("WHIP endpoint rejected the SDP offer")
	}
	resource, err := resolveResource(endpoint, response.Header.Get("Location"))
	if err != nil {
		return "", errors.New("WHIP endpoint returned an invalid resource location")
	}
	mediaType, _, mediaTypeErr := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if readErr != nil || closeErr != nil || len(answer) == 0 || len(answer) > maxSDPBytes || mediaTypeErr != nil || mediaType != "application/sdp" {
		deleteResource(resource)
		return "", errors.New("WHIP endpoint returned an invalid SDP answer")
	}
	if err := peer.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: string(answer)}); err != nil {
		deleteResource(resource)
		return "", errors.New("WHIP SDP answer is invalid")
	}

	timer := time.NewTimer(connectTimeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			deleteResource(resource)
			return "", ctx.Err()
		case <-timer.C:
			deleteResource(resource)
			return "", errors.New("WHIP ICE connection timed out")
		case state := <-states:
			switch state {
			case webrtc.PeerConnectionStateConnected:
				return resource, nil
			case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed, webrtc.PeerConnectionStateDisconnected:
				deleteResource(resource)
				return "", errors.New("WHIP ICE connection failed")
			}
		}
	}
}

func publishFrames(ctx context.Context, input *media.Fanout, frames unitFrames, track *webrtc.TrackLocalStaticRTP, packetizer rtp.Packetizer, codec media.Codec, states <-chan webrtc.PeerConnectionState) error {
	waitKeyframe := false
	requested := false
	expired := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case state := <-states:
			if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed || state == webrtc.PeerConnectionStateDisconnected {
				return errors.New("WHIP peer disconnected")
			}
		case frame, ok := <-frames.sub.C:
			if !ok {
				return errors.New("WHIP media subscription closed")
			}
			if ctx.Err() != nil {
				frame.Release()
				return ctx.Err()
			}
			if frame.Expired() {
				frame.Release()
				waitKeyframe, expired = true, true
				if !requested {
					input.RequestKeyframe()
					requested = true
				}
				continue
			}
			unit := frame.Unit
			if frame.Discontinuity || frame.RecoveryRequired || expired {
				waitKeyframe = true
				expired = false
			}
			if unit == nil || !unit.IsVideo() {
				frame.Release()
				continue
			}
			if unit.Codec != codec {
				frame.Release()
				return errors.New("WHIP video codec changed")
			}
			if waitKeyframe {
				if !hasParameterizedIDR(*unit) {
					frame.Release()
					if !requested {
						input.RequestKeyframe()
						requested = true
					}
					continue
				}
				waitKeyframe = false
				requested = false
			}
			if err := writeAccessUnit(track, packetizer, *unit); err != nil {
				frame.Release()
				return errors.New("write WHIP H.264 media failed")
			}
			frame.Release()
		}
	}
}

func writeAccessUnit(track *webrtc.TrackLocalStaticRTP, packetizer rtp.Packetizer, unit media.AccessUnit) error {
	if unit.Codec != media.CodecH264 || len(unit.NALUs) == 0 {
		return errors.New("WHIP requires a non-empty H.264 access unit")
	}
	if accessUnitSize(unit) > maxAccessUnitSize {
		return errors.New("WHIP H.264 access unit exceeds the 8 MiB limit")
	}
	packets := packetizer.Packetize(unit.AnnexB(), 1)
	if len(packets) == 0 {
		return errors.New("empty H.264 packetization")
	}
	for _, packet := range packets {
		packet.Timestamp = uint32(unit.PTS90k)
		if err := track.WriteRTP(packet); err != nil {
			return err
		}
	}
	return nil
}

func hasParameterizedIDR(unit media.AccessUnit) bool {
	if unit.Codec != media.CodecH264 || !unit.Random {
		return false
	}
	var sps, pps, idr bool
	for _, nalu := range unit.NALUs {
		if len(nalu) == 0 {
			continue
		}
		switch nalu[0] & 0x1f {
		case 5:
			idr = true
		case 7:
			sps = true
		case 8:
			pps = true
		}
	}
	return sps && pps && idr
}

func profileLevelID(unit media.AccessUnit) (string, error) {
	for _, nalu := range unit.NALUs {
		if len(nalu) >= 4 && nalu[0]&0x1f == 7 {
			return fmt.Sprintf("%02x%02x%02x", nalu[1], nalu[2], nalu[3]), nil
		}
	}
	return "", errors.New("WHIP keyframe is missing a usable H.264 SPS")
}

func accessUnitSize(unit media.AccessUnit) int {
	size := 0
	for _, nalu := range unit.NALUs {
		size += len(nalu) + 4
	}
	return size
}

func cloneUnit(unit media.AccessUnit) (media.AccessUnit, bool) {
	if accessUnitSize(unit) > maxAccessUnitSize {
		return media.AccessUnit{}, false
	}
	original := unit.NALUs
	unit.NALUs = make([][]byte, len(unit.NALUs))
	for i, nalu := range original {
		unit.NALUs[i] = append([]byte(nil), nalu...)
	}
	return unit, true
}

func resolveResource(endpoint, location string) (string, error) {
	if location == "" {
		return "", errors.New("missing WHIP Location header")
	}
	base, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	resource, err := base.Parse(location)
	if err != nil || resource.User != nil || resource.Fragment != "" || !strings.EqualFold(resource.Scheme, base.Scheme) || !strings.EqualFold(resource.Host, base.Host) {
		return "", errors.New("WHIP resource must use the endpoint origin")
	}
	return resource.String(), nil
}

func deleteResource(resource string) {
	if resource == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), deleteTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, resource, nil)
	if err != nil {
		return
	}
	client := &http.Client{Timeout: deleteTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		_ = response.Body.Close()
	}
}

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
				frame.Discontinuity, frame.RecoveryRequired = true, true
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
