package editor

import (
	"bytes"
	"fmt"
	"net/http/httptest"
	"testing"

	"streambridge/internal/media"
)

func TestLiveMJPEGSharing(t *testing.T) {
	s := testEditor(t)
	s.readOnlyCode = "test-reader"
	source := media.NewLimitedFanout(media.Limits{QueueSize: 2, MaxSessions: 8})
	join := func(src *media.Fanout, compact bool, owner string) (*liveDecoder, *liveViewer) {
		t.Helper()
		sub, ok := src.Reserve(t.Context())
		if !ok {
			t.Fatal("reserve failed")
		}
		req := httptest.NewRequest("GET", s.Address()+"/api/preview", nil)
		req.Header.Set("Authorization", "Bearer "+owner)
		v := &liveViewer{feedback: newPreviewFeedback(req, compact), next: make(chan *liveJPEG, 1)}
		group := s.joinLiveDecoder(sub, compact, v, "unused")
		if group == nil {
			sub.Stop()
		}
		return group, v
	}
	first, a := join(source, false, s.code)
	second, b := join(source, false, s.readOnlyCode)
	if first == nil || first != second || source.KeyframeEpoch() != 1 {
		t.Fatal("matching requests must share an active subscription")
	}
	feedback := func(owner string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", s.Address()+"/api/preview/rate", nil)
		r.Header.Set("Authorization", "Bearer "+owner)
		r.Header.Set("Origin", s.Address())
		r.Header.Set("X-Preview-ID", a.feedback.id)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("feedback status %d, want %d", w.Code, want)
		}
	}
	feedback(s.readOnlyCode, 404)
	feedback(s.code, 204)
	if b.feedback.reduced.Load() || !a.feedback.reduced.Load() {
		t.Fatal("shared rate feedback")
	}
	compact, c := join(source, true, s.code)
	if compact == nil || compact == first || source.KeyframeEpoch() != 2 {
		t.Fatal("different quality must use another decoder")
	}
	if c.feedback.minInterval != 2*a.feedback.minInterval {
		t.Fatal("compact preview rate reduction ignored the active decoder's quality")
	}
	other := media.NewFanout(2)
	if group, _ := join(other, false, s.code); group != nil || other.Active() {
		t.Fatal("third decoder admitted")
	}
	s.leaveLiveDecoder(compact, c)
	replacement, d := join(other, false, s.code)
	if replacement == nil || replacement == first {
		t.Fatal("replacement fanout shared decoder")
	}
	s.leaveLiveDecoder(replacement, d)
	if _, ok := s.previewSlots.acquire("pair"); ok {
		t.Fatal("comparison admitted")
	}
	var extra []*liveViewer
	for range 6 {
		g, v := join(source, false, s.code)
		if g != first {
			t.Fatal("viewer rejected")
		}
		extra = append(extra, v)
	}
	if _, ok := source.Reserve(t.Context()); ok {
		t.Fatal("max_sessions bypassed")
	}
	if g, _ := join(other, false, s.code); g != nil || s.previewSlots.snapshot().Viewers != 8 {
		t.Fatal("viewer limit bypassed")
	}
	s.leaveLiveDecoder(first, a)
	feedback(s.code, 404)
	for _, v := range extra {
		s.leaveLiveDecoder(first, v)
	}
	if !source.Active() || s.previewSlots.snapshot().Viewers != 1 {
		t.Fatal("first viewer stopped peer")
	}
	s.leaveLiveDecoder(second, b)
	if source.Active() || s.previewSlots.snapshot() != (decoderStatus{}) {
		t.Fatal("decoder retained")
	}
	release, ok := s.previewSlots.acquire("pair")
	if !ok {
		t.Fatal("slot not released")
	}
	defer release()
	if g, _ := join(source, false, s.code); g != nil {
		t.Fatal("live decoder admitted during comparison")
	}
}

func TestLiveMJPEGSlowViewer(t *testing.T) {
	slow, fast := &liveViewer{next: make(chan *liveJPEG, 1)}, &liveViewer{next: make(chan *liveJPEG, 1)}
	g := liveDecoder{free: make(chan *liveJPEG, 3), viewers: map[*liveViewer]struct{}{slow: {}, fast: {}}}
	var slots previewSlots
	var timing previewPipeTiming
	var held *liveJPEG
	for i := range 100 {
		payload := fmt.Sprintf("%04d", i)
		stream := bytes.NewBufferString("--ffmpeg\r\nContent-Type: image/jpeg\r\nContent-Length: 4\r\n\r\n" + payload + "\r\n--ffmpeg--\r\n")
		if err := g.publish(t.Context(), &slots, stream, &timing, 0); err != nil {
			t.Fatal(err)
		}
		frame := <-fast.next
		if string(frame.data) != payload {
			t.Fatal("fast reader missed frame")
		}
		if i == 0 {
			held = <-slow.next
			if held != frame {
				t.Fatal("duplicated frame")
			}
		}
		g.release(frame)
	}
	last := <-slow.next
	if string(held.data) != "0000" || string(last.data) != "0099" {
		t.Fatal("overwritten or stale frame")
	}
	g.release(held)
	g.release(last)
	if len(g.free) != 3 {
		t.Fatalf("released buffers %d", len(g.free))
	}
	large := g.borrow(maxPreviewJPEGBytes)
	g.release(large)
	if len(g.free) != 2 {
		t.Fatal("retained large frame")
	}
}

func TestLiveMJPEGDiscardAfterMaskFlush(t *testing.T) {
	source := media.NewFanout(2)
	sub := source.Subscribe(t.Context())
	defer sub.Stop()
	viewer := &liveViewer{next: make(chan *liveJPEG, 1)}
	group := liveDecoder{source: sub, free: make(chan *liveJPEG, 3), viewers: map[*liveViewer]struct{}{viewer: {}}}
	var slots previewSlots
	var timing previewPipeTiming
	send := func(generation uint32) {
		stream := bytes.NewBufferString("--ffmpeg\r\nContent-Type: image/jpeg\r\nContent-Length: 4\r\n\r\ntest\r\n--ffmpeg--\r\n")
		if err := group.publish(t.Context(), &slots, stream, &timing, generation); err != nil {
			t.Fatal(err)
		}
	}
	send(0)
	source.Flush()
	queued := <-viewer.next
	if sub.CurrentGeneration(queued.generation) {
		t.Fatal("queued image survived mask flush")
	}
	group.release(queued)
	send(0)
	if len(viewer.next) != 0 {
		t.Fatal("late old decoder image delivered")
	}
	send(1)
	if len(viewer.next) != 1 {
		t.Fatal("new rendition missing")
	}
	current := <-viewer.next
	defer group.release(current)
	if !sub.CurrentGeneration(current.generation) {
		t.Fatal("current image rejected")
	}
}
