package rtspout

import (
	"bytes"
	"errors"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph265"
	"github.com/bluenviron/gortsplib/v5/pkg/headers"
	"github.com/pion/rtp"
	"streambridge/internal/config"
	"streambridge/internal/media"
)

type testReader struct {
	client  *gortsplib.Client
	packets chan *rtp.Packet
	decoder interface {
		Decode(*rtp.Packet) ([][]byte, error)
	}
	last *rtp.Packet
}

func setupReader(t *testing.T, port int, videoOnly bool) *testReader {
	t.Helper()
	c, err := newClient(port)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	desc, _, err := c.Describe(testURL(port, "/live", "viewer", "correct"))
	if err != nil {
		t.Fatal(err)
	}
	return setupDescribedReader(t, c, desc, videoOnly)
}

func setupDescribedReader(t *testing.T, c *gortsplib.Client, desc *description.Session, videoOnly bool) *testReader {
	t.Helper()
	var err error
	r := &testReader{client: c, packets: make(chan *rtp.Packet, 64)}
	switch f := desc.Medias[0].Formats[0].(type) {
	case *format.H264:
		r.decoder, err = f.CreateDecoder()
	case *format.H265:
		r.decoder, err = f.CreateDecoder()
	default:
		t.Fatalf("unexpected video format %T", f)
	}
	if err != nil {
		t.Fatal(err)
	}
	medias := desc.Medias
	if videoOnly {
		medias = medias[:1]
	}
	if err = c.SetupAll(desc.BaseURL, medias); err != nil {
		t.Fatal(err)
	}
	c.OnPacketRTPAny(func(_ *description.Media, _ format.Format, pkt *rtp.Packet) {
		r.packets <- pkt.Clone()
	})
	return r
}

func (r *testReader) play(t *testing.T, input *media.Fanout) {
	t.Helper()
	before := input.KeyframeEpoch()
	res, err := r.client.Play(nil)
	if err != nil {
		t.Fatal(err)
	}
	var info headers.RTPInfo
	if err := info.Unmarshal(res.Header["RTP-Info"]); err != nil {
		t.Fatal(err)
	}
	for _, track := range info {
		if track.SequenceNumber != nil || track.Timestamp != nil {
			t.Fatal("PLAY predicted the sequence number or timestamp of a future keyframe")
		}
	}
	if input.KeyframeEpoch() <= before {
		t.Fatal("PLAY did not request a fresh keyframe")
	}
	r.last = nil
}

func (r *testReader) expect(t *testing.T, u media.AccessUnit) {
	t.Helper()
	deadline := time.After(time.Second)
	for {
		select {
		case pkt := <-r.packets:
			if u.IsAudio() {
				if pkt.PayloadType != 8 || !bytes.Equal(pkt.Payload, u.Payload) {
					t.Fatal("missing G.711 audio during another reader's PLAY")
				}
				return
			}
			if pkt.PayloadType != 96 || pkt.Timestamp != uint32(u.PTS90k) {
				t.Fatalf("expected video PTS %d, got PT %d timestamp %d", u.PTS90k, pkt.PayloadType, pkt.Timestamp)
			}
			if r.last != nil && (pkt.SequenceNumber != r.last.SequenceNumber+1 || pkt.SSRC != r.last.SSRC) {
				t.Fatalf("RTP discontinuity at PTS %d", u.PTS90k)
			}
			r.last = pkt
			au, err := r.decoder.Decode(pkt)
			if err == rtph264.ErrMorePacketsNeeded || err == rtph265.ErrMorePacketsNeeded {
				continue
			}
			if err != nil || !reflect.DeepEqual(au, u.NALUs) {
				t.Fatalf("incomplete access unit at PTS %d: %v", u.PTS90k, err)
			}
			return
		case <-deadline:
			t.Fatalf("timed out waiting for %s at PTS %d", u.Codec, u.PTS90k)
		}
	}
}

func TestReaderJoinAndResumePreserveExistingPlayback(t *testing.T) {
	for _, codec := range []media.Codec{media.CodecH264, media.CodecH265} {
		t.Run(string(codec), func(t *testing.T) {
			input := media.NewLimitedFanout(media.Limits{QueueSize: 64, MaxSessions: 1})
			input.SetAudioFormat(media.CodecG711A, 8000, 1)
			port := testPort(t)
			server, err := Start(t.Context(), "127.0.0.1:"+strconv.Itoa(port), []Route{{
				Config: config.RTSPOutput{Path: "/live", Username: "viewer", Password: "correct"}, Input: input,
			}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(server.Close)

			// Supply DESCRIBE with parameters, then drive each AU explicitly.
			go func() {
				select {
				case <-input.Changes():
					input.PublishUnit(readerVideo(codec, 0, true))
				case <-t.Context().Done():
				}
			}()
			first := setupReader(t, port, false)
			first.play(t, input)
			publish := func(u media.AccessUnit, readers ...*testReader) {
				t.Helper()
				input.PublishUnit(u)
				for _, reader := range readers {
					reader.expect(t, u)
				}
			}
			publish(readerVideo(codec, 1, true), first)
			publish(readerVideo(codec, 2, false), first)
			second := setupReader(t, port, true)
			for _, index := range []int64{3, 8} {
				if index == 8 {
					if _, err := second.client.Pause(); err != nil {
						t.Fatal(err)
					}
					publish(readerVideo(codec, index-1, false), first)
				}
				second.play(t, input)
				publish(readerVideo(codec, index, false), first)
				publish(media.AccessUnit{Codec: media.CodecG711A, Payload: bytes.Repeat([]byte{byte(index)}, 160), PTS90k: index * 3600}, first)
				publish(readerVideo(codec, index+1, false), first)
				publish(readerVideo(codec, index+2, true), first, second)
				publish(readerVideo(codec, index+3, false), first, second)
			}

			// Switching to individual sends must respect negotiated tracks.
			// The video-only subscriber must not be sent this audio packet.
			third := setupReader(t, port, false)
			third.play(t, input)
			publish(media.AccessUnit{Codec: media.CodecG711A, Payload: []byte{0x7f}, PTS90k: 12 * 3600}, first)
			publish(readerVideo(codec, 12, false), first, second)
			publish(readerVideo(codec, 13, true), first, second, third)

			// A source discontinuity affects all readers. A partial IDR without
			// parameter sets must not end recovery, even when marked random.
			gap := readerVideo(codec, 14, false)
			gap.Discontinuity = true
			input.PublishUnit(gap)
			partial := readerVideo(codec, 15, true)
			partial.NALUs = partial.NALUs[1:]
			input.PublishUnit(partial)
			input.PublishUnit(readerVideo(codec, 16, false))
			publish(readerVideo(codec, 17, true), first, second, third)
			publish(readerVideo(codec, 18, false), first, second, third)
		})
	}
}

type switchingRTPWriter struct {
	packets     []*rtp.Packet
	onFirstSend func()
}

func (w *switchingRTPWriter) WritePacketRTPWithNTP(_ *description.Media, packet *rtp.Packet, _ time.Time) error {
	w.packets = append(w.packets, packet.Clone())
	if len(w.packets) == 1 {
		w.onFirstSend()
	}
	return nil
}

func TestRTPOutputStopsOldAccessUnitAtNextPacket(t *testing.T) {
	input := media.NewFanout(4)
	sub, ok := input.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("subscribe to test rendition")
	}
	defer sub.Stop()
	old := readerVideo(media.CodecH264, 1, true)
	input.PublishUnit(old)
	frame := <-sub.C
	defer frame.Release()
	params, ok := readParameters(input, frame.Unit)
	if !ok {
		t.Fatal("read test video parameters")
	}
	var encoder packetizer
	if err := encoder.init(params); err != nil {
		t.Fatal(err)
	}
	encoded, err := encoder.encode(params, frame.Unit)
	if err != nil || len(encoded.packets) < 2 {
		t.Fatalf("fixture needs a fragmented frame: %d packets, %v", len(encoded.packets), err)
	}
	w := &switchingRTPWriter{onFirstSend: input.Flush}
	output := newTarget(w, params.description().Medias)
	if err := output.write(encoded, sub.PublicationGuard(t.Context(), frame)); !errors.Is(err, media.ErrPublicationSuperseded) {
		t.Fatalf("expected the old RTP frame to stop after its first packet, got %v", err)
	}
	if len(w.packets) != 1 {
		t.Fatalf("submitted %d packets from superseded access unit", len(w.packets))
	}
	fresh := readerVideo(media.CodecH264, 2, true)
	fresh.NALUs[len(fresh.NALUs)-1][1] = 0x42
	input.PublishUnit(fresh)
	replacement := <-sub.C
	defer replacement.Release()
	encoded, err = encoder.encode(params, replacement.Unit)
	if err != nil {
		t.Fatal(err)
	}
	if err := output.write(encoded, sub.PublicationGuard(t.Context(), replacement)); err != nil {
		t.Fatal(err)
	}
	decoder, err := params.videoFormat().(*format.H264).CreateDecoder()
	if err != nil {
		t.Fatal(err)
	}
	for _, packet := range w.packets[1:] {
		if packet.Timestamp != uint32(fresh.PTS90k) {
			t.Fatalf("replacement timestamp %d after RTP cutover", packet.Timestamp)
		}
		actual, err := decoder.Decode(packet)
		if err == rtph264.ErrMorePacketsNeeded {
			continue
		}
		if err != nil || !reflect.DeepEqual(actual, fresh.NALUs) {
			t.Fatalf("replacement IDR is incomplete: %v", err)
		}
		return
	}
	t.Fatal("no complete replacement access unit")
}

func readerVideo(codec media.Codec, index int64, key bool) media.AccessUnit {
	u := media.AccessUnit{Codec: codec, Random: key, PTS90k: index * 3600, DTS90k: index * 3600}
	if codec == media.CodecH264 {
		u.NALUs = [][]byte{{0x41, byte(index)}}
		if key {
			u.NALUs = [][]byte{{0x67, 0x42, 0, 0x1f}, {0x68, 0xce, 6}, {0x65, 0x88}}
		}
	} else {
		u.NALUs = [][]byte{{0x02, 1, byte(index)}}
		if key {
			u.NALUs = [][]byte{{0x40, 1, 0x0c}, {0x42, 1, 1}, {0x44, 1, 0xc1, 0x72, 0xb4, 0x62, 0x40}, {0x26, 1, 0xaf}}
		}
	}
	if key {
		// Split the picture over multiple RTP packets, with fresh parameter
		// sets after the second PLAY so reloading SDP must preserve RTP order.
		if index >= 5 {
			u.NALUs[0] = append(u.NALUs[0], byte(index))
		}
		last := len(u.NALUs) - 1
		u.NALUs[last] = append(u.NALUs[last], bytes.Repeat([]byte{byte(index + 1)}, 4096)...)
	}
	return u
}
