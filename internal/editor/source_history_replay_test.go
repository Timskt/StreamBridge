package editor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"streambridge/internal/media"
)

func TestHistoryReplayGenerationRevokesBufferedWrites(t *testing.T) {
	for _, cause := range []string{"filter_change", "replace_source", "request_end", "released"} {
		t.Run(cause, func(t *testing.T) {
			parent, stopSource := context.WithCancel(t.Context())
			defer stopSource()
			ctx, stopRequest := context.WithCancel(t.Context())
			defer stopRequest()
			ring := media.NewHistoryRing(media.HistoryLimits{MaxFrames: 2})
			generation := ring.ReplayContext(parent)
			other := media.NewHistoryRing(media.HistoryLimits{MaxFrames: 2}).ReplayContext(t.Context())
			response := httptest.NewRecorder()
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/source-history/replay", nil)
			w, bound, release := bindHistoryReplay(response, request, generation)
			defer release()
			if _, err := w.Write([]byte("live")); err != nil {
				t.Fatal(err)
			}
			if err := http.NewResponseController(w).Flush(); err != nil || !response.Flushed {
				t.Fatalf("wrapped streaming response cannot flush: %v", err)
			}
			switch cause {
			case "filter_change":
				ring.Clear()
			case "replace_source":
				stopSource()
			case "request_end":
				stopRequest()
			case "released":
				release()
			}
			// This must fail even before the asynchronous decode stopper runs.
			if n, err := w.Write([]byte("stale")); n != 0 || !errors.Is(err, context.Canceled) || response.Body.String() != "live" {
				t.Fatalf("wrote an invalidated chunk: n=%d err=%v", n, err)
			}
			response.Flushed = false
			if err := http.NewResponseController(w).Flush(); !errors.Is(err, context.Canceled) || response.Flushed {
				t.Fatalf("flushed an invalidated chunk: %v", err)
			}
			if other.Err() != nil {
				t.Fatal("invalidated an unrelated source's history")
			}
			select {
			case <-bound.Context().Done():
			case <-time.After(time.Second):
				t.Fatal("history decoder context was not canceled")
			}
			if cause == "filter_change" {
				current := ring.ReplayContext(parent)
				if current.Err() != nil || current == generation {
					t.Fatal("new content reused a revoked history generation")
				}
				_, stale, done := bindHistoryReplay(response, request, generation)
				defer done()
				if stale.Context().Err() == nil {
					t.Fatal("late replay accepted after invalidation")
				}
			} else if cause != "replace_source" && generation.Err() != nil {
				t.Fatal("one viewer canceled other readers")
			}
		})
	}
}
