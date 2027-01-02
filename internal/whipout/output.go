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

	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph265"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/ice/v4"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"

	"streambridge/internal/media"
)

const (
	initialRetry      = 250 * time.Millisecond
	connectTimeout    = 15 * time.Second
	deleteTimeout     = 3 * time.Second
	maxSDPBytes       = 64 << 10
	maxAccessUnitSize = 8 << 20
	rtpMTU            = 1200
)

// Output owns one reconnecting WHIP publisher. Close waits until its WebRTC
// peer, HTTP requests and media subscription have been released.
type Output struct {
	*media.PublisherInput
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// Start begins one WHIP publisher. WHIP is HTTP-based WebRTC ingestion. The
// URL may contain server-specific query parameters, which callers should
// inject through an environment variable. Errors never include the URL.
func Start(parent context.Context, input *media.Fanout, endpoint string) (*Output, error) {
	start, err := Prepare(parent, input, endpoint, "")
	if err != nil {
		return nil, err
	}
	return start(), nil
}

// Prepare validates a publisher without opening a connection or consuming
// media. Call the returned function once when the input graph is committed.
func Prepare(parent context.Context, input *media.Fanout, endpoint, id string) (func() *Output, error) {
	if parent == nil || input == nil {
		return nil, errors.New("WHIP output requires a context and media input")
	}
	if err := ValidateURL(endpoint); err != nil {
		return nil, err
	}
	return func() *Output {
		ctx, cancel := context.WithCancel(parent)
		output := &Output{PublisherInput: media.NewLivePublisher(input, "whip", id), cancel: cancel, done: make(chan struct{})}
		go func() {
			defer close(output.done)
			output.Run(ctx, initialRetry, openWHIP(endpoint, output.RequestKeyframe))
		}()
		return output
	}, nil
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

type session struct {
	peer                   *webrtc.PeerConnection
	resource               string
	videoCapability        webrtc.RTPCodecCapability
	videoCodec, audioCodec media.Codec
	video, audio           *webrtc.TrackLocalStaticRTP
	videoRTP               videoEncoder
	audioRTP               rtp.Packetizer
	requestKeyframe        func()
	disconnected           chan struct{}
	rtcp                   sync.WaitGroup
}

func (s *session) Done() <-chan struct{} { return s.disconnected }

func (s *session) Close() {
	_ = s.peer.Close()
	s.rtcp.Wait()
	deleteResource(s.resource)
}

func (s *session) Compatible(input *media.Fanout, unit media.AccessUnit) bool {
	codec, rate, channels := input.AudioFormat()
	if unit.Codec != s.videoCodec || codec != s.audioCodec || codec != "" && (rate != 8000 || channels != 1) {
		return false
	}
	capability, err := videoCapability(unit)
	return err == nil && s.videoCapability.SDPFmtpLine == capability.SDPFmtpLine
}

func (s *session) Send(unit media.AccessUnit, guard media.PublicationGuard) error {
	if unit.IsAudio() {
		if s.audio == nil || unit.Codec != s.audioCodec {
			return errors.New("WHIP audio track changed")
		}
		return writeAudioUnit(s.audio, s.audioRTP, unit, guard)
	}
	if unit.Codec != s.videoCodec {
		return errors.New("WHIP video codec changed")
	}
	return writeAccessUnit(s.video, s.videoRTP, unit, guard)
}

func (s *session) addTrack(codec webrtc.RTPCodecCapability, id string) (*webrtc.TrackLocalStaticRTP, error) {
	track, err := webrtc.NewTrackLocalStaticRTP(codec, id, "streambridge")
	if err != nil {
		return nil, errors.New("create WHIP track failed")
	}
	transceiver, err := s.peer.AddTransceiverFromTrack(track, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
	if err != nil {
		return nil, errors.New("add WHIP track failed")
	}
	sender := transceiver.Sender()
	s.rtcp.Go(func() {
		for {
			packets, _, err := sender.ReadRTCP()
			if err != nil {
				return
			}
			if id == "video" {
				for _, packet := range packets {
					switch packet.(type) {
					case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
						s.requestKeyframe()
					}
				}
			}
		}
	})
	return track, nil
}

func openWHIP(endpoint string, requestKeyframe func()) media.OpenSender {
	return func(ctx context.Context, input *media.Fanout, first media.AccessUnit) (media.UnitSender, error) {
		return openSession(ctx, input, first, endpoint, requestKeyframe)
	}
}

func openSession(ctx context.Context, input *media.Fanout, first media.AccessUnit, endpoint string, requestKeyframe func()) (*session, error) {
	videoCapability, err := videoCapability(first)
	if err != nil {
		return nil, err
	}
	audioCodec, audioRate, audioChannels := input.AudioFormat()
	if audioCodec != "" && (audioRate != 8000 || audioChannels != 1 || audioCodec != media.CodecG711A && audioCodec != media.CodecG711U) {
		return nil, errors.New("WHIP audio requires mono G.711 at 8 kHz")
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
		return nil, errors.New("create WHIP WebRTC peer failed")
	}
	s := &session{peer: peer, videoCodec: first.Codec, audioCodec: audioCodec, videoCapability: videoCapability, disconnected: make(chan struct{}), requestKeyframe: requestKeyframe}
	states := make(chan webrtc.PeerConnectionState, 8)
	var disconnected sync.Once
	peer.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed, webrtc.PeerConnectionStateDisconnected:
			disconnected.Do(func() { close(s.disconnected) })
		}
		select {
		case states <- state:
		default:
		}
	})
	s.video, err = s.addTrack(videoCapability, "video")
	if err != nil {
		s.Close()
		return nil, err
	}
	s.videoRTP, err = videoPacketizer(first.Codec)
	if err != nil {
		s.Close()
		return nil, err
	}
	if audioCodec != "" {
		audio := codecParameters[1]
		s.audio, err = s.addTrack(audio.RTPCodecCapability, "audio")
		if err != nil {
			s.Close()
			return nil, err
		}
		s.audioRTP = rtp.NewPacketizer(rtpMTU, uint8(audio.PayloadType), 0, &codecs.G711Payloader{}, rtp.NewRandomSequencer(), 8000)
	}
	s.resource, err = negotiate(ctx, peer, states, endpoint)
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

type videoEncoder interface {
	Encode([][]byte) ([]*rtp.Packet, error)
}

// Reuse the RTSP encoder's direct NALU input. It borrows small payloads and
// batches large fragments without an Annex B copy or a per-fragment buffer.
func videoPacketizer(codec media.Codec) (videoEncoder, error) {
	const maxPayload = rtpMTU - 12 // RTP header
	if codec == media.CodecH265 {
		encoder := &rtph265.Encoder{PayloadType: 96, PayloadMaxSize: maxPayload}
		return encoder, encoder.Init()
	}
	encoder := &rtph264.Encoder{PayloadType: 96, PayloadMaxSize: maxPayload, PacketizationMode: 1}
	return encoder, encoder.Init()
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

func writeAccessUnit(track *webrtc.TrackLocalStaticRTP, packetizer videoEncoder, unit media.AccessUnit, guard media.PublicationGuard) error {
	// UnitGate has checked NALU sizes, headers and the 8 MiB AU budget.
	packets, err := packetizer.Encode(unit.NALUs)
	if err != nil {
		return err
	}
	for _, packet := range packets {
		if !guard.Current() {
			return media.ErrPublicationSuperseded
		}
		packet.Timestamp = uint32(unit.PTS90k)
		if err := track.WriteRTP(packet); err != nil {
			return err
		}
	}
	return nil
}

func writeAudioUnit(track *webrtc.TrackLocalStaticRTP, packetizer rtp.Packetizer, unit media.AccessUnit, guard media.PublicationGuard) error {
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
		if !guard.Current() {
			return media.ErrPublicationSuperseded
		}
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
