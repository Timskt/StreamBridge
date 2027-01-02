// Package enhance operates on sparse luminance samples. It never stores a
// source frame or accepts arbitrary filter expressions or variable values.
package enhance

import (
	"image"
	"math"

	"streambridge/internal/config"
)

const Pixels = config.MeterWidth * config.MeterHeight

type Stats struct {
	Mean         int     `json:"mean"`
	P10          int     `json:"p10"`
	P50          int     `json:"p50"`
	P90          int     `json:"p90"`
	Contrast     int     `json:"contrast"`
	Highlights   int     `json:"highlights"`
	Shadows      int     `json:"shadows"`
	Sharpness    int     `json:"sharpness"`
	Noise        int     `json:"noise"`
	Entropy      float64 `json:"entropy"`
	RegionSpan   int     `json:"region_span"`
	Coverage     int     `json:"coverage"`
	Distribution [16]int `json:"distribution"`
	regions      [4]int
	regionEdges  [4]int
	regionPairs  [4]int
}

// ReferenceImage samples at most 16 points per cell. The image and sparse
// pixels are discarded after computing the same statistics as a live sample.
func ReferenceImage(picture image.Image, mask [Pixels]bool) Stats {
	bounds := picture.Bounds()
	var gray [Pixels]byte
	for i, include := range mask {
		if !include {
			continue
		}
		var total int
		for dy := range 4 {
			y := bounds.Min.Y + (8*(i/config.MeterWidth)+2*dy+1)*bounds.Dy()/(8*config.MeterHeight)
			for dx := range 4 {
				x := bounds.Min.X + (8*(i%config.MeterWidth)+2*dx+1)*bounds.Dx()/(8*config.MeterWidth)
				r, g, b, _ := picture.At(x, y).RGBA()
				total += int((299*r + 587*g + 114*b + 128500) / 257000)
			}
		}
		gray[i] = byte((total + 8) / 16)
	}
	stats, _ := measure(&gray, &mask, true)
	return stats
}

// Avoid retaining thumbnails for freeze detection. A scalar rolling checksum
// is sufficient to distinguish exact repeats. It cannot diagnose a static scene.
func measure(gray *[Pixels]byte, mask *[Pixels]bool, compareDetail bool) (Stats, uint64) {
	var stats Stats
	var histogram [256]int
	var cells [4]int
	var sum, n, shadows, highlights, edges, pairs, noise, smooth int
	var fingerprint uint64
	for i, enabled := range mask {
		if !enabled {
			continue
		}
		raw := gray[i]
		v := int(raw)
		fingerprint = fingerprint*131 + uint64(raw) + 1
		histogram[v]++
		stats.Distribution[v/16]++
		cell := 2*(i/(Pixels/2)) + 2*(i%config.MeterWidth)/config.MeterWidth
		cells[cell]++
		stats.regions[cell] += v
		sum += v
		n++
		if v < 48 {
			shadows++
		}
		if v >= 224 {
			highlights++
		}
		for _, d := range [...]int{1, config.MeterWidth} {
			if i < d || d == 1 && i%config.MeterWidth == 0 || !mask[i-d] {
				continue
			}
			delta := v - int(gray[i-d])
			if delta < 0 {
				delta = -delta
			}
			edges += delta
			pairs++
			if compareDetail && !(d == 1 && i%config.MeterWidth == config.MeterWidth/2 || d == config.MeterWidth && i/config.MeterWidth == config.MeterHeight/2) {
				stats.regionEdges[cell] += delta
				stats.regionPairs[cell]++
			}
			// Second difference on weak edges is a noise proxy, not a calibrated
			// sensor noise measurement. Never include an excluded neighbour.
			if delta <= 12 && i >= 2*d && (d != 1 || i%config.MeterWidth >= 2) && mask[i-2*d] {
				second := v + int(gray[i-2*d]) - 2*int(gray[i-d])
				if second < 0 {
					second = -second
				}
				if second <= 24 {
					noise += second
					smooth++
				}
			}
		}
	}
	if n == 0 {
		return stats, 0
	}
	stats.Mean = (sum + n/2) / n
	lo, hi := 255, 0
	for i, count := range cells {
		if count == 0 {
			stats.regions[i] = -1
			continue
		}
		value := (stats.regions[i] + count/2) / count
		stats.regions[i] = value
		if pairs := stats.regionPairs[i]; pairs >= 64 {
			stats.regionEdges[i] = (stats.regionEdges[i]*3 + pairs/2) / pairs
		} else {
			stats.regionEdges[i] = 0
		}
		lo, hi = min(lo, value), max(hi, value)
	}
	stats.RegionSpan = hi - lo
	for _, count := range stats.Distribution {
		if count != 0 {
			p := float64(count) / float64(n)
			stats.Entropy -= p * math.Log2(p)
		}
	}
	stats.Entropy = math.Round(stats.Entropy*100) / 100
	stats.Shadows = (100*shadows + n/2) / n
	stats.Highlights = (100*highlights + n/2) / n
	stats.Coverage = (100*n + Pixels/2) / Pixels
	stats.Sharpness = min(100, (edges*3+pairs/2)/max(1, pairs))
	stats.Noise = min(100, (noise*4+smooth/2)/max(1, smooth))
	percentile := func(p int) int {
		target := (n*p + 99) / 100
		for v, count := range histogram {
			target -= count
			if target <= 0 {
				return v
			}
		}
		return 255
	}
	stats.P10, stats.P50, stats.P90 = percentile(10), percentile(50), percentile(90)
	stats.Contrast = stats.P90 - stats.P10
	return stats, fingerprint
}

func rounded(v float64) int           { return int(math.Round(v)) }
func clamp(v, lo, hi float64) float64 { return max(lo, min(hi, v)) }
