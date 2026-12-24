package config

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestBrandingRoundTripAndValidation(t *testing.T) {
	want := Branding{Name: "现场视频工作台", Accent: "#03584f", LogoFile: "logo.png", Theme: "dark"}
	if err := want.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, err := yaml.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got Branding
	if err := yaml.Unmarshal(raw, &got); err != nil || got != want {
		t.Fatalf("YAML branding round trip: %+v %v", got, err)
	}
	raw, err = json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &got); err != nil || got != want {
		t.Fatalf("JSON branding round trip: %+v %v", got, err)
	}
	for _, invalid := range []Branding{
		{Name: strings.Repeat("a", 97)}, {Name: "hello\nthere"}, {Name: string([]byte{0xff})},
		{Accent: "red"}, {Accent: "#fffff"}, {Accent: "#gg0000"},
		{LogoFile: "../logo.png"}, {LogoFile: "https://example.invalid/logo.png"}, {LogoFile: "logo.svg"},
		{Theme: "unknown"},
	} {
		if invalid.Validate() == nil {
			t.Fatalf("accepted invalid branding: %+v", invalid)
		}
	}
}
