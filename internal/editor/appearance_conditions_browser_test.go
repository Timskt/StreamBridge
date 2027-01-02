//go:build !lite && !liteweb

package editor

import (
	"os"
	"reflect"
	"testing"

	"streambridge/internal/config"
)

func TestAppearanceConditionsBrowserAgainstLiveGateway(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_APPEARANCE_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_APPEARANCE_BROWSER=1 with Playwright and Chromium")
	}
	runMaskedLayerBrowser(t, "appearance-conditions-smoke.cjs", func(t *testing.T, layer config.FilterLayer) {
		want := &config.AppearanceCondition{All: []config.AppearanceCondition{
			{Key: "business:count", Operator: "gt", Value: "9007199254740992"},
			{Any: []config.AppearanceCondition{
				{Key: "camera:visible", Operator: "eq", Value: "true"},
				{Not: &config.AppearanceCondition{Key: "web:mode", Operator: "eq", Value: "quiet"}},
			}},
		}}
		rule := layer.Appearance
		if layer.Type != "eq" || layer.Brightness != -0.5 || rule == nil || rule.ID != "notice" || rule.Mode != "variable" || !reflect.DeepEqual(rule.Variable, want) {
			t.Fatal("YAML conditions differ from the applied browser edit")
		}
	})
}
