//go:build !lite && !liteweb

package filter

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"streambridge/internal/config"
)

// The service uses one FFmpeg executable at a time. Serialize concurrent
// configuration checks and keep only the most recently observed revision.
type encoderCache struct {
	mu    sync.Mutex
	path  string
	info  os.FileInfo
	names map[string]bool
}

var encoders encoderCache

func (c *encoderCache) check(path string, spec config.Filter) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	current, err := os.Stat(path)
	if err != nil || !current.Mode().IsRegular() {
		return errors.New("FFmpeg executable unavailable")
	}
	if c.path != path || c.info == nil || !c.info.ModTime().Equal(current.ModTime()) || c.info.Size() != current.Size() || !os.SameFile(c.info, current) {
		names, err := listEncoders(path)
		if err != nil {
			return err
		}
		c.path, c.info, c.names = path, current, names
	}
	encoder := spec.Encoder
	if encoder == "" {
		encoder = "libx264"
	}
	if !c.names[encoder] {
		return fmt.Errorf("filter %q requires missing FFmpeg encoder %s", spec.ID, encoder)
	}
	if spec.PlaceholderSeconds > 0 && !c.names["libx264"] {
		return fmt.Errorf("filter %q placeholder_seconds requires missing FFmpeg encoder libx264", spec.ID)
	}
	return nil
}

// Listing the compiled encoders does not initialize CUDA or encode a frame.
func listEncoders(path string) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-hide_banner", "-encoders")
	cmd.Env = childEnv()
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
