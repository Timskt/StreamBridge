package enhance

import "time"

// DetailEvidence summarizes only the sampled regions and their edge strengths.
type DetailEvidence struct {
	State       string    `json:"state"`
	Area        string    `json:"area,omitempty"`
	Samples     int       `json:"samples,omitempty"`
	Since       time.Time `json:"since,omitzero"`
	Compared    int       `json:"compared,omitempty"`
	Current     int       `json:"current"`
	Reference   int       `json:"reference,omitempty"`
	RetainedPct int       `json:"retained_percent"`
}

// A stable loss of texture can justify an inspection, but does not identify
// a particular cause (a changed scene, water, dirt or defocus). Skip dark,
// clipped and displaced views. Never count pairs across masked pixels.
func (c *Controller) trackDetail(now time.Time, changedView bool) {
	s := &c.status
	previous := s.Detail
	s.DetailArea = ""
	s.Detail = DetailEvidence{}
	ref := s.Reference
	if ref == nil {
		return
	}
	if abs(s.Mean-ref.Mean) > 28 || s.Shadows+s.Highlights > 55 || ref.Shadows+ref.Highlights > 55 {
		s.Detail.State = "exposure_changed"
		return
	}
	if changedView {
		s.Detail.State = "view_changed"
		return
	}
	var area string
	var lost, stable, currentSum, referenceSum int
	for i, before := range ref.regionEdges {
		if before < 18 || s.regionPairs[i] < 64 || abs(s.regions[i]-ref.regions[i]) > 32 {
			continue
		}
		s.Detail.Compared++
		switch {
		case s.regionEdges[i]*3 < before:
			area = [...]string{"nw", "ne", "sw", "se"}[i]
			lost++
			currentSum += s.regionEdges[i]
			referenceSum += before
		case s.regionEdges[i]*4 >= before*3:
			stable++
		}
	}
	switch {
	case lost >= 3 && stable == 0:
		area = "full"
	case s.Detail.Compared < 3:
		s.Detail.State = "insufficient"
		return
	case lost != 1 || stable < 2:
		s.Detail.State = "no_trend"
		return
	}
	s.Detail.State, s.Detail.Area, s.Detail.Since, s.Detail.Samples = "observing", area, now, 1
	if previous.Area == area {
		s.Detail.Since, s.Detail.Samples = previous.Since, min(previous.Samples+1, 3)
	}
	s.Detail.Current = (currentSum + lost/2) / lost
	s.Detail.Reference = (referenceSum + lost/2) / lost
	s.Detail.RetainedPct = (100*currentSum + referenceSum/2) / referenceSum
	if s.Detail.Samples == 3 {
		s.Detail.State = "confirmed"
		s.DetailArea = area
		if area == "full" {
			s.Health = append(s.Health, "lost_detail")
		} else {
			s.Health = append(s.Health, "local_detail_loss")
		}
	}
}
