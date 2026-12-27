package filter

import "sync"

// AnimationClock keeps keyframe evaluation relative to the first decoded
// picture of an active rendition while its FFmpeg encoder is restarted.
type AnimationClock struct {
	mu           sync.Mutex
	originPTS90k int64
	set          bool
}

func NewAnimationClock() *AnimationClock {
	return &AnimationClock{}
}

// Offset returns source-time ticks from the first picture seen by this clock.
func (c *AnimationClock) Offset(pts90k int64) int64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.set {
		c.originPTS90k = pts90k
		c.set = true
	}
	return pts90k - c.originPTS90k
}

func (c *AnimationClock) Reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.originPTS90k = 0
	c.set = false
	c.mu.Unlock()
}
