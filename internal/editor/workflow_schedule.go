package editor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/status"
)

type workflowAlert struct {
	Source string `json:"source"`
	Target string `json:"target,omitempty"`
	Reason string `json:"reason"`
	Edge   string `json:"edge"`
}

var workflowSourceID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}(#[A-Za-z0-9._-]{1,128})?$`)

func (a workflowAlert) valid() bool {
	if !workflowSourceID.MatchString(a.Source) || a.Edge != "raised" && a.Edge != "cleared" && a.Edge != "both" {
		return false
	}
	switch a.Reason {
	case "input_retry", "input_stalled", "keyframe_wait", "packet_loss", "queue_overflow":
		return a.Target == ""
	case "registration_retry", "first_frame_wait", "output_stalled":
		return workflowSourceID.MatchString(a.Target)
	}
	return false
}

func (p *workflowGraphProgram) compileTrigger(graph workflowGraphDefinition) error {
	if graph.DebounceMS < 0 || graph.DebounceMS > 60000 {
		return errors.New("防抖时间须为 0 至 60000 毫秒")
	}
	if graph.IntervalSeconds != 0 && (graph.IntervalSeconds < 5 || graph.IntervalSeconds > 86400) {
		return errors.New("周期须为 5 至 86400 秒")
	}
	if graph.Alert != nil && !graph.Alert.valid() {
		return errors.New("请检查告警类型、来源、目标和触发时机")
	}
	if graph.IntervalSeconds != 0 && (graph.Schedule != nil || graph.Alert != nil) || graph.Schedule != nil && graph.Alert != nil {
		return errors.New("每个工作流只能选择一种自动触发方式")
	}
	if graph.Schedule != nil {
		matcher, err := config.CompileSchedule(*graph.Schedule)
		if err != nil {
			return errors.New("请检查时区、起止时刻、生效星期和日期例外")
		}
		p.calendar = matcher
		p.location, err = time.LoadLocation(graph.Schedule.TimeZone)
		if err != nil {
			return errors.New("时区无效")
		}
	}
	return nil
}

// The server owns at most one worker and one wake timer. All fields below are
// protected by workflowMu. No schedule ever subscribes to a media path.
type workflowScheduler struct {
	ctx      context.Context
	cancel   context.CancelFunc
	wake     chan struct{}
	done     chan struct{}
	triggers map[string]*workflowTrigger
}

type workflowTriggerStatus struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind"`
	Next    time.Time `json:"next,omitzero"`
	Last    time.Time `json:"last,omitzero"`
	Result  string    `json:"result,omitempty"`
	Skipped uint64    `json:"skipped"`
}

type workflowTrigger struct {
	workflowTriggerStatus
	interval time.Duration
	schedule *config.Schedule
	calendar *config.ScheduleMatcher
	location *time.Location
	lastDate string
	alert    *workflowAlert
	raised   bool
}

type workflowScheduledEvent struct {
	trigger  *workflowTrigger
	revision uint64
	event    automation.WorkflowEvent
}

func (s *Server) startWorkflowScheduler(parent context.Context) {
	if app.Lite {
		return
	}
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	s.workflowSchedule.ctx, s.workflowSchedule.cancel = context.WithCancel(parent)
	// Stand-alone edit sessions may test HTTP input, but must never trigger
	// automatic actions just because the user opened a configuration file.
	if s.gateway == nil {
		return
	}
	if _, err := s.graphStateLocked(); err != nil {
		slog.Warn("workflow definitions unavailable, automatic triggers disabled")
		return
	}
	s.syncWorkflowScheduleLocked("load", "")
}

func (s *Server) stopWorkflowScheduler() {
	s.workflowMu.Lock()
	scheduler := &s.workflowSchedule
	if scheduler.cancel != nil {
		scheduler.cancel()
	}
	if s.workflow != nil {
		s.workflow.CancelPending("")
	}
	done := scheduler.done
	scheduler.triggers = nil
	s.workflowMu.Unlock()
	if done != nil {
		<-done
	}
	s.workflowInput.replay.close()
}

func (s *Server) workflowScheduleStatus() []workflowTriggerStatus {
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	var result []workflowTriggerStatus
	if s.workflowGraphs != nil {
		for _, graph := range s.workflowGraphs.Current.Graphs {
			if trigger := s.workflowSchedule.triggers[graph.ID]; trigger != nil {
				result = append(result, trigger.workflowTriggerStatus)
			}
		}
	}
	return result
}

func (s *Server) syncWorkflowScheduleLocked(operation, id string) {
	if s.workflow != nil {
		switch operation {
		case "restore":
			s.workflow.CancelPending("")
		case "save", "pause", "delete":
			s.workflow.CancelPending("graph." + id)
		}
	}
	scheduler := &s.workflowSchedule
	if scheduler.ctx == nil || scheduler.ctx.Err() != nil {
		return
	}
	if s.gateway != nil {
		triggers := make(map[string]*workflowTrigger)
		now := time.Now()
		for _, graph := range s.workflowGraphs.Current.Graphs {
			if graph.Paused || graph.Schedule == nil && graph.IntervalSeconds == 0 && graph.Alert == nil {
				continue
			}
			prior := scheduler.triggers[graph.ID]
			if prior != nil && prior.sameTrigger(graph) {
				triggers[graph.ID] = prior
				continue
			}
			triggers[graph.ID] = newWorkflowTrigger(graph, s.workflowGraphs.programs[graph.ID], now)
		}
		scheduler.triggers = triggers
	}
	if len(scheduler.triggers) > 0 || scheduler.done != nil {
		s.wakeWorkflowLocked()
	}
}

func (t *workflowTrigger) sameTrigger(graph workflowGraphDefinition) bool {
	switch t.Kind {
	case "alert":
		return graph.Alert != nil && *t.alert == *graph.Alert
	case "calendar":
		a, b := t.schedule, graph.Schedule
		return b != nil && a.TimeZone == b.TimeZone && a.Start == b.Start && a.End == b.End && slices.Equal(a.Days, b.Days) &&
			slices.Equal(a.IncludeDates, b.IncludeDates) && slices.Equal(a.ExcludeDates, b.ExcludeDates)
	default:
		return t.interval == time.Duration(graph.IntervalSeconds)*time.Second
	}
}

func newWorkflowTrigger(graph workflowGraphDefinition, program *workflowGraphProgram, now time.Time) *workflowTrigger {
	t := &workflowTrigger{}
	t.ID = graph.ID
	switch {
	case graph.Alert != nil:
		t.Kind, t.alert = "alert", graph.Alert
	case graph.Schedule != nil:
		t.Kind, t.schedule = "calendar", graph.Schedule
		t.calendar, t.location = program.calendar, program.location
	default:
		t.Kind = "interval"
		t.interval = time.Duration(graph.IntervalSeconds) * time.Second
		t.Next = now.Add(t.interval)
	}
	return t
}

// Called only by the active worker, under workflowMu. A missed interval is
// coalesced to one event. Calendar windows use their local start date, even
// across midnight or a repeated DST hour.
func (t *workflowTrigger) poll(now time.Time, snapshot status.Snapshot) (automation.WorkflowEvent, bool) {
	if now.Before(t.Next) {
		return automation.WorkflowEvent{}, false
	}
	var fields map[string]any
	switch t.Kind {
	case "interval":
		missed := now.Sub(t.Next) / t.interval
		t.Skipped += uint64(missed)
		t.Next = t.Next.Add((missed + 1) * t.interval)
	case "calendar":
		t.Next = now.Truncate(time.Minute).Add(time.Minute)
		if !t.calendar.ActiveAt(now) {
			return automation.WorkflowEvent{}, false
		}
		local := now.In(t.location)
		if t.schedule.Start > t.schedule.End && local.Format("15:04") < t.schedule.End {
			local = local.AddDate(0, 0, -1)
		}
		date := local.Format(time.DateOnly)
		if t.lastDate >= date {
			return automation.WorkflowEvent{}, false
		}
		t.lastDate = date
		fields = map[string]any{"date": date}
	case "alert":
		t.Next = now.Add(time.Second)
		if !snapshot.Running {
			return automation.WorkflowEvent{}, false
		}
		a := t.alert
		raised := slices.ContainsFunc(snapshot.Alerts, func(item status.Alert) bool {
			return item.Source == a.Source && item.Target == a.Target && item.Reason == a.Reason
		})
		if raised == t.raised {
			return automation.WorkflowEvent{}, false
		}
		t.raised = raised
		edge := "cleared"
		if raised {
			edge = "raised"
		}
		if a.Edge != "both" && a.Edge != edge {
			return automation.WorkflowEvent{}, false
		}
		fields = map[string]any{"source": a.Source, "target": a.Target, "reason": a.Reason, "edge": edge}
	}
	if fields == nil {
		fields = make(map[string]any, 2)
	}
	fields["trigger"], fields["at"] = t.Kind, now.Unix()
	payload, _ := json.Marshal(fields)
	id := fmt.Sprintf("auto.%s.%s.%d", t.Kind, t.ID, now.UnixNano())
	return automation.WorkflowEvent{NodeID: "graph." + t.ID, ID: id, Origin: t.Kind, Payload: payload}, true
}

func (s *Server) wakeWorkflowLocked() {
	scheduler := &s.workflowSchedule
	if scheduler.done == nil {
		scheduler.wake = make(chan struct{}, 1)
		scheduler.done = make(chan struct{})
		go s.runWorkflowScheduler(scheduler.ctx, scheduler.wake, scheduler.done)
		return
	}
	select {
	case scheduler.wake <- struct{}{}:
	default:
	}
}

func (s *Server) runWorkflowScheduler(ctx context.Context, wake <-chan struct{}, done chan struct{}) {
	defer close(done)
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for ctx.Err() == nil {
		s.workflowMu.Lock()
		scheduler := &s.workflowSchedule
		workflow := s.workflow
		var next time.Time
		if workflow != nil {
			next = workflow.NextPending()
		}
		if next.IsZero() && len(scheduler.triggers) == 0 {
			scheduler.done, scheduler.wake = nil, nil
			s.workflowMu.Unlock()
			return
		}
		now := time.Now()
		advance := !next.IsZero() && !now.Before(next)
		var events []workflowScheduledEvent
		var live status.Snapshot
		read := false
		for _, graph := range s.workflowGraphs.Current.Graphs {
			trigger := scheduler.triggers[graph.ID]
			if trigger == nil {
				continue
			}
			if trigger.Kind == "alert" && !now.Before(trigger.Next) && !read && s.snapshot != nil {
				live = s.snapshot()
				read = true
			}
			if event, due := trigger.poll(now, live); due {
				events = append(events, workflowScheduledEvent{trigger, s.workflowGraphs.Current.Revision, event})
			}
			if next.IsZero() || trigger.Next.Before(next) {
				next = trigger.Next
			}
		}
		s.workflowMu.Unlock()
		if advance {
			workflow.Advance(ctx, time.Time{}, s.executeWorkflow)
		}
		for _, job := range events {
			s.runScheduledEvent(ctx, job)
		}
		if advance && workflow.PendingCount() == 0 {
			continue
		}
		wait := max(100*time.Millisecond, time.Until(next))
		if timer == nil {
			timer = time.NewTimer(wait)
		} else {
			timer.Reset(wait)
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-wake:
		}
	}
}

func (s *Server) runScheduledEvent(ctx context.Context, job workflowScheduledEvent) {
	if ctx.Err() != nil {
		return
	}
	result, err := s.triggerWorkflowGraph(ctx, job.event, job.trigger.ID, &job.revision)
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	t := job.trigger
	t.Last = time.Now()
	switch {
	case errors.Is(err, automation.ErrWorkflowCooldown):
		t.Result = "cooldown"
	case err != nil:
		t.Result = "skipped"
	case result.Success:
		t.Result = "completed"
	default:
		t.Result = "failed"
	}
	if err != nil {
		t.Skipped++
	}
}
