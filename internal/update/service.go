package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"
)

// ServiceCheck opts into a supervised install. The existing service must be
// running this executable and producing its own rolling diagnostics file.
type ServiceCheck struct {
	Name, DiagnosticsFile string
	Timeout, Window       time.Duration
	RequireVideo          bool
	service               managedService
	exe                   string
}

type managedService interface {
	running(context.Context, string, string) error
	stop(context.Context) error
	start(context.Context) error
	close()
}

var serviceName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.@-]{0,199}$`)
var taskNamePart = regexp.MustCompile(`^[\pL\pN_][\pL\pN\pM_.@ -]{0,199}$`)

const scheduledTaskPrefix = "task:"

func scheduledTaskName(name string) (string, bool) {
	path, ok := strings.CutPrefix(name, scheduledTaskPrefix)
	if !ok || len(utf16.Encode([]rune(path))) > 230 || !strings.HasPrefix(path, "\\") {
		return "", false
	}
	for part := range strings.SplitSeq(path[1:], "\\") {
		if !taskNamePart.MatchString(part) || strings.TrimRight(part, " .") != part {
			return "", false
		}
	}
	return path, true
}

// ApplyWithService holds the regular update lock until the new service has
// proved healthy or the previous executable has been restored and checked.
func ApplyWithService(ctx context.Context, tag, edition, configPath string, check ServiceCheck) (string, error) {
	return ApplyRelease(ctx, tag, edition, configPath, Options{Service: &check})
}

func (g *ServiceCheck) validate() error {
	_, task := scheduledTaskName(g.Name)
	if task && runtime.GOOS != "windows" {
		return errors.New("scheduled tasks are supported only on Windows")
	}
	if (!serviceName.MatchString(g.Name) && !task) || !filepath.IsAbs(g.DiagnosticsFile) {
		return errors.New("--auto-rollback requires --service and an absolute --diagnostics-file path")
	}
	if g.Window < 3*time.Second || g.Window > 60*time.Second || g.Timeout < g.Window+15*time.Second || g.Timeout > 15*time.Minute {
		return errors.New("--health-window must be 3s–60s and --health-timeout at least 15s longer, up to 15m")
	}
	return nil
}

func (g *ServiceCheck) open(ctx context.Context, exe string) error {
	g.exe = exe
	if g.service == nil {
		s, err := openService(g.Name)
		if err != nil {
			return err
		}
		g.service = s
	}
	// Reject wrong units, paths and unhealthy baselines before downloading.
	if _, err := g.baseline(ctx); err != nil {
		g.service.close()
		return err
	}
	return nil
}

func (g *ServiceCheck) baseline(ctx context.Context) ([]int, error) {
	if err := g.service.running(ctx, g.exe, g.DiagnosticsFile); err != nil {
		return nil, fmt.Errorf("check current service: %w", err)
	}
	shape, err := g.health(time.Time{}, nil)
	if err != nil {
		return nil, fmt.Errorf("check current service diagnostics: %w", err)
	}
	return shape, nil
}

// Verify the managed instance, not just its user-provided unit name. Compare
// paths as well as underlying files: replacing one hard link leaves others old.
func checkCommand(exe, path string, argv []string) error {
	if len(argv) < 4 || argv[1] != "run" || !samePath(exe, argv[0]) {
		return errors.New("service must run this executable directly")
	}
	var diagnostics string
	for i := 2; i < len(argv); i++ {
		if argv[i] == "--" {
			break
		}
		if !strings.HasPrefix(argv[i], "-") {
			continue
		}
		arg := strings.TrimPrefix(strings.TrimPrefix(argv[i], "-"), "-")
		if arg == "diagnostics-file" && i+1 < len(argv) {
			i++
			diagnostics = argv[i]
		} else if value, ok := strings.CutPrefix(arg, "diagnostics-file="); ok {
			diagnostics = value
		}
	}
	if !samePath(path, diagnostics) {
		return errors.New("service diagnostics path does not match --diagnostics-file")
	}
	return nil
}

func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		a = canonicalWindowsPath(a)
		b = canonicalWindowsPath(b)
	}
	if !filepath.IsAbs(b) {
		return false
	}
	a, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	b, err = filepath.EvalSymlinks(b)
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(canonicalWindowsPath(a), canonicalWindowsPath(b))
	}
	return a == b
}

func canonicalWindowsPath(path string) string {
	path = strings.ReplaceAll(path, "/", `\`)
	lower := strings.ToLower(path)
	if strings.HasPrefix(lower, `\\?\unc\`) {
		path = `\\` + path[len(`\\?\unc\`):]
	} else if strings.HasPrefix(lower, `\\?\`) {
		path = path[len(`\\?\`):]
	}
	path = strings.ReplaceAll(path, `\`, "/")
	if strings.HasPrefix(path, "//") {
		return `\\` + strings.ReplaceAll(pathpkg.Clean(strings.TrimLeft(path[2:], "/")), "/", `\`)
	}
	return strings.ReplaceAll(pathpkg.Clean(path), "/", `\`)
}

func (g *ServiceCheck) install(ctx context.Context, exe, candidate, before, after string) error {
	// Repeat the check under the same lock after potentially long downloads.
	shape, err := g.baseline(ctx)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Once stop has begun, cancellation must not strand a stopped service.
	rescue := context.WithoutCancel(ctx)
	if err := g.stop(rescue); err != nil {
		return errors.Join(fmt.Errorf("stop before install: %w", err), g.start(rescue))
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(err, g.start(rescue))
	}
	if err := replace(exe, candidate, runtime.GOOS == "windows"); err != nil {
		return errors.Join(fmt.Errorf("replace executable: %w", err), g.start(rescue))
	}
	err = g.startAndCheck(ctx, shape)
	if err == nil {
		return nil
	}
	failed := fmt.Errorf("candidate health check failed: %w", err)
	if err := g.restore(rescue, before, after, shape); err != nil {
		return errors.Join(failed, fmt.Errorf("automatic rollback needs attention: %w", err))
	}
	return fmt.Errorf("%w; restored previous executable and verified service health", failed)
}

func (g *ServiceCheck) restore(ctx context.Context, before, after string, shape []int) error {
	// Only swap the exact pair installed by this invocation. Never roll back
	// an unrelated change or an identical-release retry.
	current, err := digest(g.exe)
	if err != nil || current != after {
		return errors.New("installed executable changed during health check")
	}
	backup := g.exe + ".previous"
	info, err := os.Lstat(backup)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("previous executable unavailable")
	}
	saved, err := digest(backup)
	if err != nil || saved != before {
		return errors.New("previous executable changed during health check")
	}
	if err := g.stop(ctx); err != nil {
		return errors.Join(fmt.Errorf("stop candidate: %w", err), g.start(ctx))
	}
	if err := replace(g.exe, backup, runtime.GOOS == "windows"); err != nil {
		return errors.Join(fmt.Errorf("restore executable: %w", err), g.start(ctx))
	}
	if err := g.startAndCheck(ctx, shape); err != nil {
		return fmt.Errorf("previous executable restored but service did not recover: %w", err)
	}
	return nil
}

func (g *ServiceCheck) stop(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 90*time.Second)
	defer cancel()
	return g.service.stop(ctx)
}

func (g *ServiceCheck) start(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 90*time.Second)
	defer cancel()
	if err := g.service.start(ctx); err != nil {
		return fmt.Errorf("start service: %w", err)
	}
	return nil
}

func (g *ServiceCheck) startAndCheck(parent context.Context, shape []int) error {
	ctx, cancel := context.WithTimeout(parent, g.Timeout)
	defer cancel()
	started := time.Now()
	if err := g.start(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		_, err := g.health(started, shape)
		if err == nil {
			err = g.service.running(ctx, g.exe, g.DiagnosticsFile)
			if err == nil {
				return ctx.Err()
			}
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-ticker.C:
		}
	}
}
