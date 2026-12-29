package app

import (
	"context"
	"os"
	"strings"

	"streambridge/internal/recording"
)

// Capture the exact active recorder and release the gateway lock before disk
// I/O. Recorder lookups never fall back from a virtual channel to its parent.
func (g *Gateway) streamRecorder(id string) *recording.Recorder {
	if g == nil {
		return nil
	}
	source, channel, virtual := strings.Cut(id, "#")
	g.mu.Lock()
	defer g.mu.Unlock()
	in := g.inputs[source]
	if in == nil {
		return nil
	}
	if virtual {
		return in.virtualRecorders[channel]
	}
	return in.recorder
}

func (g *Gateway) RecordingFiles(ctx context.Context, id, before string, limit int) (recording.CatalogPage, error) {
	return g.streamRecorder(id).ListCompleted(ctx, before, limit)
}

func (g *Gateway) OpenRecording(id, name string) (*os.File, recording.File, error) {
	return g.streamRecorder(id).OpenCompleted(name)
}
