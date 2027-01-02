package editor

import (
	"crypto/rand"
	"crypto/sha256"
	"math"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"streambridge/internal/ffmpeginfo"
)

type previewSlots struct {
	decoders        map[int]*decoderSample
	live            map[*liveDecoder]struct{}
	mu              sync.Mutex
	regular         bool
	snapshotDecoder bool
	feedback        *previewFeedback
	compareID       string
	compares        int32
}

func validCompareID(compareID string) bool {
	if len(compareID) > 64 {
		return false
	}
	for _, character := range compareID {
		if character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || character == '-' || character == '_' {
			continue
		}
		return false
	}
	return true
}

func (slots *previewSlots) acquire(compareID string) (func(), bool) {
	if !validCompareID(compareID) {
		return nil, false
	}
	slots.mu.Lock()
	if len(slots.live) > 0 {
		slots.mu.Unlock()
		return nil, false
	}
	if compareID == "" {
		if slots.regular || slots.compares != 0 || slots.snapshotDecoder {
			slots.mu.Unlock()
			return nil, false
		}
		slots.regular = true
	} else {
		limit := int32(2)
		if slots.snapshotDecoder {
			limit--
		}
		if slots.regular || slots.compares >= limit || slots.compareID != "" && slots.compareID != compareID {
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
			slots.feedback = nil
		} else {
			slots.compares--
			if slots.compares == 0 {
				slots.compareID = ""
			}
		}
		slots.mu.Unlock()
	}, true
}

// One-shot capture shares the two decoder ceiling with the workbench. It can
// run alongside one live view so detection sampling and workflows keep working
// while an operator watches; a second view or comparison retains its slots.
func (slots *previewSlots) acquireSnapshot() (func(), bool) {
	slots.mu.Lock()
	defer slots.mu.Unlock()
	if slots.snapshotDecoder || slots.regular || len(slots.live)+int(slots.compares) >= 2 {
		return nil, false
	}
	slots.snapshotDecoder = true
	return func() {
		slots.mu.Lock()
		slots.snapshotDecoder = false
		slots.mu.Unlock()
	}, true
}

// A rate request belongs to one authenticated live view. Releasing the
// regular slot invalidates the ID before another view can acquire it.
type previewFeedback struct {
	id          string
	owner       [32]byte
	minInterval time.Duration
	reduced     atomic.Bool
}

func newPreviewFeedback(r *http.Request, compact bool) *previewFeedback {
	interval := 240 * time.Millisecond
	if compact {
		interval *= 2
	}
	feedback := &previewFeedback{
		id: rand.Text(), owner: sha256.Sum256([]byte(r.Header.Get("Authorization"))),
		minInterval: interval,
	}
	return feedback
}

func (slots *previewSlots) enableFeedback(r *http.Request) *previewFeedback {
	feedback := newPreviewFeedback(r, r.URL.Query().Get("quality") == "compact")
	slots.mu.Lock()
	slots.feedback = feedback
	slots.mu.Unlock()
	return feedback
}

func (slots *previewSlots) reduceRate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !sameOrigin(r) || r.ContentLength != 0 {
		fail(w, http.StatusForbidden, "仅允许同源预览反馈")
		return
	}
	slots.mu.Lock()
	feedback := slots.feedback
	for decoder := range slots.live {
		for viewer := range decoder.viewers {
			if viewer.feedback.id == r.Header.Get("X-Preview-ID") {
				feedback = viewer.feedback
			}
		}
	}
	slots.mu.Unlock()
	if feedback == nil || feedback.id != r.Header.Get("X-Preview-ID") || feedback.owner != sha256.Sum256([]byte(r.Header.Get("Authorization"))) {
		fail(w, http.StatusNotFound, "预览已结束")
		return
	}
	feedback.reduced.Store(true)
	w.WriteHeader(http.StatusNoContent)
}

// At most two live decoders or the two sides of one comparison can run.
// Collect only during status requests and detach after the child is reaped.
type decoderSample struct {
	at      time.Time
	cpu     time.Duration
	percent *float64
	rss     float64
}

type decoderStatus struct {
	Viewers    int      `json:"viewers,omitempty"`
	Active     int      `json:"active"`
	CPUPercent *float64 `json:"cpu_percent,omitempty"`
	RSSMiB     float64  `json:"rss_mib,omitempty"`
}

func (slots *previewSlots) track(pid int) func() {
	slots.mu.Lock()
	if slots.decoders == nil {
		slots.decoders = make(map[int]*decoderSample, 2)
	}
	sample := &decoderSample{}
	slots.decoders[pid] = sample
	slots.mu.Unlock()
	return func() {
		slots.mu.Lock()
		if slots.decoders[pid] == sample {
			delete(slots.decoders, pid)
		}
		slots.mu.Unlock()
	}
}

func (slots *previewSlots) snapshot() decoderStatus {
	slots.mu.Lock()
	defer slots.mu.Unlock()
	result := decoderStatus{Active: len(slots.decoders)}
	for decoder := range slots.live {
		result.Viewers += len(decoder.viewers)
	}
	if result.Active == 0 {
		return result
	}
	now := time.Now()
	var cpu, rss float64
	haveCPU, haveRSS := true, true
	for pid, sample := range slots.decoders {
		if now.Sub(sample.at) >= time.Second {
			elapsed := now.Sub(sample.at)
			ticks, memory := ffmpeginfo.ChildResources(pid)
			sample.percent = nil
			if !sample.at.IsZero() && sample.cpu >= 0 && ticks >= sample.cpu {
				sample.percent = new(100 * float64(ticks-sample.cpu) / float64(elapsed))
			}
			sample.at, sample.cpu, sample.rss = now, ticks, memory
		}
		if sample.percent == nil {
			haveCPU = false
		} else {
			cpu += *sample.percent
		}
		if sample.rss <= 0 {
			haveRSS = false
		}
		rss += sample.rss
	}
	if haveCPU {
		result.CPUPercent = new(math.Round(cpu*10) / 10)
	}
	if haveRSS {
		result.RSSMiB = math.Round(rss*100) / 100
	}
	return result
}
