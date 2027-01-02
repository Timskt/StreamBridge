package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestVariableNamespaceConfiguration(t *testing.T) {
	var scopes VariableScopes
	if err := scopes.Validate(); err != nil || !slices.Equal(scopes.All(), []string{"web", "camera", "business"}) {
		t.Fatal("built-in namespaces changed", err)
	}
	for _, name := range []string{"web", "camera", "business", "unknown", "user.", "user.1", "user.A", "user.x/y", "user.a:b", "user.*", "user.a.b", "user.a ", "user.a\n", "user.中文", "user." + strings.Repeat("x", 33)} {
		if (VariableScopes{name}).Validate() == nil {
			t.Errorf("accepted %q", name)
		}
	}
	for i := range MaxVariableNamespaces {
		scopes = append(scopes, fmt.Sprintf("user.line_%d-a", i))
	}
	if err := scopes.Validate(); err != nil || !scopes.Includes("web") || !scopes.Includes(scopes[15]) || scopes.Includes("user.unlisted") {
		t.Fatal("custom namespace admission", err)
	}
	if append(scopes, "user.extra").Validate() == nil || (VariableScopes{"user.line", "user.line"}).Validate() == nil {
		t.Fatal("accepted duplicate or excessive declarations")
	}
}

func TestVariableNamespaceBindingsRequireDeclaration(t *testing.T) {
	const key = "user.plant:温度"
	condition := &AppearanceCondition{Not: &AppearanceCondition{Key: key, Operator: "exists"}}
	for _, f := range []Filter{
		{ID: "sensor", Layers: []FilterLayer{{Type: "text", Disabled: true, File: "overlay.json", Data: &OverlayData{Variable: key, Field: "value"}}}},
		{ID: "sensor", Layers: []FilterLayer{{Type: "widget", Width: 128, Height: 96, Widget: &CanvasWidget{Kind: "gauge", Variable: key}}}},
		{ID: "sensor", Enhancement: &Enhancement{Mode: "auto", Environment: &EnhancementEnvironment{Kind: "lux", Variable: key}}},
		{ID: "sensor", Layers: []FilterLayer{{Type: "text", Text: "test", Disabled: true, Appearance: &AppearanceRule{ID: "overlay", Mode: "variable", Variable: condition}}}},
	} {
		cfg := validConfig()
		cfg.Filters = []Filter{f}
		if err := cfg.Validate(); !errors.Is(err, errUnknownVariableScope) {
			t.Errorf("undeclared namespace: %v", err)
		}
		cfg.VariableNamespaces = VariableScopes{"user.plant"}
		if err := cfg.Validate(); err != nil {
			t.Errorf("declared namespace: %v", err)
		}
	}
	cfg := Config{Sources: []Source{{VirtualSource: &VirtualSource{Playlist: []VirtualItem{{Condition: condition}}}}}}
	if !errors.Is(cfg.validateVariableNamespaces(), errUnknownVariableScope) {
		t.Fatal("playlist condition bypassed declarations")
	}
}
