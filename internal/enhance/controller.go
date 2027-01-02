package enhance

import (
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"streambridge/internal/config"
)

// Status excludes images, text and the values of all external variables.
type Status struct {
	Stats
	Mode               string          `json:"mode"`
	Reason             string          `json:"reason"`
	Environment        string          `json:"environment"`
	EnvironmentInputs  []string        `json:"environment_inputs,omitempty"`
	EnvironmentIgnored int             `json:"environment_ignored,omitempty"`
	Confidence         int             `json:"confidence"`
	Gamma              float64         `json:"gamma"`
	ContrastGain       int             `json:"contrast_gain"`
	Samples            uint64          `json:"samples"`
	SampledAt          time.Time       `json:"sampled_at"`
	Reference          *Stats          `json:"reference,omitempty"`
	ReferenceAt        time.Time       `json:"reference_at,omitzero"`
	Baseline           *HourlyBaseline `json:"baseline,omitempty"`
	BaselineStorage    string          `json:"baseline_storage,omitempty"`
	Color              *ColorStatus    `json:"color,omitempty"`
	DetailArea         string          `json:"detail_area,omitempty"`
	Detail             DetailEvidence  `json:"detail,omitzero"`
	Score              int             `json:"score"`
	Alert              bool            `json:"alert"`
	Held               bool            `json:"held"`
	Health             []string        `json:"health,omitempty"`
}

// Controller belongs to one active rendition. Frames only load the small
// packed setting. Measurement and configuration changes use the slow lock.
type Controller struct {
	code            atomic.Uint32
	mu              sync.Mutex
	settings        *config.Enhancement
	until           time.Time
	mask            [Pixels]bool
	status          Status
	environment     *Environment
	night           bool
	last            uint64
	repeats         int
	candidate       string
	count           int
	poorSamples     int
	alertSamples    int
	color           colorTrend
	hourly          *baselineHistory
	storage         Storage
	identity        string
	gamma, contrast float64
}

type HourlyBaseline struct {
	Hour           int    `json:"hour"`
	Samples        uint32 `json:"samples"`
	Mean           int    `json:"mean"`
	Sharpness      int    `json:"sharpness"`
	MeanDelta      int    `json:"mean_delta"`
	SharpnessDelta int    `json:"sharpness_delta"`
	Sample         string `json:"sample,omitempty"`
	DetailSamples  int    `json:"detail_samples,omitempty"`
}

func New(settings *config.Enhancement) *Controller {
	return NewWithStorage(settings, nil, "")
}

func NewWithStorage(settings *config.Enhancement, storage Storage, identity string) *Controller {
	c := &Controller{gamma: 1, storage: storage, identity: identity}
	c.Configure(settings, time.Now())
	return c
}

func (c *Controller) Configure(e *config.Enhancement, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	prev := c.settings
	regionChanged := prev == nil || !slices.Equal(prev.Regions, e.Regions)
	if regionChanged || prev.AutoColor != e.AutoColor || prev.Baseline != e.Baseline || prev.PersistBaseline != e.PersistBaseline {
		c.checkpoint()
		c.hourly = nil
		c.status.Baseline = nil
	}
	if regionChanged {
		c.mask = e.MeterMask()
		c.status = Status{}
		c.last, c.repeats, c.count = 0, 0, 0
		c.candidate = ""
		c.color = colorTrend{}
	}
	if prev != nil && prev.AutoColor != e.AutoColor {
		c.color = colorTrend{}
		c.status.Color = nil
	}
	if prev != nil && (prev.Reference != e.Reference || prev.ReferenceFile != e.ReferenceFile) {
		c.status.Reference = nil
		c.status.DetailArea = ""
		c.status.Detail = DetailEvidence{}
		c.status.ReferenceAt = time.Time{}
	}
	if regionChanged || prev.AlertBelow != e.AlertBelow {
		c.poorSamples, c.alertSamples = 0, 0
		c.status.Alert = false
	}
	c.settings = e
	if e.Baseline && c.hourly == nil {
		c.openBaseline(now)
	}
	c.until, _ = time.Parse(time.RFC3339, e.OverrideUntil)
	c.adjust(now, false)
}

// QualityAlert deliberately excludes the input samples, external hints and
// diagnostics. A missing reading must never clear a latched workflow alert.
type QualityAlert struct {
	Known, Raised    bool
	Score, Threshold int
	SampledAt        time.Time
}

func (c *Controller) QualityAlert(now time.Time) QualityAlert {
	if c == nil || !c.mu.TryLock() {
		return QualityAlert{}
	}
	defer c.mu.Unlock()
	s := &c.status
	if c.settings == nil || c.settings.AlertBelow == 0 || c.alertSamples < 3 || c.poorSamples != 0 && !s.Alert ||
		now.Before(s.SampledAt) || now.Sub(s.SampledAt) > c.alertFreshness() {
		return QualityAlert{}
	}
	return QualityAlert{Known: true, Raised: s.Alert, Score: s.Score, Threshold: c.settings.AlertBelow, SampledAt: s.SampledAt}
}

func (c *Controller) alertFreshness() time.Duration {
	return time.Duration(2*c.settings.Interval()+1) * time.Second
}

func (c *Controller) SetReference(stats Stats, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status.Reference = &stats
	c.status.DetailArea = ""
	c.status.Detail = DetailEvidence{}
	c.status.ReferenceAt = now
}

func (c *Controller) Snapshot() *Status {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.status
	if c.hourly != nil {
		s.BaselineStorage = c.hourly.state
	}
	s.Health = slices.Clone(s.Health)
	s.EnvironmentInputs = slices.Clone(s.EnvironmentInputs)
	if s.Color != nil {
		copy := *s.Color
		s.Color = &copy
	}
	if s.Reference != nil {
		copy := *s.Reference
		s.Reference = &copy
	}
	if s.Baseline != nil {
		copy := *s.Baseline
		s.Baseline = &copy
	}
	return &s
}

func (c *Controller) Sample(gray *[Pixels]byte, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sample(gray, now)
}

func (c *Controller) sample(gray *[Pixels]byte, now time.Time) {
	s := &c.status
	stats, sum := measure(gray, &c.mask, c.settings.Reference > 0 || s.Reference != nil)
	if s.Samples > 0 && sum == c.last {
		c.repeats++
	} else {
		c.repeats = 0
	}
	c.last = sum
	s.Stats = stats
	s.Samples++
	if now.Before(s.SampledAt) || now.Sub(s.SampledAt) > c.alertFreshness() {
		c.poorSamples, c.alertSamples = 0, 0
	}
	s.SampledAt = now
	if c.settings.Reference > 0 && s.Reference == nil {
		ref := stats
		s.Reference = &ref
		s.ReferenceAt = now
	}
	s.Health = s.Health[:0]
	if s.Shadows >= 75 {
		s.Health = append(s.Health, "underexposed")
	}
	if s.Highlights >= 50 {
		s.Health = append(s.Health, "overexposed")
	}
	if s.Contrast < 10 && (s.Shadows > 92 || s.Highlights > 92) {
		s.Health = append(s.Health, "possible_obstruction")
	}
	if c.repeats >= 3 {
		s.Health = append(s.Health, "unchanged")
	}
	changedView := s.Reference != nil && sceneChanged(s.Stats, *s.Reference)
	if changedView {
		s.Health = append(s.Health, "view_changed")
	}
	c.trackDetail(now, changedView)
	c.updateBaseline(now)
	s.Score = max(0, 100-17*len(s.Health)-min(30, s.Noise))
	c.alertSamples = min(c.alertSamples+1, 3)
	if c.settings.AlertBelow > 0 && s.Score < c.settings.AlertBelow {
		c.poorSamples = min(c.poorSamples+1, 3)
	} else {
		c.poorSamples = 0
	}
	s.Alert = c.poorSamples == 3
	c.adjust(now, true)
}

// Remove the global exposure offset from a coarse comparison. This flags
// large spatial changes for inspection, including real objects in motion.
func sceneChanged(current, reference Stats) bool {
	var total, count int
	for i, value := range current.regions {
		if value >= 0 && reference.regions[i] >= 0 {
			delta := value - reference.regions[i] - (current.Mean - reference.Mean)
			total += max(delta, -delta)
			count++
		}
	}
	return count > 1 && total > 40*count
}

func (c *Controller) updateBaseline(now time.Time) {
	if !c.settings.Baseline {
		return
	}
	s := &c.status
	hour := now.Hour()
	h := &c.hourly.buckets[hour]
	current := h.Current(now)
	if !current {
		*h = Bucket{Mean: float64(s.Mean), Sharpness: float64(s.Sharpness)}
	}
	if s.Baseline == nil {
		s.Baseline = &HourlyBaseline{}
	}
	previous := *s.Baseline
	mean, sharpness := rounded(h.Mean), rounded(h.Sharpness)
	b := HourlyBaseline{Hour: hour, Samples: h.Samples, Mean: mean, Sharpness: sharpness,
		MeanDelta: s.Mean - mean, SharpnessDelta: s.Sharpness - sharpness, Sample: "accepted"}
	switch {
	case h.Samples >= 6 && abs(b.MeanDelta) > 48:
		b.Sample = "exposure_outlier"
		s.Health = append(s.Health, "baseline_deviation")
	case h.Samples >= 6 && sharpness >= 18 && s.Sharpness*2 < sharpness && abs(b.MeanDelta) <= 28 && s.Shadows+s.Highlights <= 55:
		b.Sample = "detail_outlier"
		b.DetailSamples = 1
		if current && previous.Hour == hour {
			b.DetailSamples = min(previous.DetailSamples+1, 3)
		}
		if b.DetailSamples == 3 {
			s.Health = append(s.Health, "baseline_detail_deviation")
		}
	default:
		h.Samples = min(h.Samples+1, 10000)
		h.Last = now.Unix()
		weight := 1 / float64(min(h.Samples, 64))
		h.Mean += weight * (float64(s.Mean) - h.Mean)
		h.Sharpness += weight * (float64(s.Sharpness) - h.Sharpness)
		c.hourly.dirty = true
	}
	*s.Baseline = b
	if c.hourly.key != "" && !now.Before(c.hourly.next) {
		c.checkpoint()
		c.hourly.next = now.Add(baselineInterval)
	}
}

func (c *Controller) adjust(now time.Time, sampled bool) {
	s, e := &c.status, c.settings
	s.Mode = e.Mode
	s.Confidence = min(99, 45+min(30, s.Coverage/3)+int(min(3, s.Samples))*8)
	if s.Contrast < 10 {
		s.Confidence = min(45, s.Confidence)
	}
	if s.Samples == 0 {
		s.Confidence = 0
	}
	s.Held = false
	hint := c.hint(now)
	gamma := e.Gamma
	if gamma == 0 {
		gamma = 1
	}
	gain := float64(e.Contrast)
	strength := float64(e.StrengthPercent()) / 100
	gamma += float64(e.Shadows) * 0.004
	switch {
	case e.Mode == "analyze":
		s.Reason = "analysis"
		c.gamma, c.contrast = 1, 0
	case strength == 0:
		s.Reason = "neutral"
		c.gamma, c.contrast = 1, 0
	case e.Mode == "manual" || now.Before(c.until):
		s.Reason = "manual"
		if e.Mode == "auto" {
			s.Reason = "override"
		}
		c.gamma = 1 + (gamma-1)*strength
		c.contrast = gain * strength
	case e.Locked:
		s.Reason = "locked"
		s.Held = true
		if s.Samples == 0 {
			c.gamma = 1 + (gamma-1)*strength
			c.contrast = gain * strength
		}
	case s.Samples == 0:
		s.Reason = "waiting"
	default:
		// A single flash or headlights covering a small part of the frame must
		// not dim the whole image. Keep the last estimate through a band of ±8.
		reason := "balanced"
		delta := 0.0
		switch {
		case s.Shadows >= 30 && s.Highlights >= 8:
			reason, delta = "backlit", 0.38
			gain -= 6
		case s.P50 < 84 || c.candidate == "dark" && s.P50 < 100:
			reason, delta = "dark", clamp(float64(110-s.P50)/105, 0.15, 0.95)
		case s.P50 > 174 || c.candidate == "bright" && s.P50 > 158:
			reason, delta = "bright", -clamp(float64(s.P50-152)/300, 0.08, 0.28)
		case s.Contrast < 80 && s.Noise < 26:
			reason = "flat"
			gain += 12
		}
		s.Reason = reason
		if !sampled {
			s.Held = true
			break
		}
		if c.candidate != reason {
			c.candidate, c.count = reason, 0
		}
		c.count = min(c.count+1, 3)
		if c.count < 2 {
			s.Held = true
			break
		}
		if s.Confidence < 50 {
			delta *= 0.6
		}
		if s.Highlights > 10 && delta > 0 {
			delta *= 1 - float64(e.Highlights)/200
		}
		target := 1 + (gamma-1+delta+hint)*strength
		c.gamma += clamp(target-c.gamma, -0.12, 0.12)
		c.contrast += clamp(gain*strength-c.contrast, -4, 4)
	}
	c.gamma = clamp(c.gamma, 0.72, 2.28)
	c.contrast = clamp(c.contrast, -24, 24)
	level := rounded((c.gamma - 0.72) / 0.04)
	contrast := rounded(c.contrast/2) + 12
	s.Gamma = math.Round((0.72+float64(level)*0.04)*100) / 100
	s.ContrastGain = 2 * (contrast - 12)
	color := c.correction(now, sampled)
	c.code.Store(uint32(color*1000 + level*25 + contrast))
}

// Code packs 9 color levels × 40 gamma levels × 25 contrast levels. The
// private decoder transport strips this before any time-based layer.
func (c *Controller) Code() uint16 { return uint16(c.code.Load()) }
