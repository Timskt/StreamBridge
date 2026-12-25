package editor

import (
	"sync"
	"sync/atomic"
)

type previewSlots struct {
	mu        sync.Mutex
	regular   bool
	compareID string
	compares  int32
}

func (slots *previewSlots) acquire(compareID string) (func(), bool) {
	if len(compareID) > 64 {
		return nil, false
	}
	for _, character := range compareID {
		if character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || character == '-' || character == '_' {
			continue
		}
		return nil, false
	}
	slots.mu.Lock()
	if compareID == "" {
		if slots.regular || slots.compares != 0 {
			slots.mu.Unlock()
			return nil, false
		}
		slots.regular = true
	} else {
		if slots.regular || slots.compares >= 2 || slots.compareID != "" && slots.compareID != compareID {
			slots.mu.Unlock()
			return nil, false
		}
		slots.compareID = compareID
		slots.compares++
	}
	slots.mu.Unlock()

	var released atomic.Bool
	return func() {
		if !released.CompareAndSwap(false, true) {
			return
		}
		slots.mu.Lock()
		if compareID == "" {
			slots.regular = false
		} else {
			slots.compares--
			if slots.compares == 0 {
				slots.compareID = ""
			}
		}
		slots.mu.Unlock()
	}, true
}
