package editor

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func BenchmarkBuildStaticSite(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		site := buildStaticSite()
		if len(site.assets) == 0 {
			b.Fatal("no embedded assets")
		}
	}
}

func TestStaticPageCacheOnlyUsesCurrentEmbeddedAssets(t *testing.T) {
	s := testEditor(t)
	get := func(target, method string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, s.Address()+target, nil)
		for key, value := range headers {
			r.Header.Set(key, value)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	root := get("/", http.MethodGet, nil)
	if root.Code != http.StatusOK || root.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("root returned %d with %q", root.Code, root.Header().Get("Cache-Control"))
	}
	assets := regexp.MustCompile(`(?:src|href)="(/[^"]+.(?:js|css)[^"]*)"`).FindAllStringSubmatch(root.Body.String(), -1)
	if len(assets) < 2 {
		t.Fatal("root has no embedded styles or scripts")
	}
	var rawBytes, gzipBytes int
	for _, reference := range assets {
		assetURL, err := url.Parse(reference[1])
		if err != nil || assetURL.Query().Get("v") == "" {
			t.Fatalf("root linked unversioned or invalid asset %q", reference[1])
		}
		raw := get(assetURL.String(), http.MethodGet, nil)
		if raw.Code != http.StatusOK || raw.Header().Get("Cache-Control") != "private, max-age=31536000, immutable" {
			t.Fatalf("%s returned %d with %q", assetURL, raw.Code, raw.Header().Get("Cache-Control"))
		}
		lines, err := pages.ReadFile("web" + assetURL.Path)
		if err != nil || !bytes.Equal(lines, raw.Body.Bytes()) {
			t.Fatalf("served bytes differ from embedded asset %q", assetURL.Path)
		}
		compressed := get(assetURL.String(), http.MethodGet, map[string]string{"Accept-Encoding": "br, gzip"})
		if compressed.Code != http.StatusOK || compressed.Header().Get("Content-Encoding") != "gzip" ||
			raw.Header().Get("ETag") == compressed.Header().Get("ETag") {
			t.Fatalf("invalid gzip representation for %s. Status %d, headers %v", assetURL, compressed.Code, compressed.Header())
		}
		gzipBytes += compressed.Body.Len()
		gz, err := gzip.NewReader(compressed.Body)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := io.ReadAll(gz)
		_ = gz.Close()
		if err != nil || !bytes.Equal(lines, decoded) {
			t.Fatalf("gzip bytes differ from embedded asset %q", assetURL.Path)
		}
		rawBytes += len(lines)
	}
	t.Logf("%d assets transfer %d bytes as identity and %d as gzip", len(assets), rawBytes, gzipBytes)
	if gzipBytes >= rawBytes*5/10 {
		t.Fatal("gzip did not reduce static bytes by at least half")
	}

	const legacy = "/app.js"
	w := get(legacy+"?v=previous-content", http.MethodGet, nil)
	etag := w.Header().Get("ETag")
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "private, no-cache" || etag == "" {
		t.Fatalf("old asset version received incorrect freshness or validation headers: %v", w.Header())
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		w := get(legacy, method, map[string]string{"If-None-Match": "W/" + etag})
		if w.Code != http.StatusNotModified || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "private, no-cache" {
			t.Fatalf("%s conditional request returned %d with %d bytes", method, w.Code, w.Body.Len())
		}
	}
	w = get(legacy, http.MethodGet, map[string]string{"Accept-Encoding": "*;q=1, gzip;q=0", "If-None-Match": `"previous-etag"`})
	if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "" || w.Header().Get("ETag") != etag {
		t.Fatalf("explicit gzip rejection returned %d with headers %v", w.Code, w.Header())
	}
	if !strings.Contains(w.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatal("asset did not vary by transfer encoding")
	}
	for _, check := range []struct {
		path   string
		status int
		head   map[string]string
	}{
		{legacy, http.StatusForbidden, map[string]string{"Origin": "https://cross-site.example"}},
		{legacy, http.StatusForbidden, map[string]string{"Sec-Fetch-Site": "cross-site"}},
		{"/login-brand.json", http.StatusOK, nil},
		{"/api/status", http.StatusUnauthorized, nil},
		{"/missing.css", http.StatusNotFound, nil},
		{"/../app.js", http.StatusNotFound, nil},
		{"/index.html", http.StatusNotFound, nil},
	} {
		w := get(check.path, http.MethodGet, check.head)
		if w.Code != check.status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s returned %d with %q", check.path, w.Code, w.Header().Get("Cache-Control"))
		}
	}
}
