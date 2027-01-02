package automation

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
)

var (
	ErrDirectorLimits       = errors.New("director limits must be positive and overlays must not exceed actions")
	ErrDirectorAction       = errors.New("director action requires bounded tokens, a supported mode and valid timing and priority")
	ErrDirectorLimit        = errors.New("director action limit reached")
	ErrDirectorOverlayLimit = errors.New("director overlay limit reached")
	ErrDirectorConflict     = errors.New("director action ID already has a different active or pending definition")
	ErrDirectorCooldown     = errors.New("director action is cooling down")
	ErrDirectorNotActive    = errors.New("director action is not active")
	ErrDirectorDuration     = errors.New("director renewal requires a timed mode and a duration greater than zero and at most one hour")
)

type DirectorMode string

const (
	DirectorSet     DirectorMode = "set"
	DirectorInsert  DirectorMode = "insert"
	DirectorOverlay DirectorMode = "overlay"
	DirectorFault   DirectorMode = "fault"
)

// DirectorLimits bound retained actions, including pending debounce and cooldown
// records. Each overlay references one configured scene whose layer count must
// be validated by the caller. Pending overlays reserve a slot before activation.
type DirectorLimits struct {
	MaxActions  int `json:"max_actions"`
	MaxOverlays int `json:"max_overlays"`
}

// DirectorAction references a validated scene without resolving files, network
// inputs or media. Set replaces the previous persistent scene. Insert restores
// the remaining winning scene at expiry. Fault remains until cancelled unless
// Duration is supplied. Overlay adds a scene independently of the scene winner.
// All durations start at activation, after a trailing-edge debounce interval.
type DirectorAction struct {
	ID       string        `json:"id"`
	SceneID  string        `json:"scene"`
	Mode     DirectorMode  `json:"mode"`
	Priority int           `json:"priority"`
	Duration time.Duration `json:"duration"`
	Cooldown time.Duration `json:"cooldown"`
	Debounce time.Duration `json:"debounce"`
}

type DirectorActivation struct {
	DirectorAction
	ActivatedAt time.Time `json:"activated_at"`
	ExpiresAt   time.Time `json:"expires_at,omitempty,omitzero"`
	ReadyAt     time.Time `json:"ready_at,omitempty,omitzero"`
}

type DirectorPolicy struct {
	SceneID  string
	Priority int
	Cooldown time.Duration
	Debounce time.Duration
}

// DirectorSnapshot owns its slices and values. Active contains suppressed as
// well as selected actions. Overlays and Active use ascending priority, then
// activation time, then ID. Overlays paint in that order. The highest-ranked
// non-overlay action wins Scene. RestoreSceneID excludes that winner.
// NextDeadline is the next pending activation, expiry or cooldown release.
type DirectorSnapshot struct {
	Scene          *DirectorActivation  `json:"scene,omitempty"`
	RestoreSceneID string               `json:"restore_scene,omitempty"`
	Overlays       []DirectorActivation `json:"overlays"`
	Active         []DirectorActivation `json:"active"`
	Pending        []DirectorActivation `json:"pending"`
	NextDeadline   time.Time            `json:"next_deadline,omitempty,omitzero"`
}

// Director is a bounded, concurrency-safe scene arbiter. Construct it with
// NewDirector. It starts no goroutines or timers and invokes no callbacks. Every
// operation accepts time explicitly and advances due work lazily. Use time.Now
// values with their monotonic component in production. Older times are clamped
// to the latest observation so concurrent callers cannot rewind the runtime.
type Director struct {
	mu            sync.Mutex
	limits        DirectorLimits
	entries       map[string]*directorEntry
	sceneCooldown map[string]time.Time
	persistentID  string
	lastNow       time.Time
	hasTime       bool
}

type directorEntry struct {
	action        DirectorAction
	active        bool
	pending       bool
	activatedAt   time.Time
	expiresAt     time.Time
	readyAt       time.Time
	cooldownUntil time.Time
}

func NewDirector(limits DirectorLimits) (*Director, error) {
	if limits.MaxActions <= 0 || limits.MaxOverlays <= 0 || limits.MaxOverlays > limits.MaxActions {
		return nil, ErrDirectorLimits
	}
	return newDirector(limits), nil
}

// NewDefaultDirector uses the gateway's fixed per-rendition limits.
func NewDefaultDirector() *Director {
	return newDirector(DirectorLimits{MaxActions: 32, MaxOverlays: 8})
}

func newDirector(limits DirectorLimits) *Director {
	return &Director{limits: limits, entries: make(map[string]*directorEntry), sceneCooldown: make(map[string]time.Time)}
}

func ValidateDirectorAction(action DirectorAction) error {
	if !directorToken(action.ID) || !directorToken(action.SceneID) || action.Priority < -1000 || action.Priority > 1000 {
		return ErrDirectorAction
	}
	if action.Duration < 0 || action.Duration > time.Hour || action.Cooldown < 0 || action.Cooldown > 10*time.Minute || action.Debounce < 0 || action.Debounce > time.Minute {
		return ErrDirectorAction
	}
	switch action.Mode {
	case DirectorSet:
		if action.Duration != 0 {
			return ErrDirectorAction
		}
	case DirectorInsert, DirectorOverlay:
		if action.Duration == 0 {
			return ErrDirectorAction
		}
	case DirectorFault:
	default:
		return ErrDirectorAction
	}
	return nil
}

// Trigger schedules or activates action. An unchanged active action is
// idempotent and keeps its expiry. Repeating a pending action restarts its quiet
// debounce interval. Change an active or pending definition through Cancel
// followed by Trigger. Cooldown starts when an action actually activates.
func (d *Director) Trigger(action DirectorAction, now time.Time) (DirectorSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now = d.advance(now)
	if err := ValidateDirectorAction(action); err != nil {
		return d.snapshot(), err
	}
	entry := d.entries[action.ID]
	if entry != nil && (entry.active || entry.pending) {
		if entry.action != action {
			return d.snapshot(), ErrDirectorConflict
		}
		if entry.pending {
			entry.readyAt = now.Add(action.Debounce)
		}
		return d.snapshot(), nil
	}
	if now.Before(d.sceneCooldown[action.SceneID]) || entry != nil && now.Before(entry.cooldownUntil) {
		return d.snapshot(), ErrDirectorCooldown
	}
	previous := d.entries[d.persistentID]
	replacesSlot := action.Mode == DirectorSet && action.Debounce == 0 && previous != nil && !now.Before(previous.cooldownUntil)
	if entry == nil && len(d.entries) >= d.limits.MaxActions && !replacesSlot {
		return d.snapshot(), ErrDirectorLimit
	}
	if action.Mode == DirectorOverlay && d.overlayCount() >= d.limits.MaxOverlays {
		return d.snapshot(), ErrDirectorOverlayLimit
	}
	// Cloning bounded tokens also avoids retaining large input backing strings.
	action.ID = strings.Clone(action.ID)
	action.SceneID = strings.Clone(action.SceneID)
	entry = &directorEntry{action: action}
	d.entries[action.ID] = entry
	if action.Debounce > 0 {
		entry.pending = true
		entry.readyAt = now.Add(action.Debounce)
	} else {
		d.activate(entry, now)
	}
	return d.snapshot(), nil
}

// Cancel clears a pending or active action and reveals the remaining winner.
// Repeated cancellation succeeds. Unelapsed cooldown remains reserved. Cancelling
// a set action clears the persistent scene without resurrecting older sets.
func (d *Director) Cancel(id string, now time.Time) (DirectorSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now = d.advance(now)
	if !directorToken(id) {
		return d.snapshot(), ErrDirectorAction
	}
	if entry := d.entries[id]; entry != nil {
		entry.active, entry.pending = false, false
		entry.expiresAt, entry.readyAt = time.Time{}, time.Time{}
		if d.persistentID == id {
			d.persistentID = ""
		}
		if !now.Before(entry.cooldownUntil) {
			delete(d.entries, id)
		}
	}
	return d.snapshot(), nil
}

// Renew starts a new TTL from now for an active insert, overlay or fault. It may
// shorten the old TTL or give an indefinite fault an expiry. It leaves priority,
// activation order, cooldown and the original trigger definition unchanged.
func (d *Director) Renew(id string, duration time.Duration, now time.Time) (DirectorSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now = d.advance(now)
	if !directorToken(id) {
		return d.snapshot(), ErrDirectorAction
	}
	entry := d.entries[id]
	if entry == nil || !entry.active {
		return d.snapshot(), ErrDirectorNotActive
	}
	if entry.action.Mode == DirectorSet || duration <= 0 || duration > time.Hour {
		return d.snapshot(), ErrDirectorDuration
	}
	entry.expiresAt = now.Add(duration)
	return d.snapshot(), nil
}

func (d *Director) Snapshot(now time.Time) DirectorSnapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.advance(now)
	return d.snapshot()
}

// Reconfigure retains the lifetimes of existing actions while applying current
// scene priorities and future trigger timing. Removing a scene retires its
// actions. Validation completes before state changes so a rejected library is
// atomic. Existing pending, expiry and cooldown deadlines retain their meaning.
func (d *Director) Reconfigure(policies []DirectorPolicy, now time.Time) (DirectorSnapshot, error) {
	apply, err := d.PrepareReconfigure(policies)
	if err != nil {
		return DirectorSnapshot{}, err
	}
	return apply(now), nil
}

// PrepareReconfigure validates a library without advancing the running clock.
// The returned function applies it to the actions active at commit time.
func (d *Director) PrepareReconfigure(policies []DirectorPolicy) (func(time.Time) DirectorSnapshot, error) {
	if len(policies) > d.limits.MaxActions {
		return nil, ErrDirectorLimit
	}
	byScene := make(map[string]DirectorPolicy, len(policies))
	for _, policy := range policies {
		if _, duplicate := byScene[policy.SceneID]; duplicate {
			return nil, ErrDirectorAction
		}
		if err := ValidateDirectorAction(DirectorAction{ID: "policy", SceneID: policy.SceneID, Mode: DirectorSet, Priority: policy.Priority, Cooldown: policy.Cooldown, Debounce: policy.Debounce}); err != nil {
			return nil, err
		}
		byScene[policy.SceneID] = policy
	}
	return func(now time.Time) DirectorSnapshot {
		return d.applyPolicies(byScene, now)
	}, nil
}

func (d *Director) applyPolicies(byScene map[string]DirectorPolicy, now time.Time) DirectorSnapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.advance(now)
	for id, entry := range d.entries {
		policy, present := byScene[entry.action.SceneID]
		if !present {
			delete(d.entries, id)
			if d.persistentID == id {
				d.persistentID = ""
			}
			continue
		}
		entry.action.Priority = policy.Priority
		entry.action.Cooldown = policy.Cooldown
		entry.action.Debounce = policy.Debounce
	}
	for sceneID := range d.sceneCooldown {
		if _, present := byScene[sceneID]; !present {
			delete(d.sceneCooldown, sceneID)
		}
	}
	return d.snapshot()
}

func (d *Director) advance(now time.Time) time.Time {
	if d.hasTime && now.Before(d.lastNow) {
		now = d.lastNow
	}
	d.lastNow, d.hasTime = now, true
	var due []*directorEntry
	for _, entry := range d.entries {
		if entry.pending && !now.Before(entry.readyAt) {
			due = append(due, entry)
		}
	}
	// Applying scheduled work at its original time makes late polling equivalent
	// to timely polling, including TTL, cooldown and persistent replacements.
	slices.SortFunc(due, func(a, b *directorEntry) int {
		if order := a.readyAt.Compare(b.readyAt); order != 0 {
			return order
		}
		return strings.Compare(a.action.ID, b.action.ID)
	})
	for _, entry := range due {
		d.expire(entry.readyAt)
		d.activate(entry, entry.readyAt)
	}
	d.expire(now)
	return now
}

func (d *Director) activate(entry *directorEntry, at time.Time) {
	if entry.action.Mode == DirectorSet {
		if previous := d.entries[d.persistentID]; previous != nil && previous != entry {
			previous.active = false
			if !at.Before(previous.cooldownUntil) {
				delete(d.entries, previous.action.ID)
			}
		}
		d.persistentID = entry.action.ID
	}
	entry.active, entry.pending = true, false
	entry.activatedAt, entry.readyAt = at, time.Time{}
	if entry.action.Duration > 0 {
		entry.expiresAt = at.Add(entry.action.Duration)
	}
	if entry.action.Cooldown > 0 {
		entry.cooldownUntil = at.Add(entry.action.Cooldown)
		d.sceneCooldown[entry.action.SceneID] = entry.cooldownUntil
	}
}

func (d *Director) expire(now time.Time) {
	for id, entry := range d.entries {
		if entry.active && !entry.expiresAt.IsZero() && !now.Before(entry.expiresAt) {
			entry.active = false
			entry.expiresAt = time.Time{}
		}
		if !entry.active && !entry.pending && !now.Before(entry.cooldownUntil) {
			delete(d.entries, id)
		}
	}
	for sceneID, deadline := range d.sceneCooldown {
		if !now.Before(deadline) {
			delete(d.sceneCooldown, sceneID)
		}
	}
}

func (d *Director) overlayCount() int {
	count := 0
	for _, entry := range d.entries {
		if entry.action.Mode == DirectorOverlay && (entry.active || entry.pending) {
			count++
		}
	}
	return count
}

func (d *Director) snapshot() DirectorSnapshot {
	snapshot := DirectorSnapshot{}
	for _, entry := range d.entries {
		activation := DirectorActivation{DirectorAction: entry.action, ActivatedAt: entry.activatedAt, ExpiresAt: entry.expiresAt, ReadyAt: entry.readyAt}
		if entry.active {
			snapshot.Active = append(snapshot.Active, activation)
		}
		if entry.pending {
			snapshot.Pending = append(snapshot.Pending, activation)
		}
		for _, deadline := range []time.Time{entry.expiresAt, entry.readyAt, entry.cooldownUntil} {
			if deadline.After(d.lastNow) && (snapshot.NextDeadline.IsZero() || deadline.Before(snapshot.NextDeadline)) {
				snapshot.NextDeadline = deadline
			}
		}
	}
	for _, deadline := range d.sceneCooldown {
		if deadline.After(d.lastNow) && (snapshot.NextDeadline.IsZero() || deadline.Before(snapshot.NextDeadline)) {
			snapshot.NextDeadline = deadline
		}
	}
	slices.SortFunc(snapshot.Active, directorCompare)
	slices.SortFunc(snapshot.Pending, func(a, b DirectorActivation) int {
		if order := a.ReadyAt.Compare(b.ReadyAt); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	for i := range snapshot.Active {
		activation := &snapshot.Active[i]
		if activation.Mode == DirectorOverlay {
			snapshot.Overlays = append(snapshot.Overlays, *activation)
		} else {
			if snapshot.Scene != nil {
				snapshot.RestoreSceneID = snapshot.Scene.SceneID
			}
			snapshot.Scene = activation
		}
	}
	return snapshot
}

func directorCompare(a, b DirectorActivation) int {
	if order := cmp.Compare(a.Priority, b.Priority); order != 0 {
		return order
	}
	if order := a.ActivatedAt.Compare(b.ActivatedAt); order != 0 {
		return order
	}
	return strings.Compare(a.ID, b.ID)
}

func directorToken(value string) bool {
	if len(value) == 0 || len(value) > 128 || value == "." || value == ".." {
		return false
	}
	for _, c := range value {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' {
			continue
		}
		return false
	}
	return true
}
