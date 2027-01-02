//go:build !lite && !liteweb

package whipout

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	"streambridge/internal/media"
)

type fakeWHIP struct {
	server     *httptest.Server
	mu         sync.Mutex
	peers      []*webrtc.PeerConnection
	posts      atomic.Int32
	deletes    atomic.Int32
	packets    chan *rtp.Packet
	audio      chan *rtp.Packet
	connected  chan struct{}
	requestSDP chan string
	answerSDP  chan string
	trackCount atomic.Int32
	state      atomic.Value
}

func newFakeWHIP(t *testing.T) *fakeWHIP {
	t.Helper()
	fake := &fakeWHIP{packets: make(chan *rtp.Packet, 256), audio: make(chan *rtp.Packet, 64), connected: make(chan struct{}, 4), requestSDP: make(chan string, 4), answerSDP: make(chan string, 4)}
	fake.server = httptest.NewServer(http.HandlerFunc(fake.handle))
	t.Cleanup(func() {
		fake.server.Close()
		for i := range int(fake.posts.Load()) {
			fake.closePeer(i)
		}
	})
	return fake
}

// NewGatewayReceiver exposes the loopback WHIP peer to the external app test.
func NewGatewayReceiver(t *testing.T) (string, <-chan *rtp.Packet, func() (posts, deletes int32)) {
	fake := newFakeWHIP(t)
	return fake.server.URL + "/whip", fake.packets, func() (int32, int32) { return fake.posts.Load(), fake.deletes.Load() }
}

func (f *fakeWHIP) handle(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		if r.Header.Get("Content-Type") != "application/sdp" || r.Header.Get("Accept") != "application/sdp" {
			http.Error(w, "invalid content type", http.StatusUnsupportedMediaType)
			return
		}
		offer, err := io.ReadAll(io.LimitReader(r.Body, maxSDPBytes+1))
		_ = r.Body.Close()
		if err != nil || len(offer) == 0 || len(offer) > maxSDPBytes {
			http.Error(w, "invalid offer", http.StatusBadRequest)
			return
		}
		f.requestSDP <- string(offer)
		peer, err := newPeerConnection(f.server.URL)
		if err != nil {
			http.Error(w, "peer creation failed", http.StatusInternalServerError)
			return
		}
		peer.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
			f.trackCount.Add(1)
			for {
				packet, _, readErr := track.ReadRTP()
				if readErr != nil {
					return
				}
				clone := *packet
				clone.Payload = append([]byte(nil), packet.Payload...)
				destination := f.packets
				if track.Kind() == webrtc.RTPCodecTypeAudio {
					destination = f.audio
				}
				select {
				case destination <- &clone:
				default:
				}
			}
		})
		peer.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
			f.state.Store(state.String())
			if state == webrtc.PeerConnectionStateConnected {
				select {
				case f.connected <- struct{}{}:
				default:
				}
			}
		})
		if _, err := peer.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
			_ = peer.Close()
			http.Error(w, "transceiver creation failed", http.StatusInternalServerError)
			return
		}
		if _, err := peer.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
			_ = peer.Close()
			http.Error(w, "audio transceiver creation failed", http.StatusInternalServerError)
			return
		}
		if err := peer.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: string(offer)}); err != nil {
			_ = peer.Close()
			http.Error(w, "offer rejected", http.StatusBadRequest)
			return
		}
		answer, err := peer.CreateAnswer(nil)
		if err != nil {
			_ = peer.Close()
			http.Error(w, "answer creation failed", http.StatusInternalServerError)
			return
		}
		gathered := webrtc.GatheringCompletePromise(peer)
		if err := peer.SetLocalDescription(answer); err != nil {
			_ = peer.Close()
			http.Error(w, "answer setup failed", http.StatusInternalServerError)
			return
		}
		select {
		case <-gathered:
		case <-r.Context().Done():
			_ = peer.Close()
			return
		case <-time.After(connectTimeout):
			_ = peer.Close()
			http.Error(w, "gathering timeout", http.StatusGatewayTimeout)
			return
		}
		f.mu.Lock()
		f.peers = append(f.peers, peer)
		index := len(f.peers)
		f.mu.Unlock()
		f.posts.Add(1)
		f.answerSDP <- peer.LocalDescription().SDP
		w.Header().Set("Content-Type", "application/sdp")
		w.Header().Set("Location", "/resource/"+strconv.Itoa(index))
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, peer.LocalDescription().SDP)
	case http.MethodDelete:
		f.deletes.Add(1)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodOptions:
		w.Header().Set("Accept-Post", "application/sdp")
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func TestWHIPPublishesH264AndH265WithG711AtSourceTimestamps(t *testing.T) {
	for _, test := range []struct {
		video media.Codec
		codec media.Codec
		mime  string
	}{
		{media.CodecH264, media.CodecG711A, webrtc.MimeTypePCMA},
		{media.CodecH264, media.CodecG711U, webrtc.MimeTypePCMU},
		{media.CodecH265, media.CodecG711A, webrtc.MimeTypePCMA},
		{media.CodecH265, media.CodecG711U, webrtc.MimeTypePCMU},
	} {
		t.Run(string(test.video)+"/"+string(test.codec), func(t *testing.T) {
			fake := newFakeWHIP(t)
			input := media.NewFanout(32)
			input.SetAudioFormat(test.codec, 8000, 1)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- media.NewPublisherInput(input).Publish(ctx, openWHIP(fake.server.URL+"/whip", input.RequestKeyframe))
			}()
			waitFor(t, 3*time.Second, input.UnitsActive)
			key := h264Keyframe(90000, 64)
			if test.video == media.CodecH265 {
				key = h265Keyframe(90000)
			}
			input.PublishUnit(key)
			select {
			case offer := <-fake.requestSDP:
				if !strings.Contains(offer, string(test.video)+"/90000") || !strings.Contains(offer, "m=audio") || !strings.Contains(offer, strings.TrimPrefix(test.mime, "audio/")+"/8000") || strings.Count(offer, "a=sendonly") != 2 {
					t.Fatalf("WHIP offer omitted send-only video or G.711 media %s", test.mime)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("WHIP endpoint did not receive a G.711 offer")
			}
			select {
			case <-fake.packets:
			case <-time.After(5 * time.Second):
				t.Fatal("fake peer did not receive the initial random access frame")
			}
			payload := bytes.Repeat([]byte{0xd5}, 160)
			input.PublishUnit(media.AccessUnit{Codec: test.codec, Payload: payload, PTS90k: 112500, DTS90k: 112500})
			select {
			case packet := <-fake.audio:
				if packet.Timestamp != 10000 || packet.PayloadType != map[media.Codec]uint8{media.CodecG711A: 8, media.CodecG711U: 0}[test.codec] || !bytes.Equal(packet.Payload, payload) {
					t.Fatalf("unexpected G.711 RTP packet timestamp=%d payload-type=%d payload-len=%d", packet.Timestamp, packet.PayloadType, len(packet.Payload))
				}
			case <-time.After(5 * time.Second):
				t.Fatal("fake peer did not receive the G.711 audio packet")
			}
			if !fake.closePeer(0) {
				cancel()
				t.Fatal("fake receiver has no peer connection")
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				cancel()
				t.Fatal("WHIP publisher did not stop after receiver disconnect")
			}
			waitFor(t, 3*time.Second, func() bool { return fake.deletes.Load() == 1 && !input.UnitsActive() })
		})
	}
}

func TestWHIPPublishesH265MainProfileKeyframe(t *testing.T) {
	fake := newFakeWHIP(t)
	input := media.NewFanout(32)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- media.NewPublisherInput(input).Publish(ctx, openWHIP(fake.server.URL+"/whip", input.RequestKeyframe))
	}()
	waitFor(t, 3*time.Second, input.UnitsActive)
	input.PublishUnit(h265Keyframe(90000))
	select {
	case offer := <-fake.requestSDP:
		if !strings.Contains(offer, "H265/90000") {
			t.Fatalf("WHIP offer did not select H.265 video offer=%q", offer)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WHIP endpoint did not receive an H.265 offer")
	}
	select {
	case packet := <-fake.packets:
		if packet.Timestamp != 90000 {
			t.Fatalf("H.265 RTP timestamp = %d, expected 90000", packet.Timestamp)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fake peer did not receive the H.265 random access frame")
	}
	if !fake.closePeer(0) {
		cancel()
		t.Fatal("fake receiver has no peer connection")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("WHIP publisher did not stop after receiver disconnect")
	}
	waitFor(t, 3*time.Second, func() bool { return fake.deletes.Load() == 1 && !input.UnitsActive() })
}

func (f *fakeWHIP) closePeer(index int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if index < 0 || index >= len(f.peers) {
		return false
	}
	_ = f.peers[index].Close()
	return true
}

func TestWHIPPublishesParameterizedH264AndDeletesResource(t *testing.T) {
	fake := newFakeWHIP(t)
	input := media.NewFanout(32)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- media.NewPublisherInput(input).Publish(ctx, openWHIP(fake.server.URL+"/whip", input.RequestKeyframe))
	}()
	waitFor(t, 3*time.Second, input.UnitsActive)
	input.PublishUnit(h264Keyframe(90000, 3000))
	offerSDP := ""
	select {
	case offer := <-fake.requestSDP:
		offerSDP = offer
		if !strings.Contains(offer, "m=video") || !strings.Contains(offer, "H264/90000") {
			t.Fatal("WHIP offer omitted the negotiated H.264 video media")
		}
	case <-time.After(5 * time.Second):
		select {
		case err := <-done:
			t.Fatalf("WHIP publisher stopped before the offer: %v", err)
		default:
			t.Fatal("WHIP endpoint did not receive an SDP offer")
		}
	}
	var first *rtp.Packet
	var last *rtp.Packet
	deadline := time.After(5 * time.Second)
	for last == nil || !last.Marker {
		select {
		case packet := <-fake.packets:
			if first == nil {
				first = packet
			}
			last = packet
		case <-deadline:
			answer := ""
			select {
			case answer = <-fake.answerSDP:
			default:
			}
			t.Fatalf("WHIP receiver did not receive the fragmented H.264 keyframe (tracks=%d state=%v offerCandidates=%v answerCandidates=%v)", fake.trackCount.Load(), fake.state.Load(), candidateLines(offerSDP), candidateLines(answer))
		}
	}
	if first.Timestamp != 90000 || first.SequenceNumber == last.SequenceNumber || !last.Marker || fake.posts.Load() != 1 {
		t.Fatalf("unexpected RTP output: first=%+v last=%+v posts=%d", first.Header, last.Header, fake.posts.Load())
	}
	if !fake.closePeer(0) {
		cancel()
		t.Fatal("fake receiver has no peer connection")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("WHIP publisher did not stop after receiver disconnect")
	}
	waitFor(t, 3*time.Second, func() bool { return fake.deletes.Load() == 1 && !input.UnitsActive() })
}

func candidateLines(sdp string) []string {
	var candidates []string
	for _, line := range strings.Split(sdp, "\n") {
		if strings.HasPrefix(line, "a=candidate:") {
			candidates = append(candidates, strings.TrimSpace(line))
		}
	}
	return candidates
}

func TestWHIPReconnectsAfterPeerDisconnectAndWaitsForFreshKeyframe(t *testing.T) {
	fake := newFakeWHIP(t)
	input := media.NewFanout(64)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	output, err := Start(ctx, input, fake.server.URL+"/whip")
	if err != nil {
		t.Fatal(err)
	}
	stopPublishing := make(chan struct{})
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		index := 0
		for {
			select {
			case <-stopPublishing:
				return
			case now := <-ticker.C:
				index++
				if index%10 == 1 {
					input.PublishUnit(h264Keyframe(int64(index*3000), 128))
				} else {
					input.PublishUnit(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x41, byte(index)}}, PTS90k: int64(index * 3000), DTS90k: int64(index * 3000), Received: now})
				}
			}
		}
	}()
	defer close(stopPublishing)
	defer output.Close()
	waitFor(t, 5*time.Second, func() bool { return fake.posts.Load() == 1 })
	select {
	case <-fake.connected:
	case <-time.After(5 * time.Second):
		t.Fatal("first WHIP peer did not connect")
	}
	waitFor(t, 5*time.Second, func() bool { return len(fake.packets) > 0 })
	if !fake.closePeer(0) {
		t.Fatal("fake receiver has no first peer connection")
	}
	waitFor(t, 7*time.Second, func() bool { return fake.posts.Load() >= 2 })
	select {
	case <-fake.connected:
	case <-time.After(7 * time.Second):
		t.Fatal("reconnected WHIP peer did not connect")
	}
	waitFor(t, 7*time.Second, func() bool { return fake.deletes.Load() >= 1 && len(fake.packets) > 1 })
	output.Close()
	waitFor(t, 3*time.Second, func() bool { return fake.deletes.Load() >= 2 && !input.UnitsActive() })
}

func TestWHIPRebindKeepsPeerAndRecoversFromVideoLoss(t *testing.T) {
	fake := newFakeWHIP(t)
	first, masked, hevc := media.NewFanout(32), media.NewFanout(32), media.NewFanout(32)
	first.SetAudioFormat(media.CodecG711A, 8000, 1)
	masked.SetAudioFormat(media.CodecG711A, 8000, 1)
	output, err := Start(t.Context(), first, fake.server.URL+"/whip")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	waitFor(t, 2*time.Second, first.UnitsActive)
	when := time.Now()
	key := h264Keyframe(90000, 64)
	key.Received = when
	first.PublishUnit(key)
	var last *rtp.Packet
	receive := func(stamp uint32) {
		t.Helper()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case packet := <-fake.packets:
				if packet.Timestamp != stamp {
					t.Fatalf("WHIP sent stale or misaligned media timestamp %d, want %d", packet.Timestamp, stamp)
				}
				if last != nil && (last.SSRC != packet.SSRC || last.SequenceNumber+1 != packet.SequenceNumber) {
					t.Fatal("WHIP lost packetizer continuity")
				}
				last = packet
				if packet.Marker {
					return
				}
			case <-timer.C:
				t.Fatal("WHIP video frame timed out")
			}
		}
	}
	receive(90000)
	output.ReplaceInput(masked)
	waitFor(t, 2*time.Second, masked.UnitsActive)
	if first.Active() {
		t.Fatal("raw input still active after binding change")
	}
	first.PublishUnit(h264Keyframe(93000, 64))
	masked.PublishUnit(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x41, 1}}, PTS90k: 3000})
	masked.PublishUnit(media.AccessUnit{Codec: media.CodecG711A, Payload: []byte{0xd5}, PTS90k: 1500})
	key = h264Keyframe(0, 64)
	key.Received = when.Add(50 * time.Millisecond)
	key.NALUs[2][3] = 0xef
	masked.PublishUnit(key)
	receive(94500)
	if !bytes.Contains(last.Payload, []byte{0x65, 0x88, 0x84, 0xef}) {
		t.Fatal("replacement IDR content did not reach the same peer")
	}
	oldRequests, newRequests := first.KeyframeEpoch(), masked.KeyframeEpoch()
	fake.mu.Lock()
	peer := fake.peers[0]
	fake.mu.Unlock()
	if err := peer.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: last.SSRC}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return masked.KeyframeEpoch() > newRequests })
	if first.KeyframeEpoch() != oldRequests {
		t.Fatal("PLI reached a retired source")
	}
	masked.PublishUnit(media.AccessUnit{Codec: media.CodecG711A, Payload: []byte{0x51}, PTS90k: 1800})
	select {
	case packet := <-fake.audio:
		if packet.Timestamp != 8560 || !bytes.Equal(packet.Payload, []byte{0x51}) {
			t.Fatalf("stale audio or broken A/V alignment %d %x", packet.Timestamp, packet.Payload)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("WHIP lost its G.711 track")
	}
	masked.PublishUnit(media.AccessUnit{Codec: media.CodecG711A, Payload: []byte{0x52}, PTS90k: 2700, Discontinuity: true})
	masked.PublishUnit(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x41, 2}}, PTS90k: 3600, DTS90k: 3600})
	receive(98100)
	masked.PublishUnit(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x41, 3}}, PTS90k: 7200, DTS90k: 7200, Discontinuity: true})
	masked.PublishUnit(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x41, 4}}, PTS90k: 10800, DTS90k: 10800})
	masked.PublishUnit(media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x65, 5}}, PTS90k: 14400, DTS90k: 14400, Random: true})
	masked.PublishUnit(h264Keyframe(18000, 64))
	receive(112500)
	if fake.posts.Load() != 1 || fake.deletes.Load() != 0 {
		t.Fatal("compatible tracks caused WHIP renegotiation")
	}
	output.ReplaceInput(hevc)
	waitFor(t, 2*time.Second, hevc.UnitsActive)
	last = nil
	hevcKey := h265Keyframe(0)
	hevcKey.Received = time.Time{}
	hevc.PublishUnit(hevcKey)
	receive(112590)
	if fake.posts.Load() != 2 || fake.deletes.Load() != 1 {
		t.Fatal("H.265 track change did not replace the WHIP resource")
	}
	output.Close()
	if masked.Active() || hevc.Active() || fake.deletes.Load() != 2 {
		t.Fatal("WHIP left subscriptions or a live resource behind")
	}
}

func TestValidateWHIPURLAndSameOriginResource(t *testing.T) {
	for _, valid := range []string{"http://127.0.0.1:8080/whip", "https://whip.example.invalid/live?token=opaque"} {
		if err := ValidateURL(valid); err != nil {
			t.Errorf("rejected a valid URL: %v", err)
		}
	}
	for _, invalid := range []string{"", "file:///tmp/whip", "http://user:password@127.0.0.1/whip", "http://127.0.0.1:99999/whip", "http://127.0.0.1/whip#fragment"} {
		if err := ValidateURL(invalid); err == nil || strings.Contains(err.Error(), "password") || strings.Contains(err.Error(), "token") {
			t.Errorf("accepted or disclosed an invalid URL")
		}
	}
	resource, err := resolveResource("https://whip.example.invalid/ingest", "/resource/1")
	if err != nil || resource != "https://whip.example.invalid/resource/1" {
		t.Fatalf("unexpected resource URL %q: %v", resource, err)
	}
	for _, foreign := range []string{"https://attacker.example/steal", "http://whip.example.invalid/resource", "//attacker.example/resource"} {
		if _, err := resolveResource("https://whip.example.invalid/ingest", foreign); err == nil {
			t.Errorf("accepted foreign resource location %q", foreign)
		}
	}
}

func h264Keyframe(pts int64, idrSize int) media.AccessUnit {
	return media.AccessUnit{
		Codec: media.CodecH264, PTS90k: pts, DTS90k: pts, Random: true, Received: time.Now(),
		NALUs: [][]byte{{0x67, 0x42, 0x00, 0x1f}, {0x68, 0xce, 0x06, 0xe2}, append([]byte{0x65, 0x88, 0x84}, bytes.Repeat([]byte{0xaa}, idrSize)...)},
	}
}

func h265Keyframe(pts int64) media.AccessUnit {
	decode := func(value string) []byte {
		data, err := hex.DecodeString(value)
		if err != nil {
			panic(err)
		}
		return data
	}
	return media.AccessUnit{
		Codec: media.CodecH265, PTS90k: pts, DTS90k: pts, Random: true, Received: time.Now(),
		NALUs: [][]byte{
			decode("40010c01ffff01600000030090000003000003001e959809"),
			decode("42010101600000030090000003000003001ea020810596566924caf016808000000300800000030084"),
			decode("4401c172b42240"),
			decode("2801af1380e53251fff24a8ffec2f3c3d770f40085f8"),
		},
	}
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for WHIP state")
}

func BenchmarkWHIPVideoPacketization(b *testing.B) {
	for _, size := range []int{1024, 512 << 10} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			unit := h264Keyframe(90000, size)
			codec, err := videoCapability(unit)
			if err != nil {
				b.Fatal(err)
			}
			// Unbound track isolates packetization from ICE and SRTP.
			track, err := webrtc.NewTrackLocalStaticRTP(codec, "video", "test")
			if err != nil {
				b.Fatal(err)
			}
			encoder, err := videoPacketizer(unit.Codec)
			if err != nil {
				b.Fatal(err)
			}
			input := media.NewFanout(1)
			ctx, cancel := context.WithCancel(b.Context())
			defer cancel()
			sub, ok := input.SubscribeUnits(ctx)
			if !ok {
				b.Fatal("subscribe to benchmark rendition")
			}
			defer sub.Stop()
			input.PublishUnit(unit)
			frame := <-sub.C
			guard := sub.PublicationGuard(ctx, frame)
			frame.Release()
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for b.Loop() {
				if err := writeAccessUnit(track, encoder, unit, guard); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
