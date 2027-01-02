// Package composite provides a demand-driven tiled camera source.
package composite

import (
	"sync"
	"time"

	"streambridge/internal/media"
	"streambridge/internal/status"
)

type Source struct {
	output               *media.Fanout
	mu                   sync.Mutex
	stats                status.Source
	connected, lastFrame time.Time
}

func New(id string, output *media.Fanout) *Source {
	return &Source{output: output, stats: status.Source{
		ID: id, State: "idle", LastFrameSeconds: -1,
		Flow: status.Flow{Generation: status.NewGeneration()},
	}}
}

func (s *Source) Snapshot() status.Source {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stats
	st.Connection = s.connected
	now := time.Now()
	if !s.connected.IsZero() {
		st.ConnectedSeconds = int64(now.Sub(s.connected) / time.Second)
	}
	if !s.lastFrame.IsZero() {
		st.LastFrameSeconds = int64(now.Sub(s.lastFrame) / time.Second)
	}
	st.Overflows = s.output.Overflows()
	st.OversizedFrames = s.output.OversizedFrames()
	st.PSQueue, st.AUQueue = s.output.PSQueueStats(), s.output.AUQueueStats()
	return st
}
