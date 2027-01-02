package config

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestFileProgramFilterVariables(t *testing.T) {
	item := VirtualItem{File: "card.png", Filter: "caption", Variables: ProgramVariables{
		"title": "活动 {{program.clock}} $1", "clock": "12:00",
	}}
	template := Filter{ID: "caption", Mute: true, Layers: []FilterLayer{
		{Type: "mask", Width: 16, Height: 16},
		{Type: "text", Text: "{{program.title}} / {{program.clock}} {{program.title}}"},
		{Type: "text", Text: "{{program.hidden}}", Disabled: true},
	}}
	resolved, err := item.ProgramFilter(template)
	if err != nil {
		t.Fatal(err)
	}
	if !resolved.Mute || resolved.Layers[1].Text != "活动 {{program.clock}} $1 / 12:00 活动 {{program.clock}} $1" ||
		template.Layers[1].Text != "{{program.title}} / {{program.clock}} {{program.title}}" || !resolved.Layers[2].Disabled {
		t.Fatal("the expansion was recursive or altered the template or its mask policy")
	}
	for name, text := range map[string]string{
		"missing": "{{program.absent}}", "malformed": "{{program.title", "invalid name": "{{program.t-itle}}",
	} {
		t.Run(name, func(t *testing.T) {
			invalid := template
			invalid.Layers = []FilterLayer{{Type: "text", Text: text}}
			if _, err := item.ProgramFilter(invalid); err == nil {
				t.Fatal("accepted invalid program placeholder")
			}
		})
	}
	lengthItem := VirtualItem{File: item.File, Filter: item.Filter, Variables: ProgramVariables{"title": strings.Repeat("景", 85) + "x"}}
	lengthTemplate := Filter{ID: template.ID, Layers: []FilterLayer{{Type: "text", Text: strings.Repeat("{{program.title}}", 4)}}}
	if _, err := lengthItem.ProgramFilter(lengthTemplate); err != nil {
		t.Fatal(err)
	}
	lengthTemplate.Layers[0].Text += "x"
	if _, err := lengthItem.ProgramFilter(lengthTemplate); err == nil {
		t.Fatal("accepted expansion over 1024 bytes")
	}
	lengthItem.Variables["title"] = strings.Repeat("景", 86)
	if err := lengthItem.validateProgramVariables(); err == nil {
		t.Fatal("accepted one value over 256 bytes")
	}
	lengthItem.Variables = ProgramVariables{"title": "Hello", "unused": "extra"}
	if _, err := lengthItem.ProgramFilter(lengthTemplate); err == nil || !strings.Contains(err.Error(), "unused") {
		t.Fatal("accepted unused program variable")
	}
}

func TestFileProgramFilterConfigRoundTrip(t *testing.T) {
	const literal = "$" + "{LOCAL_PROGRAM_FIXTURE}"
	data := []byte("sources:\n- id: local\n  virtual_source:\n    playlist:\n    - file: card.png\n      duration_ms: 1200\n      filter: title\n      variables:\n        count: \"17\"\n        label: '" + literal + "'\n")
	t.Setenv("LOCAL_PROGRAM_FIXTURE", "should-keep-literal")
	parsed, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	item := parsed.Sources[0].VirtualSource.Playlist[0]
	want := ProgramVariables{"count": "17", "label": literal}
	if !maps.Equal(item.Variables, want) || item.AllowsUnfilteredStill() {
		t.Fatal("the variables were expanded as environment references or the asset was allowed as an unfiltered still")
	}
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip VirtualItem
	if err := json.Unmarshal(encoded, &roundTrip); err != nil || !maps.Equal(roundTrip.Variables, want) {
		t.Fatal("JSON did not retain exact program variables")
	}
	if err := yaml.Unmarshal([]byte("count: 17\n"), &roundTrip.Variables); err == nil {
		t.Fatal("YAML accepted unquoted numeric text")
	}
	template := Filter{ID: "title", Layers: []FilterLayer{{Type: "text", Text: "{{program.count}} {{program.label}}"}}}
	if _, err := parsed.programInputs(nil, map[string]Filter{template.ID: template}); err != nil {
		t.Fatal(err)
	}
	for _, template := range []Filter{
		{ID: "other", Layers: template.Layers},
		{ID: "title", Layers: []FilterLayer{{Type: "video", File: "insert.mp4"}}},
		{ID: "title", Appearance: &AppearanceRule{}, Layers: template.Layers},
	} {
		if _, err := parsed.programInputs(nil, map[string]Filter{template.ID: template}); err == nil {
			t.Fatal("validated an unknown or unsupported file program filter")
		}
	}
}
