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
	t.Cleanup(fake.server.Close)
	return fake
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

func TestWHIPPublishesH265AndG711AudioAtSourceTimestamps(t *testing.T) {
	for _, test := range []struct {
		codec media.Codec
		mime  string
	}{{media.CodecG711A, webrtc.MimeTypePCMA}, {media.CodecG711U, webrtc.MimeTypePCMU}} {
		t.Run(string(test.codec), func(t *testing.T) {
			fake := newFakeWHIP(t)
			input := media.NewFanout(32)
			input.SetAudioFormat(test.codec, 8000, 1)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- publishOnce(ctx, input, fake.server.URL+"/whip") }()
			waitFor(t, 3*time.Second, input.UnitsActive)
			input.PublishUnit(h264Keyframe(90000, 64))
			select {
			case offer := <-fake.requestSDP:
				if !strings.Contains(offer, "m=video") || !strings.Contains(offer, "m=audio") || !strings.Contains(offer, strings.TrimPrefix(test.mime, "audio/")+"/8000") {
					t.Fatalf("WHIP offer omitted video or selected G.711 media %s offer=%s", test.mime, offer)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("WHIP endpoint did not receive a G.711 offer")
			}
			select {
			case <-fake.packets:
			case <-time.After(5 * time.Second):
				t.Fatal("fake peer did not receive the initial H.264 random access frame")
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
	go func() { done <- publishOnce(ctx, input, fake.server.URL+"/whip") }()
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
	go func() { done <- publishOnce(ctx, input, fake.server.URL+"/whip") }()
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
