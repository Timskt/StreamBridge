// Package ffmpeginfo discovers local FFmpeg capabilities without opening a
// media source, initializing a hardware encoder or passing service secrets.
package ffmpeginfo

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Executable resolves the configured absolute path or the executable on PATH.
func Executable() (string, error) {
	name := os.Getenv("STREAMBRIDGE_FFMPEG")
	if name == "" {
		name = "ffmpeg"
	} else if !filepath.IsAbs(name) {
		return "", errors.New("STREAMBRIDGE_FFMPEG must be an absolute path")
	}
	path, err := exec.LookPath(name)
	if err != nil || !filepath.IsAbs(path) {
		return "", errors.New("FFmpeg unavailable, set STREAMBRIDGE_FFMPEG or install ffmpeg on PATH")
	}
	return path, nil
}

// ChildEnv is always non-nil. exec.Cmd treats a nil Env as permission to
// inherit the entire parent environment, including unrelated credentials.
func ChildEnv() []string {
	env := []string{}
	for _, key := range []string{"PATH", "SystemRoot", "WINDIR", "ProgramData", "TEMP", "TMP", "TMPDIR", "LANG", "LC_ALL", "TZ", "LD_LIBRARY_PATH", "CUDA_VISIBLE_DEVICES"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

// Encoders is a read-only snapshot shared by concurrent configuration checks.
type Encoders struct {
	names map[string]bool
}

// Has reports compiled support. Driver and hardware availability are separate.
func (e Encoders) Has(name string) bool { return e.names[name] }

// Keep a single inventory for the most recently observed executable revision.
var cache struct {
	sync.Mutex
	path     string
	info     os.FileInfo
	encoders Encoders
}

// VideoEncoders serializes probes and invalidates the cache on replacement.
func VideoEncoders(path string) (Encoders, error) {
	cache.Lock()
	defer cache.Unlock()
	current, err := os.Stat(path)
	if err != nil || !current.Mode().IsRegular() {
		return Encoders{}, errors.New("FFmpeg executable unavailable")
	}
	if cache.path == path && cache.info != nil && cache.info.ModTime().Equal(current.ModTime()) &&
		cache.info.Size() == current.Size() && os.SameFile(cache.info, current) {
		return cache.encoders, nil
	}
	names, err := listEncoders(path)
	if err != nil {
		return Encoders{}, err
	}
	cache.path, cache.info, cache.encoders = path, current, Encoders{names: names}
	return cache.encoders, nil
}

func listEncoders(path string) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-hide_banner", "-encoders")
	cmd.Env = ChildEnv()
	failure := errors.New("cannot list FFmpeg video encoders with -encoders")
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return nil, failure
	}
	names := make(map[string]bool)
	// Limit the output of a misconfigured executable and discard banners,
	// audio/subtitle entries, descriptions and the legend ("V..... =").
	r := &io.LimitedReader{R: out, N: 1 << 20}
	scan := bufio.NewScanner(r)
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) >= 2 && len(fields[0]) == 6 && fields[0][0] == 'V' && fields[1] != "=" {
			names[fields[1]] = true
		}
	}
	if scan.Err() != nil || r.N == 0 {
		cancel()
	}
	if cmd.Wait() != nil || scan.Err() != nil || r.N == 0 || len(names) == 0 {
		return nil, failure
	}
	return names, nil
}
