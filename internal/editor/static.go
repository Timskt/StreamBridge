package editor

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

type staticSite struct {
	index  string
	assets map[string]staticAsset
}

type staticAsset struct {
	contentType string
	fingerprint string
	etag        string
	gzipETag    string
	gzipBody    []byte
}

// The workbench is optional. Build its catalog once, on its first static request.
var staticPages = sync.OnceValue(buildStaticSite)

func buildStaticSite() staticSite {
	entries, err := pages.ReadDir("web")
	if err != nil {
		panic(err) // Embedded build input.
	}
	index, err := pages.ReadFile("web/index.html")
	if err != nil {
		panic(err)
	}
	site := staticSite{assets: make(map[string]staticAsset, len(entries)-1)}
	versions := make([]string, 0, 2*(len(entries)-1))
	// Reuse the input, digest and compression buffers across embedded files.
	zipper, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
	var compressed bytes.Buffer
	hash := sha256.New()
	var digest [sha256.Size]byte
	scratch := make([]byte, 32<<10)
	for _, entry := range entries {
		asset := staticAsset{}
		switch path.Ext(entry.Name()) {
		case ".js":
			asset.contentType = "text/javascript; charset=utf-8"
		case ".css":
			asset.contentType = "text/css; charset=utf-8"
		default:
			continue
		}
		name := "/" + entry.Name()
		file, err := pages.Open("web" + name)
		if err != nil {
			panic(err)
		}
		compressed.Reset()
		zipper.Reset(&compressed)
		hash.Reset()
		rawSize, err := io.CopyBuffer(io.MultiWriter(hash, zipper), file, scratch)
		_ = file.Close()
		if err != nil {
			panic(err)
		}
		_ = zipper.Close() // bytes.Buffer writes always succeed.
		asset.fingerprint = hex.EncodeToString(hash.Sum(digest[:0])[:12])
		asset.etag = `"` + asset.fingerprint + `"`
		if int64(compressed.Len()) < rawSize {
			asset.gzipBody = bytes.Clone(compressed.Bytes())
			encodedDigest := sha256.Sum256(asset.gzipBody)
			asset.gzipETag = `"` + hex.EncodeToString(encodedDigest[:12]) + `-gzip"`
		}
		site.assets[name] = asset
		versions = append(versions, `="`+name+`"`, `="`+name+"?v="+asset.fingerprint+`"`)
	}
	site.index = strings.NewReplacer(versions...).Replace(string(index))
	return site
}

func serveStaticAsset(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Path
	if ext := path.Ext(name); ext != ".js" && ext != ".css" {
		http.NotFound(w, r)
		return
	}
	asset, ok := staticPages().assets[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	header := w.Header()
	if r.URL.RawQuery == "v="+asset.fingerprint {
		header.Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		header.Set("Cache-Control", "private, no-cache")
	}
	header.Set("Content-Type", asset.contentType)
	header.Add("Vary", "Accept-Encoding, Origin, Sec-Fetch-Site")
	if len(asset.gzipBody) != 0 && acceptsStaticGzip(r.Header.Values("Accept-Encoding")) {
		header.Set("Content-Encoding", "gzip")
		header.Set("Content-Length", strconv.Itoa(len(asset.gzipBody)))
		header.Set("ETag", asset.gzipETag)
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(asset.gzipBody))
		return
	}
	header.Set("ETag", asset.etag)
	file, err := pages.Open("web" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	http.ServeContent(w, r, name, time.Time{}, file.(io.ReadSeeker))
}

func acceptsStaticGzip(headers []string) bool {
	wildcard := false
	for _, header := range headers {
		for entry := range strings.SplitSeq(header, ",") {
			name, parameters, hasParameters := strings.Cut(entry, ";")
			name = strings.TrimSpace(name)
			gzip := strings.EqualFold(name, "gzip")
			if !gzip && name != "*" {
				continue
			}
			allowed := true
			if hasParameters {
				key, value, valid := strings.Cut(parameters, "=")
				quality, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
				allowed = valid && strings.EqualFold(strings.TrimSpace(key), "q") && err == nil && quality > 0 && quality <= 1
			}
			if gzip {
				return allowed
			}
			wildcard = allowed
		}
	}
	return wildcard
}
