package app

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

var ErrAppearanceOutsideWindow = errors.New("appearance rule is outside its calendar window")
var ErrAppearancePaused = errors.New("appearance rule is paused")
var ErrAppearanceSkipUnavailable = errors.New("appearance rule has no occurrence to skip")

// AppearanceValue is a bounded snapshot for a configured variable. The
// gateway never takes the editor store lock while switching media workers.
type AppearanceValue struct {
	JSON      json.RawMessage
	ExpiresAt time.Time
}

type AppearanceStatus struct {
	ID            string                        `json:"id"`
	Mode          string                        `json:"mode"`
	State         string                        `json:"state"`
	Reason        string                        `json:"reason,omitempty"`
	NextAt        time.Time                     `json:"next_at,omitzero"`
	ExpiresAt     time.Time                     `json:"expires_at,omitzero"`
	CooldownUntil time.Time                     `json:"cooldown_until,omitzero"`
	WindowStart   time.Time                     `json:"window_start,omitzero"`
	WindowEnd     time.Time                     `json:"window_end,omitzero"`
	Output        string                        `json:"output,omitempty"`
	LiveDuration  *AppearanceLiveDurationStatus `json:"live_duration,omitempty"`
	History       *AppearanceHistoryStatus      `json:"history,omitempty"`
	Today         string                        `json:"today"`
	TodayRuns     uint32                        `json:"today_runs"`
	SkipNext      bool                          `json:"skip_next,omitempty"`
	CanSkip       bool                          `json:"can_skip,omitempty"`
}

type AppearanceHistoryStatus struct {
	Checkpoint string                   `json:"checkpoint"`
	Events     []AppearanceHistoryEvent `json:"events"`
}

type AppearanceHistoryEvent struct {
	Time   time.Time `json:"time"`
	Action string    `json:"action"`
	Result string    `json:"result"`
}

type AppearanceLiveDurationStatus struct {
	Output           *config.AppearanceOutput `json:"output,omitempty"`
	ElapsedSeconds   int                      `json:"elapsed_seconds"`
	ThresholdSeconds int                      `json:"threshold_seconds"`
	RemainingSeconds *int                     `json:"remaining_seconds,omitempty"`
	Runs             int                      `json:"runs"`
	PauseReason      string                   `json:"pause_reason,omitempty"`
	Checkpoint       string                   `json:"checkpoint,omitempty"`
	Targets          []media.DeliveryTarget   `json:"targets,omitempty"`
}

type AppearanceCommand struct {
	Source string `json:"source"`
	Filter string `json:"filter"`
	Action string `json:"action"`
	Rule   string `json:"rule"`
	Event  string `json:"event,omitempty"`
}

// Valid checks the command shape without looking up an active source or rule.
func (c AppearanceCommand) Valid() bool {
	return ValidAppearanceBranch(c.Source, c.Filter) && config.ValidAppearanceToken(c.Rule, 48) &&
		(c.Action == "trigger" && (c.Event == "" || config.ValidAppearanceToken(c.Event, 64)) ||
			c.Action == "cancel" && c.Event == "")
}

// ValidWorkbench also admits operator actions. Workflow grants and other
// automation inputs retain the narrower Valid contract.
func (c AppearanceCommand) ValidWorkbench() bool {
	if c.Valid() {
		return true
	}
	if c.Event != "" || !ValidAppearanceBranch(c.Source, c.Filter) || !config.ValidAppearanceToken(c.Rule, 48) {
		return false
	}
	switch c.Action {
	case "pause", "resume", "skip_next", "undo_skip":
		return true
	default:
		return false
	}
}

func ValidAppearanceBranch(source, filter string) bool {
	source, channel, virtual := strings.Cut(source, "#")
	return config.ValidAppearanceToken(source, 128) &&
		(!virtual || config.ValidAppearanceToken(channel, 128)) && config.ValidAppearanceToken(filter, 128)
}
