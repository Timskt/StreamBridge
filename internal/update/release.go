// Package update installs StreamBridge releases for the running executable.
package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
)

const (
	releasesAPI = "https://api.github.com/repos/Timskt/StreamBridge/releases/"
	maxArchive  = 64 << 20
)

var releaseTag = regexp.MustCompile("^v[a-zA-Z0-9][a-zA-Z0-9._+-]*$")

type release struct {
	Tag        string `json:"tag_name"`
	Draft      bool
	Prerelease bool
	Assets     []struct {
		Name string
		ID   int64
	}
}

// Fetch assets by ID from the same repository API. GitHub redirects binary
// downloads to signed URLs on its release storage hosts.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) < 5 && req.URL.Scheme == "https" && req.URL.User == nil {
		switch req.URL.Host {
		case "release-assets.githubusercontent.com", "objects.githubusercontent.com":
			return nil
		}
	}
	return fmt.Errorf("unexpected release download redirect")
}

func fetch(ctx context.Context, client *http.Client, endpoint, accept string, limit int64, dst io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releasesAPI+endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", accept)
	res, err := client.Do(req)
	if err != nil {
		// net/http errors can contain an entire signed redirect URL.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("fetch release %s: %w", endpoint, context.DeadlineExceeded)
		}
		return fmt.Errorf("fetch release %s: HTTP request failed", endpoint)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch release %s: HTTP %d", endpoint, res.StatusCode)
	}
	n, err := io.Copy(dst, io.LimitReader(res.Body, limit+1))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("fetch release %s: download interrupted", endpoint)
	}
	if n > limit {
		return fmt.Errorf("release %s exceeds size limit", endpoint)
	}
	return nil
}

func (r release) asset(name string) (string, error) {
	var id int64
	for _, a := range r.Assets {
		if a.Name == name {
			if id != 0 || a.ID <= 0 {
				return "", fmt.Errorf("invalid release asset %s", name)
			}
			id = a.ID
		}
	}
	if id == 0 {
		return "", fmt.Errorf("release %s has no %s", r.Tag, name)
	}
	return fmt.Sprintf("assets/%d", id), nil
}

func checksum(sums, name string) ([]byte, error) {
	var digest []byte
	for line := range strings.SplitSeq(sums, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != name {
			continue
		}
		sum, err := hex.DecodeString(fields[0])
		if err != nil || len(sum) != sha256.Size || digest != nil {
			return nil, fmt.Errorf("invalid SHA256SUMS entry for %s", name)
		}
		digest = sum
	}
	if digest == nil {
		return nil, fmt.Errorf("missing SHA256SUMS entry for %s", name)
	}
	return digest, nil
}

func download(ctx context.Context, client *http.Client, tag, name string, archive *os.File) (string, error) {
	endpoint := "latest"
	if tag != "" && tag != "latest" {
		if !releaseTag.MatchString(tag) {
			return "", fmt.Errorf("expected latest or a v-prefixed release tag")
		}
		endpoint = "tags/" + tag
	}
	var meta bytes.Buffer
	if err := fetch(ctx, client, endpoint, "application/vnd.github+json", 2<<20, &meta); err != nil {
		return "", err
	}
	var r release
	if err := json.Unmarshal(meta.Bytes(), &r); err != nil {
		return "", err
	}
	if r.Draft || !releaseTag.MatchString(r.Tag) || (endpoint == "latest" && r.Prerelease) || (endpoint != "latest" && r.Tag != tag) {
		return "", fmt.Errorf("unexpected release tag or status")
	}
	pkg, err := r.asset(name)
	if err != nil {
		return "", err
	}
	sums, err := r.asset("SHA256SUMS")
	if err != nil {
		return "", err
	}
	var manifest strings.Builder
	if err := fetch(ctx, client, sums, "application/octet-stream", 256<<10, &manifest); err != nil {
		return "", err
	}
	want, err := checksum(manifest.String(), name)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	if err := fetch(ctx, client, pkg, "application/octet-stream", maxArchive, io.MultiWriter(archive, hash)); err != nil {
		return "", err
	}
	if !bytes.Equal(hash.Sum(nil), want) {
		return "", fmt.Errorf("SHA-256 mismatch for %s", name)
	}
	return r.Tag, nil
}

func packageName(goos, arch string, lite bool) string {
	edition := "standard"
	if lite {
		edition = "lite"
	}
	return packageNameEdition(goos, arch, edition)
}

func packageNameEdition(goos, arch, edition string) string {
	if goos == "linux" && arch == "arm" {
		arch = "armv7"
	}
	name := "streambridge-" + goos + "-" + arch
	switch edition {
	case "standard":
	case "lite":
		name += "-lite"
	case "lite-web":
		name += "-lite-web"
	default:
		return ""
	}
	if goos == "windows" {
		return name + ".zip"
	}
	return name + ".tar.gz"
}
