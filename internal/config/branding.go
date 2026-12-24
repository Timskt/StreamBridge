package config

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Branding affects only the browser workspace and never changes media output.
type Branding struct {
	Name     string `yaml:"name,omitempty" json:"name,omitempty"`
	Accent   string `yaml:"accent,omitempty" json:"accent,omitempty"`
	LogoFile string `yaml:"logo_file,omitempty" json:"logo_file,omitempty"`
	Theme    string `yaml:"theme,omitempty" json:"theme,omitempty"`
}

var brandAccent = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func (b Branding) Validate() error {
	if len(b.Name) > 96 || !utf8.ValidString(b.Name) || strings.IndexFunc(b.Name, unicode.IsControl) >= 0 {
		return errors.New("branding name must be up to 96 UTF-8 bytes without control characters")
	}
	if b.Accent != "" && !brandAccent.MatchString(b.Accent) {
		return errors.New("branding accent must be #RRGGBB")
	}
	if b.LogoFile != "" {
		ext := strings.ToLower(filepath.Ext(b.LogoFile))
		if !validAssetName(b.LogoFile) || ext != ".png" && ext != ".jpg" && ext != ".jpeg" {
			return errors.New("branding logo requires a plain PNG or JPEG asset filename")
		}
	}
	switch b.Theme {
	case "", "system", "light", "dark":
		return nil
	default:
		return errors.New("branding theme must be system, light or dark")
	}
}
