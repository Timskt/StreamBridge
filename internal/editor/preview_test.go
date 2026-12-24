package editor

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yapingcat/gomedia/go-mpeg2"

	"streambridge/internal/media"
)

func previewFrame(t *testing.T, unit media.AccessUnit) media.PSFrame {
	t.Helper()
	codec := unit.Codec
	if unit.IsAudio() {
		codec = media.CodecH264
	}
	mux, err := media.NewProgramMuxer(codec, media.CodecG711A)
	if err != nil {
		t.Fatal(err)
	}
	frames, err := mux.Mux(unit)
	if err != nil || len(frames) != 1 || frames[0].Codec != unit.Codec {
		t.Fatalf("muxed %d frames: %v", len(frames), err)
	}
	return frames[0]
}

func TestPreviewAnnexB(t *testing.T) {
	for _, tc := range []struct {
		codec  media.Codec
		prefix []byte
		nalu   byte
		id     byte
	}{{media.CodecH264, mpeg2.H264_AUD_NALU, 0x65, 1}, {media.CodecH265, mpeg2.H265_AUD_NALU, 0x26, 2}} {
		// Split the next four-byte Annex B prefix across a PES boundary.
		const maxPayload = 65535 - 13
		first := bytes.Repeat([]byte{tc.nalu}, maxPayload-len(tc.prefix)-6)
		copy(first[42:], []byte{0, 0, 1, 0xe0, 0xff, 0xff})
		unit := media.AccessUnit{Codec: tc.codec, NALUs: [][]byte{first, bytes.Repeat([]byte{tc.nalu, 1}, 80000)}, Random: true, PTS90k: 0xfedcba98}
		frame := previewFrame(t, unit)
		want := append(bytes.Clone(tc.prefix), unit.AnnexB()...)
		parts, size := videoParts(frame.Payload, nil)
		if len(parts) < 3 || size != len(want) || !bytes.Equal(bytes.Join(parts, nil), want) {
			t.Fatalf("%s lost PES data", tc.codec)
		}
		res := previewResponse(t, frame)
		raw := res.Body.Bytes()
		if len(raw) != 10+len(want) || binary.BigEndian.Uint32(raw) != uint32(len(want)) || raw[4] != tc.id || raw[5] != 1 || binary.BigEndian.Uint32(raw[6:]) != uint32(unit.PTS90k) || !bytes.Equal(raw[10:], want) {
			t.Fatalf("%s invalid preview response", tc.codec)
		}
	}
}

type previewRecorder struct {
	*httptest.ResponseRecorder
	t       *testing.T
	armed   bool
	flushes int
}

func (w *previewRecorder) SetWriteDeadline(at time.Time) error {
	w.armed = !at.IsZero()
	if w.armed && !at.After(time.Now()) {
		w.t.Fatal("expired write deadline")
	}
	return nil
}

func (w *previewRecorder) Flush() {
	if !w.armed {
		w.t.Fatal("unbounded flush")
	}
	w.flushes++
	w.ResponseRecorder.Flush()
}

func previewResponse(t *testing.T, frames ...media.PSFrame) *previewRecorder {
	t.Helper()
	ch := make(chan media.PSFrame, len(frames))
	for _, frame := range frames {
		ch <- frame
	}
	close(ch)
	res := &previewRecorder{ResponseRecorder: httptest.NewRecorder(), t: t}
	stops := 0
	streamPreview(res, httptest.NewRequest("GET", "/", nil), media.Subscriber{C: ch, Stop: func() { stops++ }})
	if stops != 1 || res.armed || !res.Flushed || res.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatal("preview did not flush and release the subscription")
	}
	return res
}

func TestPreviewWaitsForRandomAccess(t *testing.T) {
	key := previewFrame(t, media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x65, 0x01}}, Random: true})
	delta := previewFrame(t, media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{0x41, 0x01}}})
	audio := previewFrame(t, media.AccessUnit{Codec: media.CodecG711A, Payload: []byte{0x55}})
	gap := audio
	gap.RecoveryRequired = true
	corrupt := delta
	corrupt.Payload = corrupt.Payload[:len(corrupt.Payload)-1]
	reconnect := delta
	reconnect.Discontinuity = true
	fanout := media.NewLimitedFanout(media.Limits{QueueSize: 1, MaxAge: time.Nanosecond})
	sub := fanout.Subscribe(t.Context())
	defer sub.Stop()
	fanout.Publish(key)
	expired := <-sub.C
	for !expired.Expired() {
		time.Sleep(time.Microsecond)
	}
	for _, drop := range []media.PSFrame{gap, corrupt, reconnect, expired} {
		res := previewResponse(t, delta, key, audio, delta, drop, delta, key)
		if res.flushes != 4 {
			t.Fatalf("got %d flushes, expected headers and 3 frames", res.flushes)
		}
		data := res.Body.Bytes()
		for _, flag := range []byte{1, 0, 1} {
			if len(data) < 10 || data[5] != flag || int(binary.BigEndian.Uint32(data)) > len(data)-10 {
				t.Fatal("incomplete or unexpected frame")
			}
			data = data[10+int(binary.BigEndian.Uint32(data)):]
		}
		if len(data) != 0 {
			t.Fatal("extra frame after recovery")
		}
	}
}

func TestRepeatedPreviewCancellationReleasesFanoutResources(t *testing.T) {
	fanout := media.NewLimitedFanout(media.Limits{QueueSize: 3, MaxSessions: 1})
	mux, err := media.NewProgramMuxer(media.CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	producerCtx, stopProducer := context.WithCancel(t.Context())
	defer stopProducer()
	producerDone := make(chan struct{})
	go func() {
		defer close(producerDone)
		var pts int64
		for producerCtx.Err() == nil {
			keyframe := pts%30000 == 0
			nalu := byte(0x41)
			if keyframe {
				nalu = 0x65
			}
			unit := media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{{nalu, 0x88}}, Random: keyframe, PTS90k: pts, DTS90k: pts}
			if err := mux.MuxAndPublish(unit, fanout); err != nil {
				return
			}
			pts += 3000
			time.Sleep(2 * time.Millisecond)
		}
	}()
	started := make(chan media.Subscriber, 1)
	var activeHandlers atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sub := fanout.Subscribe(r.Context())
		activeHandlers.Add(1)
		defer activeHandlers.Add(-1)
		started <- sub
		streamPreview(w, r, sub)
	}))
	defer server.Close()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	defer client.CloseIdleConnections()
	baseline := runtime.NumGoroutine()
	const cycles = 128
	finalQueued := 0
	for cycle := 0; cycle < cycles; cycle++ {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			cancel()
			t.Fatalf("preview cycle %d request failed: %v", cycle, err)
		}
		sub := <-started
		var frameHeader [10]byte
		if _, err := io.ReadFull(response.Body, frameHeader[:]); err != nil {
			cancel()
			response.Body.Close()
			t.Fatalf("preview cycle %d did not produce a frame header: %v", cycle, err)
		}
		if frameHeader[4] != 1 || frameHeader[5] != 1 {
			cancel()
			response.Body.Close()
			t.Fatalf("preview cycle %d did not begin at an H.264 random-access frame", cycle)
		}
		if !fanout.Active() {
			t.Fatalf("preview cycle %d was not counted active before cancellation", cycle)
		}
		cancel()
		response.Body.Close()
		deadline := time.Now().Add(time.Second)
		for activeHandlers.Load() != 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if activeHandlers.Load() != 0 || fanout.Active() || len(sub.C) != 0 {
			t.Fatalf("preview cycle %d leaked resources: handlers=%d active=%t queued=%d",
				cycle, activeHandlers.Load(), fanout.Active(), len(sub.C))
		}
		finalQueued = len(sub.C)
	}
	stopProducer()
	<-producerDone
	server.Close()
	if fanout.Active() {
		t.Fatal("fanout remained active after all preview requests closed")
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > baseline+3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	final := runtime.NumGoroutine()
	t.Logf("preview cancel cycles=%d final_active=%t final_queued=%d goroutines=%d->%d",
		cycles, fanout.Active(), finalQueued, baseline, final)
	if final > baseline+3 {
		t.Fatalf("goroutines grew after %d canceled previews: %d -> %d", cycles, baseline, final)
	}
}
