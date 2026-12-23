//go:build !lite && !liteweb

// Package whipout publishes H.264 or H.265 video, with optional G.711 audio,
// to a WHIP endpoint. The endpoint must negotiate the source codec.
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

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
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
		if frame.Unit != nil && hasParameterizedRandomAccess(*frame.Unit) {
			first, available = cloneUnit(*frame.Unit)
			frame.Release()
			if !available {
				return errors.New("WHIP video access unit exceeds the 8 MiB limit")
			}
			break
		}
		frame.Release()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	videoCapability, err := videoCapability(first)
	if err != nil {
		return err
	}
	audioCodec, audioRate, audioChannels := input.AudioFormat()
	if audioCodec != "" && (audioRate != 8000 || audioChannels != 1 || audioCodec != media.CodecG711A && audioCodec != media.CodecG711U) {
		return errors.New("WHIP audio requires mono G.711 at 8 kHz")
	}
	codecParameters := []webrtc.RTPCodecParameters{{RTPCodecCapability: videoCapability, PayloadType: 96}}
	if audioCodec != "" {
		mimeType := webrtc.MimeTypePCMA
		payloadType := webrtc.PayloadType(8)
		if audioCodec == media.CodecG711U {
			mimeType = webrtc.MimeTypePCMU
			payloadType = 0
		}
		codecParameters = append(codecParameters, webrtc.RTPCodecParameters{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: mimeType, ClockRate: 8000, Channels: 1}, PayloadType: payloadType})
	}
	peer, err := newPeerConnection(endpoint, codecParameters...)
	if err != nil {
		return errors.New("create WHIP WebRTC peer failed")
	}
	var resource string
	var rtcpDone <-chan struct{}
	var audioRTCPDone <-chan struct{}
	defer func() {
		if resource != "" {
			deleteResource(resource)
		}
		_ = peer.Close()
		if rtcpDone != nil {
			<-rtcpDone
		}
		if audioRTCPDone != nil {
			<-audioRTCPDone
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

	track, err := webrtc.NewTrackLocalStaticRTP(videoCapability, "video", "streambridge")
	if err != nil {
		return errors.New("create WHIP video track failed")
	}
	sender, err := peer.AddTrack(track)
	if err != nil {
		return errors.New("add WHIP video track failed")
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
	packetizer := videoPacketizer(first.Codec)
	var audioTrack *webrtc.TrackLocalStaticRTP
	var audioPacketizer rtp.Packetizer
	if audioCodec != "" {
		mimeType := webrtc.MimeTypePCMA
		payloadType := uint8(8)
		if audioCodec == media.CodecG711U {
			mimeType = webrtc.MimeTypePCMU
			payloadType = 0
		}
		audioTrack, err = webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{
			MimeType: mimeType, ClockRate: 8000, Channels: 1,
		}, "audio", "streambridge")
		if err != nil {
			return errors.New("create WHIP G.711 track failed")
		}
		audioSender, addErr := peer.AddTrack(audioTrack)
		if addErr != nil {
			return errors.New("add WHIP G.711 track failed")
		}
		audioRTCPFinished := make(chan struct{})
		audioRTCPDone = audioRTCPFinished
		go func() {
			defer close(audioRTCPFinished)
			for {
				if _, _, readErr := audioSender.ReadRTCP(); readErr != nil {
					return
				}
			}
		}()
		audioPacketizer = rtp.NewPacketizer(rtpMTU, payloadType, 0, &codecs.G711Payloader{}, rtp.NewRandomSequencer(), 8000)
	}
	resource, err = negotiate(ctx, peer, states, endpoint)
	if err != nil {
		return err
	}
	if err := writeAccessUnit(track, packetizer, first); err != nil {
		return errors.New("write first WHIP keyframe failed")
	}
	return publishFrames(ctx, input, frames, track, packetizer, first.Codec, audioTrack, audioPacketizer, audioCodec, states)
}

func videoPacketizer(codec media.Codec) rtp.Packetizer {
	if codec == media.CodecH265 {
		return rtp.NewPacketizer(rtpMTU, 96, 0, &codecs.H265Payloader{}, rtp.NewRandomSequencer(), 90000)
	}
	return rtp.NewPacketizer(rtpMTU, 96, 0, &codecs.H264Payloader{}, rtp.NewRandomSequencer(), 90000)
}

func newPeerConnection(endpoint string, codecsForPeer ...webrtc.RTPCodecParameters) (*webrtc.PeerConnection, error) {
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
	options := []func(*webrtc.API){webrtc.WithSettingEngine(settings)}
	if len(codecsForPeer) != 0 {
		engine := &webrtc.MediaEngine{}
		for _, codec := range codecsForPeer {
			kind := webrtc.RTPCodecTypeVideo
			if strings.HasPrefix(strings.ToLower(codec.MimeType), "audio/") {
				kind = webrtc.RTPCodecTypeAudio
			}
			if err := engine.RegisterCodec(codec, kind); err != nil {
				return nil, errors.New("register WHIP codec failed")
			}
		}
		options = append(options, webrtc.WithMediaEngine(engine))
	}
	api := webrtc.NewAPI(options...)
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

func publishFrames(ctx context.Context, input *media.Fanout, frames unitFrames, track *webrtc.TrackLocalStaticRTP, packetizer rtp.Packetizer, codec media.Codec, audioTrack *webrtc.TrackLocalStaticRTP, audioPacketizer rtp.Packetizer, audioCodec media.Codec, states <-chan webrtc.PeerConnectionState) error {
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
				expired = true
				if !requested {
					input.RequestKeyframe()
					requested = true
				}
				continue
			}
			unit := frame.Unit
			if unit == nil {
				frame.Release()
				continue
			}
			if unit.IsAudio() {
				if audioTrack == nil || unit.Codec != audioCodec {
					frame.Release()
					return errors.New("WHIP audio codec does not match the negotiated G.711 track")
				}
				if err := writeAudioUnit(audioTrack, audioPacketizer, *unit); err != nil {
					frame.Release()
					return errors.New("write WHIP G.711 media failed")
				}
				frame.Release()
				continue
			}
			if !unit.IsVideo() {
				frame.Release()
				continue
			}
			if unit.Codec != codec {
				frame.Release()
				return errors.New("WHIP video codec changed")
			}
			if waitKeyframe {
				if !hasParameterizedRandomAccess(*unit) {
					frame.Release()
					if !requested {
						input.RequestKeyframe()
						requested = true
					}
					continue
				}
				if frame.Discontinuity || frame.RecoveryRequired || expired {
					waitKeyframe = true
					expired = false
				}
				waitKeyframe = false
				requested = false
			}
			if err := writeAccessUnit(track, packetizer, *unit); err != nil {
				frame.Release()
				return errors.New("write WHIP video media failed")
			}
			frame.Release()
		}
	}
}

func writeAccessUnit(track *webrtc.TrackLocalStaticRTP, packetizer rtp.Packetizer, unit media.AccessUnit) error {
	if !unit.IsVideo() || len(unit.NALUs) == 0 {
		return errors.New("WHIP requires a non-empty H.264 or H.265 access unit")
	}
	if accessUnitSize(unit) > maxAccessUnitSize {
		return errors.New("WHIP video access unit exceeds the 8 MiB limit")
	}
	for _, nalu := range unit.NALUs {
		if len(nalu) == 0 || unit.Codec == media.CodecH265 && len(nalu) < 2 {
			return errors.New("WHIP access unit contains a truncated NAL unit")
		}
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

func writeAudioUnit(track *webrtc.TrackLocalStaticRTP, packetizer rtp.Packetizer, unit media.AccessUnit) error {
	if !unit.IsAudio() || unit.PTS90k < 0 || len(unit.Payload) == 0 || len(unit.Payload) > maxAccessUnitSize {
		return errors.New("invalid or oversized G.711 access unit")
	}
	timestamp, err := timestamp90kTo8k(unit.PTS90k)
	if err != nil {
		return err
	}
	packets := packetizer.Packetize(unit.Payload, uint32(len(unit.Payload)))
	if len(packets) == 0 {
		return errors.New("empty G.711 packetization")
	}
	for _, packet := range packets {
		packet.Timestamp = timestamp
		if err := track.WriteRTP(packet); err != nil {
			return err
		}
		timestamp += uint32(len(packet.Payload))
	}
	return nil
}

func timestamp90kTo8k(timestamp int64) (uint32, error) {
	if timestamp < 0 {
		return 0, errors.New("WHIP audio timestamp is negative")
	}
	seconds, remainder := timestamp/90000, timestamp%90000
	return uint32(seconds*8000 + (remainder*8000+45000)/90000), nil
}

func hasParameterizedRandomAccess(unit media.AccessUnit) bool {
	if !unit.IsVideo() || !unit.Random {
		return false
	}
	var vps, sps, pps, randomAccess bool
	for _, nalu := range unit.NALUs {
		if len(nalu) == 0 || unit.Codec == media.CodecH265 && len(nalu) < 2 {
			continue
		}
		if unit.Codec == media.CodecH264 {
			switch nalu[0] & 0x1f {
			case 5:
				randomAccess = true
			case 7:
				sps = true
			case 8:
				pps = true
			}
			continue
		}
		switch nalu[0] >> 1 & 0x3f {
		case 16, 17, 18, 19, 20, 21:
			randomAccess = true
		case 32:
			vps = true
		case 33:
			sps = true
		case 34:
			pps = true
		}
	}
	return sps && pps && randomAccess && (unit.Codec != media.CodecH265 || vps)
}

func videoCapability(unit media.AccessUnit) (webrtc.RTPCodecCapability, error) {
	if !unit.IsVideo() {
		return webrtc.RTPCodecCapability{}, errors.New("WHIP requires H.264 or H.265 video")
	}
	if unit.Codec == media.CodecH265 {
		var spsData []byte
		for _, nalu := range unit.NALUs {
			if len(nalu) >= 2 && nalu[0]>>1&0x3f == 33 {
				spsData = nalu
				break
			}
		}
		var parsed h265.SPS
		if spsData == nil || parsed.Unmarshal(spsData) != nil {
			return webrtc.RTPCodecCapability{}, errors.New("WHIP H.265 keyframe is missing a valid SPS")
		}
		profile := parsed.ProfileTierLevel.GeneralProfileIdc
		tier := 0
		if parsed.ProfileTierLevel.GeneralTierFlag != 0 {
			tier = 1
		}
		if parsed.ProfileTierLevel.GeneralProfileSpace != 0 {
			return webrtc.RTPCodecCapability{}, errors.New("WHIP H.265 profile space is unsupported")
		}
		fmtp := fmt.Sprintf("profile-id=%d;tier-flag=%d;level-id=%d;tx-mode=SRST", profile, tier, parsed.ProfileTierLevel.GeneralLevelIdc)
		capability := webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH265, ClockRate: 90000, SDPFmtpLine: fmtp}
		return capability, nil
	}
	profile, err := h264ProfileLevelID(unit)
	if err != nil {
		return webrtc.RTPCodecCapability{}, err
	}
	return webrtc.RTPCodecCapability{
		MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
		SDPFmtpLine: "packetization-mode=1;level-asymmetry-allowed=1;profile-level-id=" + profile,
	}, nil
}

func h264ProfileLevelID(unit media.AccessUnit) (string, error) {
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
