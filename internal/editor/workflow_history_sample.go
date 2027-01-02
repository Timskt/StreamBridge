//go:build !lite && !liteweb

package editor

import (
	"encoding/json"
	"time"
)

// Reconstruct samples from a fixed scheduler schema. Only an event emitted by
// the interval/calendar worker can reach this path. Alert and external inputs
// never have a persistent sample.
func captureWorkflowScheduleSample(graph workflowGraphDefinition, origin string, replay workflowReplaySample, deadline, now time.Time) *workflowHistorySample {
	if !workflowScheduleSampleOrigin(graph, origin) || !now.Before(replay.ExpiresAt) {
		return nil
	}
	var fields struct {
		Trigger     string `json:"trigger"`
		At          int64  `json:"at"`
		Date        string `json:"date,omitempty"`
		ScheduledAt *int64 `json:"scheduled_at,omitempty"`
		CatchUp     *bool  `json:"catch_up,omitempty"`
	}
	if len(replay.payload) > 256 || decodeWorkflowPayload(replay.payload, &fields) != nil || fields.Trigger != origin {
		return nil
	}
	sample := &workflowHistorySample{ExpiresAt: replay.ExpiresAt.UTC(), At: fields.At, Date: fields.Date,
		ScheduledAt: fields.ScheduledAt, CatchUp: fields.CatchUp, Previous: replay.previous, FailedAt: replay.hysteresisFailedAt}
	if deadline.Before(sample.ExpiresAt) {
		sample.ExpiresAt = deadline
	}
	if !sample.valid(graph, origin, replay.At) {
		return nil
	}
	return sample
}

func workflowScheduleSampleOrigin(graph workflowGraphDefinition, origin string) bool {
	switch origin {
	case "interval":
		return graph.IntervalSeconds > 0 && graph.Schedule == nil
	case "calendar":
		return graph.IntervalSeconds == 0 && graph.Schedule != nil
	case "calendar_interval":
		return graph.IntervalSeconds > 0 && graph.Schedule != nil
	}
	return false
}

func (sample *workflowHistorySample) valid(graph workflowGraphDefinition, origin string, at time.Time) bool {
	if !workflowScheduleSampleOrigin(graph, origin) || sample.At <= 0 || sample.At > at.Unix() ||
		!sample.ExpiresAt.After(at) || sample.ExpiresAt.After(at.Add(workflowReplayMaxTTL*time.Second)) {
		return false
	}
	if origin == "interval" {
		if sample.Date != "" {
			return false
		}
	} else if _, err := time.Parse(time.DateOnly, sample.Date); err != nil {
		return false
	}
	if graph.CatchUpSeconds > 0 || origin == "calendar_interval" {
		if sample.ScheduledAt == nil || *sample.ScheduledAt <= 0 || *sample.ScheduledAt > sample.At || sample.CatchUp == nil {
			return false
		}
	} else if sample.ScheduledAt != nil || sample.CatchUp != nil {
		return false
	}
	var bits uint32
	validFailure := sample.FailedAt == ""
	for i, node := range graph.Nodes {
		if node.Hysteresis != nil {
			bits |= 1 << i
			validFailure = validFailure || sample.FailedAt == node.ID
		}
	}
	return sample.Previous&^bits == 0 && validFailure
}

func (record *workflowHistoryRecord) replayRef() *workflowReplayRef {
	return &workflowReplayRef{ID: record.Graph, RecordID: record.ID, Revision: record.Revision, At: record.At, ExpiresAt: record.Schedule.ExpiresAt}
}

func (s *Server) workflowHistoryReplayLocked(id, recordID string, revision uint64) (workflowReplaySample, bool) {
	for _, record := range s.workflowHistory.records {
		if record.ID != recordID || record.Graph != id || record.Revision != revision || record.Schedule == nil || !record.Schedule.ExpiresAt.After(time.Now()) {
			continue
		}
		sample := record.Schedule
		fields := map[string]any{"trigger": record.Origin, "at": sample.At}
		if sample.Date != "" {
			fields["date"] = sample.Date
		}
		if sample.ScheduledAt != nil {
			fields["scheduled_at"], fields["catch_up"] = *sample.ScheduledAt, *sample.CatchUp
		}
		payload, _ := json.Marshal(fields)
		return workflowReplaySample{workflowReplayRef: *record.replayRef(), payload: payload, previous: sample.Previous, hysteresisFailedAt: sample.FailedAt}, true
	}
	return workflowReplaySample{}, false
}
