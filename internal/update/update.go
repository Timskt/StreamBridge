package update

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Apply installs the latest release (empty tag or "latest") or an explicit v*
// release. The caller decides when to restart running services.
func Apply(ctx context.Context, tag string, lite bool) (string, error) {
	edition := "standard"
	if lite {
		edition = "lite"
	}
	return ApplyWithEdition(ctx, tag, edition, "")
}

// ApplyWithConfig validates a candidate executable against a local YAML file
// before replacing the installed program. It does not contact the camera or
// SIP platform.
func ApplyWithConfig(ctx context.Context, tag string, lite bool, configPath string) (string, error) {
	edition := "standard"
	if lite {
		edition = "lite"
	}
	return ApplyWithEdition(ctx, tag, edition, configPath)
}

func ApplyWithEdition(ctx context.Context, tag, edition, configPath string) (string, error) {
	return ApplyRelease(ctx, tag, edition, configPath, Options{})
}

type Options struct {
	Service           *ServiceCheck
	RequireProvenance bool
	Package           string
	Checksums         string
	DryRun            bool
}

// ApplyRelease checks optional provenance before extracting or running any candidate.
func ApplyRelease(ctx context.Context, tag, edition, configPath string, options Options) (string, error) {
	if err := options.validatePackage(tag); err != nil {
		return "", err
	}
	if options.Service != nil {
		check := *options.Service
		if err := check.validate(); err != nil {
			return "", err
		}
		options.Service = &check
	}
	if edition != "standard" && edition != "lite" && edition != "lite-web" {
		return "", fmt.Errorf("unsupported StreamBridge edition")
	}
	exe, err := executable()
	if err != nil {
		return "", err
	}
	client := &http.Client{Timeout: 2 * time.Minute, CheckRedirect: checkRedirect}
	return installRelease(ctx, exe, client, tag, packageNameEdition(runtime.GOOS, runtime.GOARCH, edition), configPath, options)
}

// Rollback swaps the running executable with its one saved predecessor.
func Rollback(ctx context.Context) (string, error) {
	exe, err := executable()
	if err != nil {
		return "", err
	}
	return installWithConfig(ctx, exe, nil, "", "", "")
}

func executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

func prepare(ctx context.Context, client *http.Client, tag, name, candidate string, mode os.FileMode, options Options) (string, error) {
	archive, err := os.OpenFile(filepath.Join(filepath.Dir(candidate), name), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return "", err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	var version string
	if options.Package != "" {
		err = stagePackage(ctx, options, name, archive)
		if tag != "latest" {
			version = tag
		}
	} else {
		version, err = download(ctx, client, tag, name, archive)
	}
	if err != nil {
		return "", err
	}
	if options.RequireProvenance {
		if err := verifyProvenance(ctx, archive.Name(), version); err != nil {
			return "", err
		}
	}
	f, err := os.OpenFile(candidate, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	err = unpack(archive, name, f)
	if err == nil {
		err = f.Chmod(mode.Perm())
	}
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return "", fmt.Errorf("prepare executable: %w", err)
	}
	return version, nil
}

func verifyProvenance(ctx context.Context, archive, tag string) error {
	const repo = "Timskt/StreamBridge"
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "attestation", "verify", archive,
		"--repo", repo, "--signer-workflow", repo+"/.github/workflows/ci.yml",
		"--source-ref", "refs/tags/"+tag, "--deny-self-hosted-runners")
	cmd.Env = append(os.Environ(), "GH_HOST=github.com", "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1")
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, exec.ErrNotFound) {
			return errors.New("--require-provenance requires GitHub CLI (gh)")
		}
		return errors.New("release provenance verification failed; check GitHub CLI access and release attestations")
	}
	return nil
}

func checkVersion(ctx context.Context, candidate, want string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, candidate, "version")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("check executable version: %w", err)
	}
	version := strings.TrimSpace(string(out))
	// Local development builds may lack the leading v on rollback.
	if !releaseTag.MatchString("v"+strings.TrimPrefix(version, "v")) || (want != "" && version != want) {
		return "", fmt.Errorf("unexpected executable version")
	}
	return version, nil
}

func digest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return string(h.Sum(nil)), err
}

func install(ctx context.Context, exe string, client *http.Client, tag, name string) (string, error) {
	return installWithConfig(ctx, exe, client, tag, name, "")
}

func installWithConfig(ctx context.Context, exe string, client *http.Client, tag, name, configPath string) (string, error) {
	return installRelease(ctx, exe, client, tag, name, configPath, Options{})
}

func installRelease(ctx context.Context, exe string, client *http.Client, tag, name, configPath string, options Options) (string, error) {
	guard := options.Service
	// Atomic creation excludes concurrent updates and keeps all renames on
	// the executable's filesystem. Never recursively delete a failed rescue.
	work := exe + ".update"
	if err := os.Mkdir(work, 0700); err != nil {
		return "", fmt.Errorf("reserve update directory: %w", err)
	}
	defer os.Remove(work)
	if guard != nil {
		if err := guard.open(ctx, exe); err != nil {
			return "", err
		}
		defer guard.service.close()
	}
	current, err := os.Lstat(exe)
	if err != nil {
		return "", err
	}
	if !current.Mode().IsRegular() {
		return "", fmt.Errorf("expected a regular executable")
	}
	candidate := exe + ".previous"
	backup, err := os.Lstat(candidate)
	if err == nil {
		if !backup.Mode().IsRegular() || os.SameFile(current, backup) {
			return "", fmt.Errorf("invalid rollback file")
		}
	} else if !os.IsNotExist(err) || name == "" {
		return "", fmt.Errorf("check rollback file: %w", err)
	}
	var want string
	if name != "" {
		candidate = filepath.Join(work, "new.exe")
		defer os.Remove(candidate)
		want, err = prepare(ctx, client, tag, name, candidate, current.Mode(), options)
		if err != nil {
			return "", err
		}
	}
	version, err := checkVersion(ctx, candidate, want)
	if err != nil {
		return "", err
	}
	if configPath != "" && name != "" {
		if err := validateCandidate(ctx, candidate, configPath); err != nil {
			return "", err
		}
	}
	if options.DryRun {
		return version, ctx.Err()
	}
	var before, after string
	if name != "" {
		// Retrying the same download must not destroy the rollback slot.
		// Compare bytes since full and lite builds can have the same tag.
		before, err = digest(exe)
		if err != nil {
			return "", err
		}
		after, err = digest(candidate)
		if err != nil {
			return "", err
		}
		if before == after {
			if guard != nil {
				if _, err := guard.baseline(ctx); err != nil {
					return "", err
				}
			}
			return version, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if guard != nil {
		if err := guard.install(ctx, exe, candidate, before, after); err != nil {
			return "", err
		}
		return version, nil
	}
	if err := replace(exe, candidate, runtime.GOOS == "windows"); err != nil {
		return "", fmt.Errorf("replace executable: %w", err)
	}
	return version, nil
}

func validateCandidate(ctx context.Context, candidate, configPath string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, candidate, "validate", "--config", configPath)
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("candidate rejected configuration")
	}
	return nil
}

func replace(exe, candidate string, windows bool) error {
	saved := filepath.Join(exe+".update", "running")
	backup := exe + ".previous"
	var stagedBackup string
	if windows && filepath.Clean(candidate) != filepath.Clean(backup) {
		if info, err := os.Lstat(backup); err == nil {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("invalid rollback file")
			}
			stagedBackup = filepath.Join(exe+".update", "previous")
			if err := os.Rename(backup, stagedBackup); err != nil {
				return err
			}
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	restoreBackup := func() error {
		if stagedBackup == "" {
			return nil
		}
		return os.Rename(stagedBackup, backup)
	}
	// Unix can atomically replace a running image. Windows can rename it,
	// but cannot overwrite it while the CLI (or the service) is running.
	if windows {
		if err := os.Rename(exe, saved); err != nil {
			return errors.Join(err, restoreBackup())
		}
	} else if err := os.Link(exe, saved); err != nil {
		return err
	}
	if err := os.Rename(candidate, exe); err != nil {
		if windows {
			return errors.Join(err, os.Rename(saved, exe), restoreBackup())
		}
		return errors.Join(err, os.Remove(saved))
	}
	if err := os.Rename(saved, backup); err != nil {
		// Restore both names, including the rollback candidate if consumed.
		if undo := os.Rename(exe, candidate); undo != nil {
			return errors.Join(err, undo, fmt.Errorf("original executable retained at %s", saved), restoreBackup())
		}
		return errors.Join(err, os.Rename(saved, exe), restoreBackup())
	}
	if stagedBackup != "" {
		_ = os.Remove(stagedBackup)
	}
	return nil
}
