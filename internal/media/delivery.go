package media

import (
	"cmp"
	"slices"
	"sync"
	"time"
)

// Video at 1 fps is supported. Two missed frames are tolerated, but a longer
// gap is never charged to the clock, including across transport reconnects.
const deliveryStall = 3 * time.Second

// OnFirstDelivery arms a wakeup for a complete picture, even though the
// first picture establishes the time origin and accrues no elapsed time.
const OnFirstDelivery time.Duration = -1

type DeliveryTarget struct {
	Protocol string `json:"protocol"`
	ID       string `json:"id"`
}

type deliveryClocks struct {
	all     *DeliveryClock
	targets map[DeliveryTarget]*DeliveryClock
}

type deliveryPoint struct {
	target DeliveryTarget
	at     time.Time
	// Gaps not yet covered between at and the latest counted interval.
	// A slower writer may still close these with its next complete frame.
	uncovered time.Duration
}

// DeliveryClock belongs to one output rendition. Only network writers report
// successful complete pictures. Preview, recording, SETUP and queued frames
// do not participate. No lock taken here calls back into a gateway or fanout.
type DeliveryClock struct {
	mu      sync.Mutex
	points  map[*queueObservation]deliveryPoint
	last    time.Time
	through time.Time
	total   time.Duration
	resetAt time.Duration
	frames  uint64
	after   uint64
	next    time.Duration
	wake    chan<- struct{}
}

type DeliveryProgress struct {
	Total      time.Duration
	Continuous time.Duration
	Live       bool
	Stalled    bool
	Frames     uint64
	Targets    []DeliveryTarget
}

// TrackDeliveries is owned by the rendition scheduler. A clock stays attached
// while at least one rule uses it. The published set is immutable for writers.
func (f *Fanout) TrackDeliveries(all bool, targets ...DeliveryTarget) *DeliveryClock {
	old := f.delivery.Load()
	if !all && len(targets) == 0 {
		if old != nil {
			f.delivery.Store(nil)
			old.disarm()
		}
		return nil
	}
	if old != nil && (old.all != nil) == all && len(old.targets) == len(targets) {
		same := true
		for _, target := range targets {
			if old.targets[target] == nil {
				same = false
				break
			}
		}
		if same {
			return old.all
		}
	}
	next := &deliveryClocks{}
	if all {
		if old != nil {
			next.all = old.all
		}
		if next.all == nil {
			next.all = new(DeliveryClock)
		}
	}
	if len(targets) != 0 {
		next.targets = make(map[DeliveryTarget]*DeliveryClock, len(targets))
		for _, target := range targets {
			var clock *DeliveryClock
			if old != nil {
				clock = old.targets[target]
			}
			if clock == nil {
				clock = new(DeliveryClock)
			}
			next.targets[target] = clock
		}
	}
	f.delivery.Store(next)
	if old != nil {
		if old.all != nil && next.all == nil {
			old.all.Arm(0, nil)
		}
		for target, clock := range old.targets {
			if next.targets[target] == nil {
				clock.Arm(0, nil)
			}
		}
	}
	return next.all
}

func (f *Fanout) DeliveryClock(target DeliveryTarget) *DeliveryClock {
	if clocks := f.delivery.Load(); clocks != nil {
		if target == (DeliveryTarget{}) {
			return clocks.all
		}
		return clocks.targets[target]
	}
	return nil
}

// DisarmDeliveries detaches a scheduler wake channel without resetting clocks.
func (f *Fanout) DisarmDeliveries() {
	if clocks := f.delivery.Load(); clocks != nil {
		clocks.disarm()
	}
}

func (set *deliveryClocks) disarm() {
	if set.all != nil {
		set.all.Arm(0, nil)
	}
	for _, clock := range set.targets {
		clock.Arm(0, nil)
	}
}

// VideoDelivered commits the interval since the previous successful write on
// this subscription. Multiple targets covering the same time count it once.
func (g PublicationGuard) VideoDelivered(target DeliveryTarget) {
	if g.input == nil || g.queue == nil || target.Protocol == "" {
		return
	}
	clocks := g.input.delivery.Load()
	if clocks == nil {
		return
	}
	if clocks.all != nil {
		clocks.all.record(g, target)
	}
	if clock := clocks.targets[target]; clock != nil {
		clock.record(g, target)
	}
}

func (c *DeliveryClock) record(g PublicationGuard, target DeliveryTarget) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if g.queue.live.Load() == nil || !g.Current() {
		return
	}
	now := time.Now()
	if c.points == nil {
		c.points = make(map[*queueObservation]deliveryPoint)
	}
	if c.last.IsZero() || now.Sub(c.last) > deliveryStall {
		c.resetAt = c.total
		c.through = now
	}
	previous := c.points[g.queue]
	if !previous.at.IsZero() && now.Sub(previous.at) <= deliveryStall {
		c.cover(previous, now)
	}
	c.last = now
	c.frames++
	c.points[g.queue] = deliveryPoint{target: target, at: now}
	c.notifyDue()
}

// Most pictures overlap the preceding delivery, including steady staggered
// streams. Only a disjoint interval or a writer filling a gap needs to update
// its peers. Space stays bounded by live subscriptions even under churn.
func (c *DeliveryClock) cover(previous deliveryPoint, now time.Time) {
	start := c.through
	if previous.at.After(start) {
		// A new viewer has delivered two frames before another viewer's
		// earlier first frame was followed by a second one.
		for queue, point := range c.points {
			if point.at.Before(previous.at) && now.Sub(point.at) <= deliveryStall {
				point.uncovered += previous.at.Sub(laterTime(point.at, start))
				c.points[queue] = point
			}
		}
		start = previous.at
	} else if previous.uncovered > 0 {
		// Uncovered intervals since a later point are always a subset of
		// those since an earlier point, so subtract the covered suffix.
		for queue, point := range c.points {
			if point.uncovered > 0 {
				point.uncovered = max(0, point.uncovered-previous.uncovered)
				c.points[queue] = point
			}
		}
	}
	c.total += now.Sub(start) + previous.uncovered
	c.through = now
}

func laterTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// EndDelivery detaches a transport which keeps its subscription alive during
// an idle grace period. Subscriber.Stop also performs this cleanup.
func (g PublicationGuard) EndDelivery() {
	if g.input != nil {
		g.input.endDelivery(g.queue)
	}
}

func (f *Fanout) endDelivery(queue *queueObservation) {
	if clocks := f.delivery.Load(); clocks != nil {
		if clocks.all != nil {
			clocks.all.remove(queue)
		}
		for _, clock := range clocks.targets {
			clock.remove(queue)
		}
	}
}

func (c *DeliveryClock) remove(queue *queueObservation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	point, ok := c.points[queue]
	if !ok {
		return
	}
	delete(c.points, queue)
	if len(c.points) == 0 {
		c.points = nil
		c.last = time.Time{}
		c.resetAt = c.total
	} else if point.at.Equal(c.last) {
		c.last = time.Time{}
		for _, other := range c.points {
			if other.at.After(c.last) {
				c.last = other.at
			}
		}
	}
}

// Arm sets one absolute threshold for all rules. Recheck while holding mu so
// a writer crossing it during a configuration change cannot lose the wakeup.
func (c *DeliveryClock) Arm(next time.Duration, wake chan<- struct{}) {
	c.ArmFrom(next, 0, wake)
}

// ArmFrom can wait for a new complete video frame even when this clock
// has already met an elapsed-time threshold before a rule was restored.
func (c *DeliveryClock) ArmFrom(next time.Duration, after uint64, wake chan<- struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next, c.after, c.wake = next, after, wake
	if !c.last.IsZero() && time.Since(c.last) <= deliveryStall {
		c.notifyDue()
	}
}

func (c *DeliveryClock) notifyDue() {
	if c.frames > c.after && (c.next == OnFirstDelivery || c.next > 0 && c.total >= c.next) {
		c.next = 0
		select {
		case c.wake <- struct{}{}:
		default:
		}
	}
}

// Progress only enumerates targets for an explicit diagnostics request.
func (c *DeliveryClock) Progress(includeTargets bool) DeliveryProgress {
	c.mu.Lock()
	now := time.Now()
	p := DeliveryProgress{Total: c.total, Frames: c.frames}
	if !c.last.IsZero() {
		p.Stalled = now.Sub(c.last) > deliveryStall
		p.Live = !p.Stalled
		if p.Live {
			p.Continuous = c.total - c.resetAt
		}
	}
	if includeTargets && p.Live {
		for _, point := range c.points {
			if now.Sub(point.at) <= deliveryStall {
				p.Targets = append(p.Targets, point.target)
			}
		}
	}
	c.mu.Unlock()
	slices.SortFunc(p.Targets, func(a, b DeliveryTarget) int {
		return cmp.Or(cmp.Compare(a.Protocol, b.Protocol), cmp.Compare(a.ID, b.ID))
	})
	p.Targets = slices.Compact(p.Targets)
	return p
}
