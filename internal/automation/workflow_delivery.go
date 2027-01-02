package automation

import (
	"crypto/sha256"
	"errors"
	"time"
)

const (
	WorkflowDeliveryLimit = 256
	deliveryExpiryBatch   = time.Second
	deliveryCleanupRetry  = 30 * time.Second
)

var ErrWorkflowReceipt = errors.New("workflow delivery receipt unavailable")

// WorkflowDelivery contains only the two digests, the original absolute
// deadline and a fixed status. There is deliberately no replay payload.
type WorkflowDelivery struct {
	Key      [sha256.Size]byte
	Identity [sha256.Size]byte
	Expires  time.Time
	Status   string
}

type WorkflowDeliveryStats struct {
	Retained  int  `json:"retained"`
	Uncertain int  `json:"uncertain"`
	Limit     int  `json:"limit"`
	Failed    bool `json:"write_failed,omitempty"`
}

type workflowDeliveryStore struct {
	commit  func([]WorkflowDelivery) error
	release func()
	// Only immutable deadlines and receipt pointers are shared with seen.
	// Persisting a graph event never scans unrelated telemetry IDs.
	entries  map[string]*workflowSeen
	draining bool
	failed   bool
	timer    *time.Timer
	next     time.Time
}

// Event IDs are ASCII tokens. Digest keys use a disjoint namespace within
// the existing deduplication table and count against the same total limit.
func deliveryKey(digest [sha256.Size]byte) string {
	return "\x00" + string(digest[:])
}

func (w *Workflow) deliveryCurrent(event WorkflowEvent) bool {
	entry := w.seen[deliveryKey(sha256.Sum256([]byte(event.ID)))]
	return entry != nil && entry.receipt == event.receipt && w.now().Before(entry.expires)
}

func (w *Workflow) EnableDeliveries(records []WorkflowDelivery, commit func([]WorkflowDelivery) error, release func()) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if commit == nil || w.deliveries != nil || len(records) > WorkflowDeliveryLimit {
		return ErrWorkflowReceipt
	}
	now := w.now()
	w.prune(now)
	restored := make(map[string]*workflowSeen, len(records))
	for _, record := range records {
		if !now.Before(record.Expires) {
			continue
		}
		if record.Expires.After(now.Add(w.limits.DedupWindow)) {
			return ErrWorkflowReceipt
		}
		switch record.Status {
		case "succeeded", "failed", "superseded", "canceled", "uncertain":
		default:
			return ErrWorkflowReceipt
		}
		key := deliveryKey(record.Key)
		if _, exists := restored[key]; exists || len(restored)+len(w.seen) >= w.limits.MaxSeenEvents {
			return ErrWorkflowReceipt
		}
		restored[key] = &workflowSeen{key: key, expires: record.Expires, receipt: &workflowReceipt{identity: record.Identity, status: record.Status}}
	}
	if len(restored) > 0 {
		for id := range w.seen {
			if id[0] == scopedEventPrefix[0] {
				continue
			}
			if _, exists := restored[deliveryKey(sha256.Sum256([]byte(id)))]; exists {
				return ErrWorkflowReceipt
			}
		}
	}
	for _, entry := range restored {
		w.rememberEvent(entry)
	}
	w.deliveries = &workflowDeliveryStore{commit: commit, release: release, entries: restored}
	if len(records) > len(restored) {
		w.cleanupDeliveries(true)
	} else {
		w.scheduleDeliveryExpiry(records)
	}
	return nil
}

// SetDeliveryDraining keeps existing receipts until expiry while declining
// new reservations. It reports whether the store remains open.
func (w *Workflow) SetDeliveryDraining(draining bool) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	store := w.deliveries
	if store == nil || store.commit == nil {
		return false
	}
	store.draining = draining
	if draining && len(store.entries) == 0 {
		if store.next.IsZero() && !store.failed {
			w.closeDeliveries()
		} else {
			_ = w.commitDeliveries()
		}
	}
	return w.deliveries != nil
}

// A late completion leaves the pre-action uncertainty marker intact for
// the next process. Closing always releases the storage owner's file lock.
func (w *Workflow) CloseDeliveries() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closeDeliveries()
}

func (w *Workflow) closeDeliveries() {
	store := w.deliveries
	if store == nil {
		return
	}
	store.commit = nil
	if store.timer != nil {
		store.timer.Stop()
		store.timer = nil
	}
	if store.release != nil {
		store.release()
		store.release = nil
	}
	if len(store.entries) == 0 {
		w.deliveries = nil
	}
}

// At most one one-shot timer while unexpired receipts exist. Batch nearby
// expiries for disk cleanup. Admission still checks exact deadlines.
func (w *Workflow) scheduleDeliveryExpiry(records []WorkflowDelivery) {
	var next time.Time
	for _, record := range records {
		if next.IsZero() || record.Expires.Before(next) {
			next = record.Expires
		}
	}
	w.armDeliveryTimer(next, true)
}

// One bounded retry after a failed expiry write. Keep monitoring later
// expiries even when storage remains unavailable, without an idle poller.
func (w *Workflow) cleanupDeliveries(retry bool) {
	if w.commitDeliveries() == nil {
		return
	}
	var next time.Time
	if retry {
		next = w.now().Add(deliveryCleanupRetry - deliveryExpiryBatch)
	}
	for _, entry := range w.deliveries.entries {
		if next.IsZero() || entry.expires.Before(next) {
			next = entry.expires
		}
	}
	w.armDeliveryTimer(next, false)
}

func (w *Workflow) armDeliveryTimer(next time.Time, retry bool) {
	store := w.deliveries
	if next.Equal(store.next) {
		return
	}
	if store.timer != nil {
		store.timer.Stop()
		store.timer = nil
	}
	store.next = next
	if next.IsZero() {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(next.Sub(w.now())+deliveryExpiryBatch, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if store.timer != timer {
			return
		}
		store.timer, store.next = nil, time.Time{}
		w.prune(w.now())
		w.cleanupDeliveries(retry)
	})
	store.timer = timer
}

func (w *Workflow) DeliveryStats() WorkflowDeliveryStats {
	w.mu.Lock()
	defer w.mu.Unlock()
	stats := WorkflowDeliveryStats{Limit: WorkflowDeliveryLimit}
	if w.deliveries != nil {
		stats.Failed = w.deliveries.failed
		now := w.now()
		for _, entry := range w.deliveries.entries {
			if now.Before(entry.expires) {
				stats.Retained++
				if entry.receipt.status == "uncertain" {
					stats.Uncertain++
				}
			}
		}
	}
	return stats
}

// Caller holds the automation admission lock during the commit. An
// accepted but unfinished command is always uncertain after process loss.
func (w *Workflow) commitDeliveries() error {
	if w.deliveries == nil || w.deliveries.commit == nil {
		return ErrWorkflowReceipt
	}
	records := make([]WorkflowDelivery, 0, len(w.deliveries.entries))
	for key, entry := range w.deliveries.entries {
		if len(records) == WorkflowDeliveryLimit {
			return ErrWorkflowEventLimit
		}
		state := entry.receipt.status
		if state == "pending" || state == "processing" {
			state = "uncertain"
		}
		record := WorkflowDelivery{Identity: entry.receipt.identity, Expires: entry.expires, Status: state}
		copy(record.Key[:], key[1:])
		records = append(records, record)
	}
	w.deliveries.failed = w.deliveries.commit(records) != nil
	if w.deliveries.failed {
		return ErrWorkflowReceipt
	}
	if w.deliveries.draining && len(records) == 0 {
		w.closeDeliveries()
	} else {
		w.scheduleDeliveryExpiry(records)
	}
	return nil
}
