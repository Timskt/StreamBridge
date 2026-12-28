package app

import (
	"cmp"
	"slices"

	"streambridge/internal/filter"
)

// ProcessingBranch identifies a shared encoder independently of its viewers.
// Virtual channels use the same source#channel key as recording status.
type ProcessingBranch struct {
	Source string `json:"source"`
	Filter string `json:"filter,omitempty"`
	filter.ProcessingStatus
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
