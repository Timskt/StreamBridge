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
	Density  string `yaml:"density,omitempty" json:"density,omitempty"`
	// Login fields are deliberately independent of private workspace settings.
	LoginName        string `yaml:"login_name,omitempty" json:"login_name,omitempty"`
	LoginTitle       string `yaml:"login_title,omitempty" json:"login_title,omitempty"`
	LoginDescription string `yaml:"login_description,omitempty" json:"login_description,omitempty"`
	LoginLogoFile    string `yaml:"login_logo_file,omitempty" json:"login_logo_file,omitempty"`
}

var brandAccent = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func (b Branding) References(name string) bool {
	return name != "" && (strings.EqualFold(b.LogoFile, name) || strings.EqualFold(b.LoginLogoFile, name))
}

func (b Branding) Validate() error {
	for _, text := range []string{b.Name, b.LoginName, b.LoginTitle, b.LoginDescription} {
		if !utf8.ValidString(text) || strings.IndexFunc(text, unicode.IsControl) >= 0 {
			return errors.New("branding requires UTF-8 text without control characters")
		}
	}
	if len(b.Name) > 96 || len(b.LoginName) > 96 || len(b.LoginTitle) > 96 || len(b.LoginDescription) > 240 {
		return errors.New("branding names and titles must fit in 96 bytes and descriptions in 240 bytes")
	}
	if b.Accent != "" && !brandAccent.MatchString(b.Accent) {
		return errors.New("branding accent must be #RRGGBB")
	}
	for _, file := range []string{b.LogoFile, b.LoginLogoFile} {
		if file == "" {
			continue
		}
		ext := strings.ToLower(filepath.Ext(file))
		if !validAssetName(file) || ext != ".png" && ext != ".jpg" && ext != ".jpeg" {
			return errors.New("branding logo requires a plain PNG or JPEG asset filename")
		}
	}
	switch b.Density {
	case "", "compact", "normal", "comfortable":
	default:
		return errors.New("branding density must be compact, normal or comfortable")
	}
	switch b.Theme {
	case "", "system", "light", "dark":
		return nil
	default:
		return errors.New("branding theme must be system, light or dark")
	}
}
