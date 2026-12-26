//go:build !lite && !liteweb

package composite

import (
	"context"
	"errors"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

const (
	delayMaxBytes  = 32 << 20
	delayMaxFrames = 4096
)

var errDelayBudget = errors.New("composite delayed video exceeds its 32 MiB or 4096-frame camera budget")

type viewTrack struct {
	source string
	delay  time.Duration
}

func compositeTracks(cfg config.Composite) ([]viewTrack, [][]int) {
	tracks := make([]viewTrack, 0, len(cfg.Sources))
	tiles := make([][]int, 0, len(cfg.Sources))
	indexes := make(map[viewTrack]int, len(cfg.Sources))
	for tile, source := range cfg.Sources {
		track := viewTrack{source: source, delay: time.Duration(cfg.Tile(tile).DelaySeconds) * time.Second}
		index, exists := indexes[track]
		if !exists {
			index = len(tracks)
			indexes[track] = index
			tracks = append(tracks, track)
			tiles = append(tiles, nil)
		}
		tiles[index] = append(tiles[index], tile)
	}
	return tracks, tiles
}

type delayCursor struct {
	index int
	next  uint64
	delay time.Duration
}

type delayedVideo struct {
	unit media.AccessUnit
	size int
}

// delayBuffer owns immutable Go codec buffers from the unit fanout. The
// slowest cursor releases each entry after all delayed tracks have seen it.
// A non-delayed camera allocates no ring.
type delayBuffer struct {
	ring    []delayedVideo
	cursors []delayCursor
	head    uint64
	tail    uint64
	bytes   int
	live    int
}

func newDelayBuffer(tracks []viewTrack, source string) delayBuffer {
	d := delayBuffer{live: -1}
	for index, track := range tracks {
		if track.source != source {
			continue
		}
		if track.delay == 0 {
			d.live = index
		} else {
			d.cursors = append(d.cursors, delayCursor{index: index, delay: track.delay})
		}
	}
	if len(d.cursors) > 0 {
		d.ring = make([]delayedVideo, delayMaxFrames)
	}
	return d
}

func forwardPicture(ctx context.Context, frames chan<- picture, index int, unit media.AccessUnit) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case frames <- picture{index: index, unit: unit}:
		return nil
	}
}

func (d *delayBuffer) push(ctx context.Context, frames chan<- picture, unit media.AccessUnit) error {
	if d.ring != nil {
		// Advance every view whose shifted capture timestamp has arrived before
		// storing the new unit. Retiming Received preserves the per-track DTS
		// sequence and maps every view onto the same current capture clock.
		releaseUntil := d.tail
		for index := range d.cursors {
			cursor := &d.cursors[index]
			for cursor.next < d.tail {
				entry := d.ring[cursor.next%delayMaxFrames]
				entry.unit.Received = entry.unit.Received.Add(cursor.delay)
				if entry.unit.Received.After(unit.Received) {
					break
				}
				if err := forwardPicture(ctx, frames, cursor.index, entry.unit); err != nil {
					return err
				}
				cursor.next++
			}
			releaseUntil = min(releaseUntil, cursor.next)
		}
		for ; d.head < releaseUntil; d.head++ {
			entry := &d.ring[d.head%delayMaxFrames]
			d.bytes -= entry.size
			*entry = delayedVideo{}
		}
		size := 0
		for _, nalu := range unit.NALUs {
			size += len(nalu)
		}
		if d.tail-d.head >= delayMaxFrames || size > delayMaxBytes-d.bytes {
			return errDelayBudget
		}
		d.ring[d.tail%delayMaxFrames] = delayedVideo{unit: unit, size: size}
		d.tail++
		d.bytes += size
	}
	if d.live >= 0 {
		return forwardPicture(ctx, frames, d.live, unit)
	}
	return nil
}
