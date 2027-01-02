//go:build !lite && !liteweb

package virtualsource

import (
	"math/rand/v2"
	"sort"
	"time"
)

// Program metadata is shared across rounds. A permutation holds just the
// playable item indexes and end times, never copies of the clips or repeats.
// Sequential and single-file programs do not allocate this index.
type playlistOrder struct {
	seed  uint64
	round int64
	slots []uint8
	ends  []time.Duration
}

func (p program) atRound(at time.Duration, loop bool) (program, time.Duration) {
	at = max(0, at)
	if !loop {
		return p, min(at, p.cycle)
	}
	return p.forRound(int64(at / p.cycle)), at % p.cycle
}

func (p program) forRound(round int64) program {
	if p.order == nil || p.order.round == round {
		return p
	}
	count := 0
	for _, item := range p.items {
		count += max(1, item.item.Weight)
	}
	order := &playlistOrder{seed: p.order.seed, round: round, slots: make([]uint8, 0, count), ends: make([]time.Duration, count)}
	for i, item := range p.items {
		for range max(1, item.item.Weight) {
			order.slots = append(order.slots, uint8(i))
		}
	}
	// Independent per-round seeds make a seek into a wall-clock program
	// constant work regardless of how many years ago it started.
	seedRound := uint64(round)
	if count == 2 {
		// Two unique entries must alternate, including at a loop boundary.
		seedRound = 0
	}
	random := rand.New(rand.NewPCG(order.seed, seedRound))
	for i := count - 1; i > 0; i-- {
		j := random.IntN(i + 1)
		order.slots[i], order.slots[j] = order.slots[j], order.slots[i]
	}
	if round > 0 && count > 2 && count == len(p.items) {
		// Fisher–Yates places the last slot on its first draw. Swapping only
		// the first two slots preserves that property for the next round.
		previous := rand.New(rand.NewPCG(order.seed, uint64(round-1)))
		if int(order.slots[0]) == previous.IntN(count) {
			order.slots[0], order.slots[1] = order.slots[1], order.slots[0]
		}
	}
	var elapsed time.Duration
	for i, id := range order.slots {
		item := p.items[id]
		elapsed += item.length * time.Duration(item.item.Repeat)
		order.ends[i] = elapsed
	}
	p.order = order
	return p
}

func (p program) slots() int {
	if p.order != nil {
		return len(p.order.slots)
	}
	return len(p.items)
}

func (p program) slot(index int) programItem {
	if p.order != nil {
		index = int(p.order.slots[index])
	}
	return p.items[index]
}

func (p program) slotStart(index int) time.Duration {
	if index == 0 {
		return 0
	}
	if p.order != nil {
		return p.order.ends[index-1]
	}
	var elapsed time.Duration
	for _, item := range p.items[:index] {
		elapsed += item.length * time.Duration(item.item.Repeat)
	}
	return elapsed
}

func (p program) slotAt(at time.Duration) int {
	if at >= p.cycle {
		return p.slots() - 1
	}
	if p.order != nil {
		return sort.Search(len(p.order.ends), func(i int) bool { return p.order.ends[i] > at })
	}
	for i, item := range p.items {
		at -= item.length * time.Duration(item.item.Repeat)
		if at < 0 {
			return i
		}
	}
	return len(p.items) - 1
}
