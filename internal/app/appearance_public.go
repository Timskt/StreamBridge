package app

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"streambridge/internal/config"
)

var ErrAppearanceOutsideWindow = errors.New("appearance rule is outside its calendar window")

// AppearanceValue is a bounded snapshot for a configured variable. The
// gateway never takes the editor store lock while switching media workers.
type AppearanceValue struct {
	JSON      json.RawMessage
	ExpiresAt time.Time
}

type AppearanceStatus struct {
	ID            string    `json:"id"`
	Mode          string    `json:"mode"`
	State         string    `json:"state"`
	Reason        string    `json:"reason,omitempty"`
	NextAt        time.Time `json:"next_at,omitzero"`
	ExpiresAt     time.Time `json:"expires_at,omitzero"`
	CooldownUntil time.Time `json:"cooldown_until,omitzero"`
	WindowEnd     time.Time `json:"window_end,omitzero"`
	Output        string    `json:"output,omitempty"`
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

func ValidAppearanceBranch(source, filter string) bool {
	source, channel, virtual := strings.Cut(source, "#")
	return config.ValidAppearanceToken(source, 128) &&
		(!virtual || config.ValidAppearanceToken(channel, 128)) && config.ValidAppearanceToken(filter, 128)
}
