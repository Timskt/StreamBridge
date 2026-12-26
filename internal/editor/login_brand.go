package editor

import (
	"net/http"
	"os"
	"sync"
	"time"
)

// The only public fields are the ones an operator chose for the login page.
// No caller supplies a path, filename, YAML reference or revision.
type loginAppearance struct {
	Accent      string `json:"accent,omitempty"`
	Theme       string `json:"theme,omitempty"`
	Name        string `json:"name,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Logo        bool   `json:"logo,omitempty"`
}

type loginBrandCache struct {
	mu      sync.Mutex
	file    os.FileInfo
	expires time.Time
	view    loginAppearance
	png     []byte
}

func (s *Server) loginAppearance() (loginAppearance, []byte) {
	c := &s.loginBrand
	c.mu.Lock()
	defer c.mu.Unlock()
	info, err := os.Lstat(s.path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 2<<20 {
		c.file, c.png = nil, nil
		return loginAppearance{}, nil
	}
	if c.file != nil && os.SameFile(c.file, info) && info.Size() == c.file.Size() &&
		info.ModTime().Equal(c.file.ModTime()) && time.Now().Before(c.expires) {
		return c.view, c.png
	}
	c.file, c.view, c.png = info, loginAppearance{}, nil
	c.expires = time.Now().Add(time.Minute)
	cfg, _, err := s.read()
	if err == nil && cfg.Branding.Validate() == nil {
		b := cfg.Branding
		if b.LoginLogoFile != "" {
			c.png = loginThumbnail(b.LoginLogoFile)
		}
		c.view = loginAppearance{Name: b.LoginName, Title: b.LoginTitle, Description: b.LoginDescription, Logo: len(c.png) > 0}
		if b.LoginName != "" || b.LoginTitle != "" || b.LoginDescription != "" || b.LoginLogoFile != "" {
			c.view.Accent, c.view.Theme = b.Accent, b.Theme
		}
	}
	return c.view, c.png
}

func (s *Server) serveLoginBrand(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		http.NotFound(w, r)
		return
	}
	view, data := s.loginAppearance()
	if r.URL.Path == "/login-brand.json" {
		respond(w, http.StatusOK, view)
		return
	}
	if len(data) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(data)
}
