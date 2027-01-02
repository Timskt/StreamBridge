//go:build !lite && !liteweb

package virtualsource

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"

	"streambridge/internal/media"
)

// Only the item currently on air may hold a subscription. Keys identify
// exact renditions: a missing filtered feed never resolves to the raw feed.
type liveInputs struct {
	mu     sync.Mutex
	feeds  map[string]*media.Fanout
	key    string
	cancel context.CancelCauseFunc
	onAir  bool
}

var errLiveInputChanged = errors.New("virtual live rendition was replaced or flushed")

// SetInputs is called during graph replacement. Do not wait for a decoder
// or call back into the gateway while the caller holds its configuration lock.
func (s *Source) SetInputs(feeds map[string]*media.Fanout) {
	i := &s.inputs
	i.mu.Lock()
	defer i.mu.Unlock()
	if maps.Equal(i.feeds, feeds) {
		return
	}
	s.updateTrial(nil)
	if i.cancel != nil && i.feeds[i.key] != feeds[i.key] {
		i.onAir = false
		s.output.Flush()
		i.cancel(errLiveInputChanged)
	}
	i.feeds = maps.Clone(feeds)
}

func (i *liveInputs) bind(ctx context.Context, source, filter string) (context.Context, *media.Fanout, func()) {
	key := source
	if filter != "" {
		key += "/" + filter
	}
	child, cancel := context.WithCancelCause(ctx)
	i.mu.Lock()
	i.key, i.cancel = key, cancel
	feed := i.feeds[key]
	i.mu.Unlock()
	return child, feed, func() {
		cancel(nil)
		i.mu.Lock()
		i.key, i.cancel, i.onAir = "", nil, false
		i.mu.Unlock()
	}
}

func (i *liveInputs) current() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.onAir {
		return ""
	}
	source, _, _ := strings.Cut(i.key, "/")
	return source
}

// Guard only the in-memory commit. A plan update and an upstream Flush must
// both see either this entire commit or a rejected obsolete picture.
func (i *liveInputs) acquire(ctx context.Context, feed *media.Fanout, generation uint32) bool {
	i.mu.Lock()
	if ctx.Err() != nil || i.feeds[i.key] != feed || !feed.AcquireGeneration(generation) {
		i.onAir = false
		i.mu.Unlock()
		return false
	}
	i.onAir = true
	return true
}

func (i *liveInputs) release(feed *media.Fanout) {
	feed.ReleaseGeneration()
	i.mu.Unlock()
}
