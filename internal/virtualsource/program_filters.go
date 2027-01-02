//go:build !lite && !liteweb

package virtualsource

import (
	"context"
	"errors"
	"reflect"
	"sync"

	"streambridge/internal/config"
)

var errProgramFilterChanged = errors.New("file program filter changed during playback")

type programBinding struct {
	id        string
	variables config.ProgramVariables
	template  config.Filter
}

type programFilters struct {
	mu        sync.Mutex
	specs     map[int]programBinding
	using     int
	published map[int]bool
	cancel    context.CancelCauseFunc
}

// Use the original playlist slot, including disabled entries when counting.
// Two items may reference the same template with different literal values.
// The playlist and all referenced templates are immutable config snapshots.
func (s *Source) SetProgramFilters(playlist []config.VirtualItem, all map[string]config.Filter) {
	var next map[int]programBinding
	for i, item := range playlist {
		if item.Disabled || item.File == "" {
			continue
		}
		if next == nil {
			next = make(map[int]programBinding)
		}
		next[i+1] = programBinding{id: item.Filter, variables: item.Variables, template: all[item.Filter]}
	}
	if next == nil {
		return
	}
	f := &s.programFilters
	f.mu.Lock()
	defer f.mu.Unlock()
	if reflect.DeepEqual(f.specs, next) {
		return
	}
	s.updateTrial(nil)
	activeChanged := f.using != 0 && !reflect.DeepEqual(f.specs[f.using], next[f.using])
	if activeChanged && f.cancel != nil {
		f.cancel(errProgramFilterChanged)
	}
	// An earlier item's frames may still be in a slow subscriber's queue
	// after that item's encoder has exited. Include all such templates.
	for id := range f.published {
		if !reflect.DeepEqual(f.specs[id], next[id]) {
			s.output.Flush()
			clear(f.published)
			if !activeChanged && f.using != 0 {
				f.published[f.using] = true
			}
			break
		}
	}
	if f.specs != nil {
		s.history.Clear()
	}
	f.specs = next
}

func (f *programFilters) bind(ctx context.Context, part *encodingPart) (context.Context, *config.Filter, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	binding, found := f.specs[part.itemIndex]
	if found {
		part.item.Filter, part.item.Variables = binding.id, binding.variables
	}
	var layers *config.Filter
	if part.item.Filter != "" {
		spec, err := part.item.ProgramFilter(binding.template)
		if err != nil {
			return nil, nil, nil, err
		}
		layers = &spec
	}
	ctx, cancel := context.WithCancelCause(ctx)
	f.using, f.cancel = part.itemIndex, cancel
	if f.published == nil {
		f.published = make(map[int]bool)
	}
	f.published[part.itemIndex] = true
	return ctx, layers, func() {
		f.mu.Lock()
		f.using, f.cancel = 0, nil
		f.mu.Unlock()
		cancel(nil)
	}, nil
}

func (f *programFilters) admit(ctx context.Context) bool {
	f.mu.Lock()
	if ctx.Err() != nil {
		f.mu.Unlock()
		return false
	}
	return true
}

// Re-enter through the existing supervisor and keep the current occurrence's
// quota. A later operator command always takes precedence. An interrupted
// one-shot insert returns to its saved cursor instead of playing twice.
func (s *Source) restartProgramLayers(part encodingPart, pictures int64) {
	s.control.mu.Lock()
	defer s.control.mu.Unlock()
	next := &s.control.desired
	if next.revision != part.revision {
		return
	}
	next.at = s.currentPosition()
	if !next.held() && !part.frozen && pictures > 0 {
		// The displayed position identifies the last picture. Resume at
		// the next sample on the clip grid so a rebind cannot replay it.
		next.at = max(next.at, part.programAt+min(part.length, frameTime(pictures, s.spec.FPS)))
	}
	next.insert = nil
	next.pending = true
	next.revision++
	s.control.access.invalidate()
	select {
	case s.control.wake <- struct{}{}:
	default:
	}
}
