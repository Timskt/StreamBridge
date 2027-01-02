package editor

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/enhance"
	"streambridge/internal/status"
)

type workflowAlert struct {
	Source string `json:"source"`
	Target string `json:"target,omitempty"`
	Filter string `json:"filter,omitempty"`
	Reason string `json:"reason"`
	Edge   string `json:"edge"`
}

var workflowSourceID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}(#[A-Za-z0-9._-]{1,128})?$`)

func (a workflowAlert) valid() bool {
	if !workflowSourceID.MatchString(a.Source) || a.Edge != "raised" && a.Edge != "cleared" && a.Edge != "both" {
		return false
	}
	if a.Reason == "quality_low" {
		source, channel, virtual := strings.Cut(a.Source, "#")
		return a.Target == "" && app.ValidAppearanceBranch(a.Source, a.Filter) &&
			(!virtual || a.Filter == "virtual-"+source+"-"+channel)
	}
	if a.Filter != "" {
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
		return errors.New("请检查告警类型、来源、目标或滤镜以及触发时机")
	}
	if graph.Alert != nil && (graph.IntervalSeconds != 0 || graph.Schedule != nil) {
		return errors.New("网关告警不能与固定周期或日历时段同时配置")
	}
	if graph.CatchUpSeconds < 0 || graph.CatchUpSeconds > 86400 ||
		graph.CatchUpSeconds != 0 && graph.IntervalSeconds == 0 && graph.Schedule == nil {
		return errors.New("停机补偿窗口仅适用于固定周期或日历时段，范围为 0 至 86400 秒")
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
	ctx            context.Context
	cancel         context.CancelFunc
	wake           chan struct{}
	done           chan struct{}
	triggers       map[string]*workflowTrigger
	checkpointHash [sha256.Size]byte
}

type workflowTriggerStatus struct {
	ID            string                 `json:"id"`
	Kind          string                 `json:"kind"`
	TimeZone      string                 `json:"time_zone,omitempty"`
	Next          time.Time              `json:"next,omitzero"`
	Last          time.Time              `json:"last,omitzero"`
	LastScheduled time.Time              `json:"last_scheduled,omitzero"`
	Result        string                 `json:"result,omitempty"`
	Checkpoint    string                 `json:"checkpoint,omitempty"`
	Skipped       uint64                 `json:"skipped"`
	CatchUps      uint64                 `json:"catch_ups,omitempty"`
	Quality       *workflowQualityStatus `json:"quality,omitempty"`
}

type workflowQualityStatus struct {
	Source    string    `json:"source"`
	Filter    string    `json:"filter"`
	State     string    `json:"state"`
	Score     *int      `json:"score,omitempty"`
	Threshold int       `json:"threshold,omitempty"`
	SampledAt time.Time `json:"sampled_at,omitzero"`
}

type workflowTrigger struct {
	workflowTriggerStatus
	interval    time.Duration
	schedule    *config.Schedule
	calendar    *config.ScheduleMatcher
	location    *time.Location
	lastDate    string
	alert       *workflowAlert
	quality     enhance.QualityAlert
	raised      bool
	catchUp     time.Duration
	observed    time.Time
	recover     time.Time
	lastCatchUp bool
}

type workflowScheduledEvent struct {
	trigger  *workflowTrigger
	revision uint64
	event    automation.WorkflowEvent
	catchUp  bool
}

type workflowScheduleSample struct {
	At      time.Time       `json:"at"`
	Payload json.RawMessage `json:"payload"`
}

// Exercise an isolated trigger with no downtime, rate limiting, or side
// effects. The worker and its cursor are never read or modified here.
func previewWorkflowSchedule(w http.ResponseWriter, ctx context.Context, graph workflowGraphDefinition, at time.Time) {
	graph.ID = "preview"
	var program workflowGraphProgram
	if err := program.compileTrigger(graph); err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	trigger := newWorkflowTrigger(graph, &program, at)
	var windowStart, windowEnd time.Time
	if trigger.calendar != nil {
		windowStart, windowEnd = trigger.calendar.Window(at)
	}
	samples := make([]workflowScheduleSample, 0, 5)
	for range cap(samples) {
		instant := trigger.Next
		if instant.IsZero() || instant.UTC().Year() > 2199 || ctx.Err() != nil {
			break
		}
		if event, due := trigger.poll(instant, status.Snapshot{}); due {
			samples = append(samples, workflowScheduleSample{instant.UTC(), event.Payload})
		}
	}
	if ctx.Err() != nil {
		fail(w, http.StatusServiceUnavailable, "日历预览已超时")
		return
	}
	result := map[string]any{"sample_at": at, "samples": samples, "kind": trigger.Kind, "side_effects": false}
	if !windowStart.IsZero() && windowEnd.UTC().Year() <= 2199 {
		result["window"] = map[string]any{"start": windowStart.UTC(), "end": windowEnd.UTC(), "active": !windowStart.After(at)}
	}
	respond(w, http.StatusOK, result)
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
	s.startWorkflowHistoryLocked()
	s.syncWorkflowDeliveriesLocked()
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
	s.stopWorkflowHistory()
	s.stopWorkflowDeliveries()
	s.workflowInput.replay.close()
}

func (s *Server) workflowScheduleStatus() []workflowTriggerStatus {
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	var result []workflowTriggerStatus
	if s.workflowGraphs != nil {
		for _, graph := range s.workflowGraphs.Current.Graphs {
			if trigger := s.workflowSchedule.triggers[graph.ID]; trigger != nil {
				result = append(result, trigger.status())
			}
		}
	}
	return result
}

// Use the last scheduler observation. A diagnostic read never starts a branch
// or repolls the live meter while a graph update holds workflowMu.
func (t *workflowTrigger) status() workflowTriggerStatus {
	st := t.workflowTriggerStatus
	if t.alert == nil || t.alert.Reason != "quality_low" {
		return st
	}
	q := &workflowQualityStatus{Source: t.alert.Source, Filter: t.alert.Filter, State: "waiting"}
	if t.quality.Known {
		q.State = "clear"
		if t.raised {
			q.State = "raised"
		}
		q.Score, q.Threshold, q.SampledAt = new(t.quality.Score), t.quality.Threshold, t.quality.SampledAt
	} else if t.raised {
		q.State = "held"
	}
	st.Quality = q
	return st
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
		tracked := false
		for _, graph := range s.workflowGraphs.Current.Graphs {
			if graph.Paused || graph.Schedule == nil && graph.IntervalSeconds == 0 && graph.Alert == nil {
				continue
			}
			prior := scheduler.triggers[graph.ID]
			if prior != nil && prior.sameTrigger(graph) {
				triggers[graph.ID] = prior
			} else {
				triggers[graph.ID] = newWorkflowTrigger(graph, s.workflowGraphs.programs[graph.ID], now)
			}
			tracked = tracked || graph.CatchUpSeconds != 0
		}
		scheduler.triggers = triggers
		if tracked {
			s.syncWorkflowCheckpoints(now, operation == "load")
		} else {
			s.removeWorkflowCheckpoints()
		}
	}
	if scheduler.done != nil {
		s.wakeWorkflowLocked()
		return
	}
	for _, trigger := range scheduler.triggers {
		if trigger.Kind == "alert" || !trigger.Next.IsZero() || !trigger.recover.IsZero() {
			s.wakeWorkflowLocked()
			return
		}
	}
}

func (t *workflowTrigger) sameTrigger(graph workflowGraphDefinition) bool {
	if t.catchUp != time.Duration(graph.CatchUpSeconds)*time.Second {
		return false
	}
	switch t.Kind {
	case "alert":
		return graph.Alert != nil && *t.alert == *graph.Alert
	case "calendar", "calendar_interval":
		a, b := t.schedule, graph.Schedule
		return b != nil && t.interval == time.Duration(graph.IntervalSeconds)*time.Second &&
			a.TimeZone == b.TimeZone && a.Start == b.Start && a.End == b.End && sameCalendarSet(a.Days, b.Days) &&
			sameCalendarSet(a.IncludeDates, b.IncludeDates) && sameCalendarSet(a.ExcludeDates, b.ExcludeDates)
	default:
		return graph.Schedule == nil && graph.Alert == nil && t.interval == time.Duration(graph.IntervalSeconds)*time.Second
	}
}

// Compiled schedules have unique, bounded lists. A YAML reorder or a UI
// uncheck/recheck must not reset a live calendar's dispatch cursor.
func sameCalendarSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i, value := range a {
		if value != b[i] && !slices.Contains(b, value) {
			return false
		}
	}
	return true
}

func newWorkflowTrigger(graph workflowGraphDefinition, program *workflowGraphProgram, now time.Time) *workflowTrigger {
	t := &workflowTrigger{}
	t.ID = graph.ID
	t.catchUp = time.Duration(graph.CatchUpSeconds) * time.Second
	t.interval = time.Duration(graph.IntervalSeconds) * time.Second
	t.observed = now
	switch {
	case graph.Alert != nil:
		t.Kind, t.alert = "alert", graph.Alert
	case graph.Schedule != nil:
		t.Kind, t.schedule = "calendar", graph.Schedule
		t.calendar, t.location = program.calendar, program.location
		t.TimeZone = graph.Schedule.TimeZone
		if t.interval > 0 {
			t.Kind = "calendar_interval"
			t.Next = t.nextCalendarInterval(now)
		} else {
			start, _ := t.nextCalendarWindow(now)
			t.Next = start
			if !start.IsZero() && start.Before(now) {
				t.Next = now
			}
		}
	default:
		t.Kind = "interval"
		t.Next = now.Add(t.interval)
	}
	return t
}

// Called only by the active worker, under workflowMu. A missed interval is
// coalesced to one event. Calendar windows use their local start date, even
// across midnight or a repeated DST hour.
func (t *workflowTrigger) poll(now time.Time, snapshot status.Snapshot) (automation.WorkflowEvent, bool) {
	if t.recover.IsZero() && (now.Before(t.Next) || t.calendar != nil && t.Next.IsZero()) {
		return automation.WorkflowEvent{}, false
	}
	var fields map[string]any
	var planned time.Time
	recoveryAt := t.recover
	t.recover = time.Time{}
	recovered := false
	switch t.Kind {
	case "interval":
		missed := now.Sub(t.Next) / t.interval
		t.Skipped += uint64(missed)
		planned = t.Next.Add(missed * t.interval)
		t.Next = planned.Add(t.interval)
		recovered = !recoveryAt.IsZero() && !planned.After(recoveryAt)
		if recovered && now.Sub(planned) > t.catchUp {
			t.Skipped++
			return automation.WorkflowEvent{}, false
		}
	case "calendar":
		start, end := t.nextCalendarWindow(now)
		t.Next = start
		search := now
		var date string
		if !start.IsZero() && !start.After(now) {
			planned, date = start, t.calendarDate(start)
			search = end
		} else if !recoveryAt.IsZero() {
			planned, date = t.missedCalendarWindow(recoveryAt, now)
			recovered = !planned.IsZero()
		}
		if date == "" {
			return automation.WorkflowEvent{}, false
		}
		t.lastDate, t.observed = date, now
		t.Next, _ = t.nextCalendarWindow(search)
		fields = map[string]any{"date": date}
	case "calendar_interval":
		planned, recovered = t.pollCalendarInterval(now, recoveryAt)
		if planned.IsZero() {
			return automation.WorkflowEvent{}, false
		}
		fields = map[string]any{"date": t.calendarDate(planned), "scheduled_at": planned.Unix(), "catch_up": recovered}
	case "alert":
		t.Next = now.Add(time.Second)
		a := t.alert
		var raised bool
		if a.Reason == "quality_low" {
			if !t.quality.Known {
				return automation.WorkflowEvent{}, false
			}
			raised = t.quality.Raised
		} else {
			if !snapshot.Running {
				return automation.WorkflowEvent{}, false
			}
			raised = slices.ContainsFunc(snapshot.Alerts, func(item status.Alert) bool {
				return item.Source == a.Source && item.Target == a.Target && item.Reason == a.Reason
			})
		}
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
		if a.Reason == "quality_low" {
			fields["filter"], fields["score"], fields["threshold"] = a.Filter, t.quality.Score, t.quality.Threshold
		}
	}
	if fields == nil {
		fields = make(map[string]any, 2)
	}
	fields["trigger"], fields["at"] = t.Kind, now.Unix()
	if !planned.IsZero() {
		t.LastScheduled = planned
	}
	if t.catchUp > 0 {
		t.observed = now
		t.lastCatchUp = recovered
		fields["scheduled_at"], fields["catch_up"] = planned.Unix(), recovered
	}
	payload, _ := json.Marshal(fields)
	id := fmt.Sprintf("auto.%s.%s.%d", t.Kind, t.ID, now.UnixNano())
	return automation.WorkflowEvent{NodeID: "graph." + t.ID, ID: id, Origin: t.Kind, Payload: payload}, true
}

func (t *workflowTrigger) calendarDate(at time.Time) string {
	local := at.In(t.location)
	if t.schedule.Start > t.schedule.End && local.Format("15:04") < t.schedule.End {
		local = time.Date(local.Year(), local.Month(), local.Day()-1, 0, 0, 0, 0, time.UTC)
	}
	return local.Format(time.DateOnly)
}

// One event per service date. A rollback can create a second physical window
// for a date that has already fired. Skip it when computing the next deadline.
func (t *workflowTrigger) nextCalendarWindow(at time.Time) (time.Time, time.Time) {
	// Do not scan days before the previous dispatch after a wall clock
	// correction. A restored date is validated against this observation.
	if t.lastDate != "" && at.Before(t.observed) {
		at = t.observed
	}
	for {
		start, end := t.calendar.Window(at)
		if start.IsZero() || t.lastDate == "" || t.calendarDate(start) > t.lastDate {
			return start, end
		}
		at = end
	}
}

// The opening is the first slot. Subsequent slots use elapsed time inside the
// same physical window. A repeated DST hour can form disjoint windows.
func (t *workflowTrigger) nextCalendarInterval(at time.Time) time.Time {
	for range 2 {
		start, end := t.calendar.Window(at)
		if start.IsZero() {
			break
		}
		if !start.Before(at) {
			return start
		}
		slot := t.floorCalendarInterval(start, at)
		if slot.Before(at) {
			slot = slot.Add(t.interval)
		}
		if slot.Before(end) {
			return slot
		}
		at = end
	}
	return time.Time{}
}

func (t *workflowTrigger) floorCalendarInterval(start, at time.Time) time.Time {
	return start.Add(at.Sub(start) / t.interval * t.interval)
}

func (t *workflowTrigger) pollCalendarInterval(now, recoveryAt time.Time) (time.Time, bool) {
	first := t.Next
	start, end := t.calendar.Window(now)
	t.Next = start
	if !start.IsZero() && !start.After(now) {
		planned := t.floorCalendarInterval(start, now)
		t.Next = planned.Add(t.interval)
		if !t.Next.Before(end) {
			t.Next, _ = t.calendar.Window(end)
		}
		if !planned.Before(first) {
			if first.Before(start) {
				t.Skipped++
				first = start
			}
			t.Skipped += uint64(planned.Sub(first) / t.interval)
			recovered := !recoveryAt.IsZero() && planned.Before(recoveryAt)
			if !recovered || now.Sub(planned) <= t.catchUp {
				return planned, recovered
			}
		}
	} else if !recoveryAt.IsZero() {
		if planned := t.missedCalendarInterval(first, recoveryAt, now); !planned.IsZero() {
			return planned, true
		}
	}
	// A closed window has no normal dispatch, even if the scheduler woke
	// after a prior slot. Consume its cursor rather than revisiting it.
	t.Skipped++
	return time.Time{}, false
}

func (t *workflowTrigger) missedCalendarInterval(first, recoveryAt, now time.Time) time.Time {
	search := now.Add(-t.catchUp)
	if first.After(search) {
		search = first
	}
	var planned time.Time
	for !search.After(recoveryAt) {
		start, end := t.calendar.Window(search)
		if start.IsZero() || start.After(recoveryAt) {
			break
		}
		latest := recoveryAt
		if !latest.Before(end) {
			latest = end.Add(-time.Nanosecond)
		}
		if slot := t.floorCalendarInterval(start, latest); !slot.Before(search) {
			planned = slot
		}
		search = end
	}
	return planned
}

func (t *workflowTrigger) missedCalendarWindow(recoveryAt, now time.Time) (time.Time, string) {
	oldest := now.Add(-t.catchUp)
	search := oldest
	if t.observed.After(search) {
		search = t.observed
	}
	var planned time.Time
	var date string
	for search.Before(now) {
		start, end := t.calendar.Window(search)
		if start.IsZero() || end.After(recoveryAt) {
			break
		}
		if candidate := t.calendarDate(start); !start.Before(oldest) && candidate > t.lastDate {
			planned, date = start, candidate
		}
		search = end
	}
	return planned, date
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
		checkpoint := false
		var live status.Snapshot
		read := false
		for _, graph := range s.workflowGraphs.Current.Graphs {
			trigger := scheduler.triggers[graph.ID]
			if trigger == nil {
				continue
			}
			if trigger.Kind == "alert" && !now.Before(trigger.Next) {
				if a := trigger.alert; a.Reason == "quality_low" {
					trigger.quality = s.gateway.QualityAlert(a.Source, a.Filter, now)
				} else if !read && s.snapshot != nil {
					live = s.snapshot()
					read = true
				}
			}
			recovering, consumed, priorSlot := trigger.recover, trigger.Skipped, trigger.Next
			if event, due := trigger.poll(now, live); due {
				events = append(events, workflowScheduledEvent{trigger, s.workflowGraphs.Current.Revision, event, trigger.lastCatchUp})
				checkpoint = checkpoint || trigger.catchUp > 0
			} else if !recovering.IsZero() && (trigger.Kind == "interval" || trigger.Kind == "calendar_interval") && trigger.Skipped != consumed {
				trigger.observed = now
				trigger.Last, trigger.Result = now, "expired"
				checkpoint = true
			} else if trigger.Kind == "calendar_interval" && trigger.catchUp > 0 && !trigger.Next.Equal(priorSlot) {
				trigger.observed = now
				checkpoint = true
			}
			if !trigger.Next.IsZero() && (next.IsZero() || trigger.Next.Before(next)) {
				next = trigger.Next
			}
		}
		if checkpoint && !s.saveWorkflowCheckpoints() {
			events = slices.DeleteFunc(events, func(job workflowScheduledEvent) bool {
				if job.trigger.catchUp == 0 {
					return false
				}
				job.trigger.Last, job.trigger.Result = now, "checkpoint_error"
				job.trigger.Skipped++
				return true
			})
		}
		if next.IsZero() && len(events) == 0 {
			// Explicit dates can run out. Retain status until another
			// publication, but release the worker and its wake timer.
			scheduler.done, scheduler.wake = nil, nil
			s.workflowMu.Unlock()
			return
		}
		s.workflowMu.Unlock()
		if advance {
			workflow.Advance(ctx, time.Time{}, s.executeWorkflow)
		}
		for _, job := range events {
			s.runScheduledEvent(ctx, job)
		}
		if next.IsZero() || advance && workflow.PendingCount() == 0 {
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
	if job.catchUp {
		t.CatchUps++
	}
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
