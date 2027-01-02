package enhance

import "time"

// ColorStatus describes the selected region of the unadjusted source. A
// monochrome signal alone cannot establish that an IR illuminator is on.
type ColorStatus struct {
	State      string `json:"state"`
	Candidates int    `json:"candidates"`
	RedBlue    int    `json:"red_blue"`
	Correction int    `json:"correction"`
}

type colorTrend struct {
	state string
	count int
	step  int
}

// SampleRGB runs on the sparse 64×36 branch. Only use moderately bright,
// weakly saturated samples spanning different gray levels for white balance.
// This avoids neutralizing a colored wall or a monochromatic light source.
func (c *Controller) SampleRGB(pixels *[Pixels * 3]byte, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var gray [Pixels]byte
	var included, candidates, sum, monochrome int
	var bins [4]int
	for i, enabled := range c.mask {
		if !enabled {
			continue
		}
		included++
		r, g, b := int(pixels[3*i]), int(pixels[3*i+1]), int(pixels[3*i+2])
		y := (299*r + 587*g + 114*b + 500) / 1000
		gray[i] = byte(y)
		span := max(r, g, b) - min(r, g, b)
		if span <= 3 {
			monochrome++
		}
		if y < 40 || y > 216 || span > 44 || abs(r+b-2*g) > 22 {
			continue
		}
		bins[y/64]++
		candidates++
		sum += r - b
	}
	if c.settings.AutoColor {
		if c.status.Color == nil {
			c.status.Color = new(ColorStatus)
		}
		colors := c.status.Color
		colors.Candidates = 100 * candidates / max(1, included)
		colors.RedBlue = rounded(float64(sum) / float64(max(1, candidates)))
		ranges := 0
		for _, n := range bins {
			if n >= max(8, candidates/12) {
				ranges++
			}
		}
		switch {
		case monochrome*100 >= 98*included && candidates >= 32:
			colors.State = "monochrome"
		case colors.Candidates < 15 || candidates < 32 || ranges < 2:
			colors.State = "insufficient"
		case colors.RedBlue >= 9:
			colors.State = "warm"
		case colors.RedBlue <= -9:
			colors.State = "cool"
		default:
			colors.State = "balanced"
		}
		if c.color.state != colors.State {
			c.color.count = 0
			c.color.state = colors.State
		}
		c.color.count = min(3, c.color.count+1)
	}
	c.sample(&gray, now)
}

// Each step changes chroma gamma by 2%. The static style offset is added
// separately. Two agreeing samples precede the first correction. Missing
// evidence and monochrome sources move the adjustment back toward neutral.
func (c *Controller) correction(now time.Time, sampled bool) int {
	colors := c.status.Color
	if colors == nil {
		return 0
	}
	colors.State = c.color.state
	e := c.settings
	switch {
	case e.Mode != "auto" || e.StrengthPercent() == 0 || now.Before(c.until):
		c.color.step = 0
	case sampled && !e.Locked && c.color.count >= 2:
		target := 0
		if colors.State == "warm" || colors.State == "cool" {
			target = rounded(-float64(colors.RedBlue*e.StrengthPercent()) / 600)
		}
		c.color.step += min(1, max(-1, min(4, max(-4, target))-c.color.step))
	}
	if c.color.state == "monochrome" && c.color.count >= 3 && c.night {
		colors.State = "night_monochrome"
	}
	colors.Correction = c.color.step * 2
	if c.color.step < 0 {
		return c.color.step + 10
	}
	return c.color.step
}

func abs(n int) int { return max(n, -n) }
