//go:build lite || liteweb

package app

import (
	"errors"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/status"
)

var (
	ErrSceneCommand     = errors.New("scene director requires the standard edition")
	ErrSceneUnavailable = errors.New("scene director requires the standard edition")
	ErrSceneConflict    = errors.New("scene director requires the standard edition")
)

type DirectorCommand struct {
	Source     string `json:"source"`
	Filter     string `json:"filter"`
	Action     string `json:"action"`
	ID         string `json:"id,omitempty"`
	Scene      string `json:"scene,omitempty"`
	Mode       string `json:"mode,omitempty"`
	TTLSeconds int    `json:"ttl_seconds,omitempty"`
}

type DirectorEntry struct {
	ID          string     `json:"id"`
	Scene       string     `json:"scene"`
	Mode        string     `json:"mode"`
	Priority    int        `json:"priority"`
	ActivatedAt *time.Time `json:"activated_at,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	ReadyAt     *time.Time `json:"ready_at,omitempty"`
}

type DirectorEvent struct {
	Time   time.Time `json:"time"`
	Action string    `json:"action"`
	ID     string    `json:"id,omitempty"`
	Scene  string    `json:"scene,omitempty"`
	Mode   string    `json:"mode,omitempty"`
	Result string    `json:"result"`
}

type DirectorStatus struct {
	Configured   bool               `json:"configured"`
	Scene        string             `json:"scene"`
	Activation   string             `json:"activation"`
	Mode         string             `json:"mode"`
	State        string             `json:"state"`
	RestoreScene string             `json:"restore_scene"`
	Overlays     []DirectorEntry    `json:"overlays"`
	Active       []DirectorEntry    `json:"active"`
	Pending      []DirectorEntry    `json:"pending"`
	NextChange   *time.Time         `json:"next_change,omitempty"`
	Events       []DirectorEvent    `json:"events"`
	Appearances  []AppearanceStatus `json:"appearances,omitempty"`
}

type directorState struct{}

func (*Gateway) DirectScene(DirectorCommand) (DirectorStatus, error) {
	return DirectorStatus{}, ErrSceneUnavailable
}

func (*Gateway) syncAlertScenes([]status.Alert, time.Time) {}
func (*Gateway) hasSceneTriggers() bool                    { return false }
func (*Gateway) syncDigitalCruises(time.Time) error        { return nil }

func (*variant) reconfigureDirector(config.Filter) error { return nil }
func (*variant) discardDirector()                        {}
func (v *variant) effectiveSpec(time.Time) config.Filter {
	if v.detections != nil {
		return withDetections(v.spec, v.detections.boxes)
	}
	return v.spec
}
func (*variant) refreshDirector(*Gateway, *input, time.Time) {}
