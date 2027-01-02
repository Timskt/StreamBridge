package enhance

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

const (
	BaselineTTL      = 7 * 24 * time.Hour
	baselineInterval = 10 * time.Minute
)

// Storage accepts a value snapshot or callback without waiting for disk I/O.
// The callback runs once when an accepted read or write finishes.
type Storage interface {
	Load(key string, done func(Baseline, bool)) bool
	Save(key string, snapshot func() Baseline, done func(bool)) bool
}

type Baseline [24]Bucket

type Bucket struct {
	Mean      float64 `json:"mean"`
	Sharpness float64 `json:"sharpness"`
	Samples   uint32  `json:"samples"`
	Last      int64   `json:"last"`
}

func (b Bucket) Current(now time.Time) bool {
	return b.Samples > 0 && b.Last <= now.Unix() && b.Last >= now.Add(-BaselineTTL).Unix()
}

type baselineHistory struct {
	buckets Baseline
	key     string
	state   string
	dirty   bool
	next    time.Time
}

// Called under the measurement lock. The identity includes the applied input
// and rendition IDs and the measurement mask, never URLs or credentials.
func (c *Controller) openBaseline(now time.Time) {
	h := &baselineHistory{state: "memory"}
	c.hourly = h
	if !c.settings.PersistBaseline {
		return
	}
	if c.storage == nil || c.identity == "" {
		h.state = "unavailable"
		return
	}
	var method [Pixels + 1]byte
	if c.settings.AutoColor {
		method[0] = 1
	}
	for i, included := range c.mask {
		if included {
			method[i+1] = 1
		}
	}
	key := sha256.New()
	key.Write([]byte(c.identity))
	key.Write(method[:])
	h.key = hex.EncodeToString(key.Sum(nil))
	h.state = "loading"
	h.next = now.Add(baselineInterval)
	if !c.storage.Load(h.key, func(saved Baseline, ok bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		h.state = "unavailable"
		if !ok {
			return
		}
		h.state = "ready"
		now := time.Now()
		for i, bucket := range saved {
			if !bucket.Current(now) {
				continue
			}
			current := &h.buckets[i]
			if !current.Current(now) {
				*current = bucket
			} else {
				weight := float64(current.Samples) / float64(current.Samples+min(bucket.Samples, 64))
				current.Mean = (1-weight)*bucket.Mean + weight*current.Mean
				current.Sharpness = (1-weight)*bucket.Sharpness + weight*current.Sharpness
				current.Samples = min(10000, current.Samples+bucket.Samples)
			}
			h.state = "restored"
		}
	}) {
		h.state = "unavailable"
	}
}

// Checkpoint is also called after the worker's final sample on idle/exit.
func (c *Controller) Checkpoint() {
	if c != nil {
		c.mu.Lock()
		c.checkpoint()
		c.mu.Unlock()
	}
}

func (c *Controller) checkpoint() {
	h := c.hourly
	if h == nil || h.key == "" || !h.dirty {
		return
	}
	if c.storage.Save(h.key, func() Baseline {
		c.mu.Lock()
		defer c.mu.Unlock()
		return h.buckets
	}, func(ok bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if ok {
			h.state = "saved"
		} else {
			h.state = "unavailable"
			h.dirty = true
		}
	}) {
		h.dirty = false
	} else {
		h.state = "unavailable"
	}
}
