//go:build lite || liteweb

package app

import (
	"time"

	"streambridge/internal/config"
)

type appearanceState struct{}
type appearanceWatcher struct{}

func (*variant) configureAppearances(config.Filter, time.Time) error { return nil }
func (*variant) stopAppearanceWatch()                                {}
func (*Gateway) retainAppearanceBindings()                           {}
func (*Gateway) AppearanceVariableKeys() []string                    { return nil }
func (*Gateway) SetAppearanceVariables(map[string]AppearanceValue)   {}
func (*Gateway) UpdateAppearanceVariable(string, AppearanceValue)    {}
func (*Gateway) Appearance(AppearanceCommand) (DirectorStatus, error) {
	return DirectorStatus{}, ErrSceneUnavailable
}
func (*Gateway) AppearanceStatus(string, string) (DirectorStatus, error) {
	return DirectorStatus{}, ErrSceneUnavailable
}
