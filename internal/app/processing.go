package app

import (
	"cmp"
	"slices"

	"streambridge/internal/filter"
	"streambridge/internal/status"
)

// ProcessingBranch identifies a shared encoder independently of its viewers.
// Virtual channels use the same source#channel key as recording status.
type ProcessingBranch struct {
	Source string `json:"source"`
	Filter string `json:"filter,omitempty"`
	filter.ProcessingStatus
}

// Called under the gateway configuration lock, alongside source and GB
// playback observations. OS process statistics are sampled separately.
func (g *Gateway) encodingSamples() []status.EncodingSample {
	if Lite || LiteWeb {
		return nil
	}
	var result []status.EncodingSample
	add := func(source, name, channel string, worker *variant) {
		counts := worker.processing.Counts()
		result = append(result, status.EncodingSample{Source: source, Filter: name, Channel: channel,
			Generation: worker.generation, Starts: counts.Starts, State: counts.State, InputFrames: counts.Input,
			OutputFrames: counts.Output, SkippedFrames: counts.Skipped, DiscardedVideo: counts.DiscardedVideo, Queued: counts.Queued})
	}
	for id, in := range g.inputs {
		for name, worker := range in.variants {
			add(id, name, "", worker)
		}
		in.virtualMu.RLock()
		for channel, worker := range in.virtuals {
			add(id, "", channel, worker)
		}
		in.virtualMu.RUnlock()
	}
	slices.SortFunc(result, func(a, b status.EncodingSample) int {
		return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.Filter, b.Filter), cmp.Compare(a.Channel, b.Channel))
	})
	return result
}

func (g *Gateway) ProcessingStatus() []ProcessingBranch {
	if g == nil || Lite || LiteWeb {
		return nil
	}
	type branch struct {
		source, filterID string
		worker           *variant
	}
	var branches []branch
	g.mu.Lock()
	for id, in := range g.inputs {
		for name, worker := range in.variants {
			branches = append(branches, branch{id, name, worker})
		}
		in.virtualMu.RLock()
		for channel, worker := range in.virtuals {
			branches = append(branches, branch{id + "#" + channel, "", worker})
		}
		in.virtualMu.RUnlock()
	}
	g.mu.Unlock()
	// Never hold configuration locks during OS process queries.
	slices.SortFunc(branches, func(a, b branch) int {
		return cmp.Or(cmp.Compare(a.source, b.source), cmp.Compare(a.filterID, b.filterID))
	})
	result := make([]ProcessingBranch, len(branches))
	for i, b := range branches {
		result[i] = ProcessingBranch{Source: b.source, Filter: b.filterID, ProcessingStatus: b.worker.processingStatus()}
	}
	return result
}

// BranchActivity reads only the requested worker without starting a branch.
func (g *Gateway) BranchActivity(source, filterID, channel string) (string, float64, bool) {
	if g == nil || Lite || LiteWeb {
		return "", 0, false
	}
	g.mu.Lock()
	var worker *variant
	if in := g.inputs[source]; in != nil {
		if channel != "" {
			in.virtualMu.RLock()
			worker = in.virtuals[channel]
			in.virtualMu.RUnlock()
		} else {
			worker = in.variants[filterID]
		}
	}
	g.mu.Unlock()
	if worker == nil {
		return "", 0, false
	}
	return worker.processing.Activity()
}
