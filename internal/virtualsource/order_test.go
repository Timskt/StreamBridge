//go:build !lite && !liteweb

package virtualsource

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/config"
)

func testOrder(seed uint64, weights ...int) program {
	p := program{order: &playlistOrder{seed: seed, round: -1}}
	for i, weight := range weights {
		item := config.VirtualItem{Weight: weight, Repeat: (i % 3) + 1}
		length := time.Duration(i+1) * 100 * time.Millisecond
		p.items = append(p.items, programItem{index: i, item: item, length: length})
		p.cycle += length * time.Duration(item.Repeat*max(1, weight))
	}
	return p.forRound(0)
}

func TestProgramOrderSeeksAndNavigatesByOccurrence(t *testing.T) {
	for _, weights := range [][]int{{0}, {0, 0}, {0, 0, 0}, {0, 0, 0, 0, 0}, {2, 1, 5}, {1, 100, 1}} {
		base := testOrder(182, weights...)
		original := slices.Clone(base.order.slots)
		previous := -1
		changed := false
		for round := range 50 {
			start := time.Duration(round) * base.cycle
			p, at := base.atRound(start, true)
			if at != 0 || p.order.round != int64(round) {
				t.Fatal("round boundary lost")
			}
			changed = changed || !slices.Equal(p.order.slots, original)
			totals := make([]int, len(weights))
			for i := range p.slots() {
				item := p.slot(i)
				if len(weights) > 1 && weights[0] == 0 && item.index == previous {
					t.Fatalf("shuffle repeated %d at round %d, slot %d", item.index, round, i)
				}
				previous = item.index
				totals[item.index]++
				entry := p.slotStart(i)
				end := p.slotStart(i + 1)
				sample := p.position(end - time.Nanosecond)
				if sample.item.index != item.index || sample.offset != item.length-time.Nanosecond || sample.untilNextItem != time.Nanosecond {
					t.Fatalf("last sample of slot %d: %+v", i, sample)
				}
				next, ok := base.destination(ProgramCommand{Action: "next"}, start+end-time.Nanosecond, true, availability{})
				if !ok || next != start+end {
					t.Fatalf("next at %d: %s instead of %s", i, next, start+end)
				}
				prev, ok := base.destination(ProgramCommand{Action: "previous"}, next, true, availability{})
				if !ok || prev != start+entry {
					t.Fatalf("previous at %d: %s instead of %s", i, prev, start+entry)
				}
				if totals[item.index] == 1 {
					jump, ok := base.destination(ProgramCommand{Action: "jump", ItemIndex: item.index + 1}, start, true, availability{})
					if !ok || jump != start+entry {
						t.Fatalf("jump %d landed at %v", item.index+1, jump)
					}
				}
			}
			for i, got := range totals {
				if got != max(1, weights[i]) {
					t.Fatalf("quota %v, got %v", weights, totals)
				}
			}
			if p.slotStart(p.slots()) != base.cycle || !slices.Equal(original, base.order.slots) {
				t.Fatal("program duration changed or the original plan was mutated")
			}
		}
		if len(weights) > 2 && !changed {
			t.Fatal("rounds never reshuffled")
		}
		far := time.Duration(100*365*24)*time.Hour + 3*time.Second
		x, phase := base.atRound(far, true)
		y, same := testOrder(182, weights...).atRound(far, true)
		if phase != same || !slices.Equal(x.order.slots, y.order.slots) || !reflect.DeepEqual(x.position(phase), y.position(same)) {
			t.Fatal("wall clock seek differs after restart")
		}
	}
}

func TestProgramOrderSpeedTiming(t *testing.T) {
	meta := assets.Metadata{Kind: "video", VideoDurationSeconds: 1.2}
	for _, test := range []struct {
		speed, durationMS int
		expected          time.Duration
	}{
		{0, 0, time.Second}, {50, 0, 2 * time.Second}, {200, 0, 500 * time.Millisecond},
		{125, 750, 600 * time.Millisecond}, {150, 751, 600 * time.Millisecond}, {200, 1, 100 * time.Millisecond},
	} {
		item := config.VirtualItem{File: "video.mp4", StartMS: 200, DurationMS: test.durationMS, SpeedPct: test.speed}
		got, err := itemLength(item, meta, 10)
		if err != nil || got != test.expected {
			t.Errorf("speed %d, duration %d: %s, %v", test.speed, test.durationMS, got, err)
		}
	}
}

func BenchmarkVirtualProgramPosition(b *testing.B) {
	p := testOrder(7, slices.Repeat([]int{100}, 32)...)
	b.ReportAllocs()
	at := time.Duration(0)
	for b.Loop() {
		pos := p.position(at)
		at = (at + pos.untilNextItem) % p.cycle
	}
}
