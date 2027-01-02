package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/assets"
	"streambridge/internal/config"
	"streambridge/internal/doctor"
	"streambridge/internal/update"
)

var version = "v0.9.38-dev"

type webOptions struct {
	port         int
	listen       string
	codeFile     string
	loginFile    string
	readOnlyFile string
	accountsFile string
	certFile     string
	keyFile      string
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("command failed", "error", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: streambridge <run|edit|validate|migrate|doctor|test-source|version|update|rollback> [flags]")
	}
	switch args[0] {
	case "migrate":
		return migrateConfig(args[1:])
	case "doctor":
		return runDoctor(args[1:])
	case "test-source":
		return runTestSource(args[1:])
	case "version":
		fmt.Println(version)
		return nil
	case "update", "rollback":
		return changeVersion(args)
	case "run", "edit", "validate":
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		configPath := flags.String("config", "configs/gateway.yaml", "path to YAML configuration")
		web := args[0] == "edit"
		var editor webOptions
		var watch bool
		var options app.Options
		if args[0] == "run" {
			flags.StringVar(&options.WebhookSpool, "webhook-spool", "", "existing private directory for bounded webhook replay")
			flags.BoolVar(&watch, "watch", false, "apply changes to the YAML configuration every two seconds")
			flags.StringVar(&options.LogFile, "log-file", "", "absolute path for optional bounded gateway event logs")
			flags.IntVar(&options.LogMaxMiB, "log-max-mib", 4, "maximum MiB per event log (1-1024)")
			flags.IntVar(&options.LogFiles, "log-files", 3, "event log slots including the current file (1-16)")
			flags.StringVar(&options.DiagnosticsFile, "diagnostics-file", "", "periodically replace a private rolling diagnostics JSON file")
			flags.Int64Var(&options.StallSeconds, "stall-seconds", 5, "alert after this many seconds without a video frame (1-3600)")
			flags.BoolVar(&web, "web", false, "enable local configuration and status page")
		}
		if args[0] != "validate" {
			flags.IntVar(&editor.port, "web-port", 8080, "port for the web page (0 selects a free port)")
			flags.StringVar(&editor.listen, "web-listen", "127.0.0.1", "IPv4 address for the web page (0.0.0.0 listens on all interfaces)")
			flags.StringVar(&editor.codeFile, "web-code-file", "", "write a random temporary editor code to a private file")
			flags.StringVar(&editor.loginFile, "web-login-file", "", "read a persistent editor code from a separate private file")
			flags.StringVar(&editor.readOnlyFile, "web-readonly-login-file", "", "read a separate private code for read-only monitoring")
			flags.StringVar(&editor.accountsFile, "web-accounts-file", "", "private JSON list of monitoring and integration accounts")
			flags.StringVar(&editor.certFile, "web-cert-file", "", "serve the editor over HTTPS with this certificate")
			flags.StringVar(&editor.keyFile, "web-key-file", "", "serve the editor over HTTPS with this private key")
		}
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return fmt.Errorf("unexpected arguments after flags")
		}
		if watch {
			options.WatchPath = *configPath
		}
		if args[0] == "run" && (options.StallSeconds < 1 || options.StallSeconds > 3600) {
			return fmt.Errorf("--stall-seconds must be 1-3600")
		}
		if editor.loginFile != "" && editor.codeFile != "" {
			return fmt.Errorf("choose either --web-login-file or --web-code-file")
		}
		if editor.readOnlyFile != "" && !web {
			return fmt.Errorf("--web-readonly-login-file requires edit or run --web")
		}
		if (editor.certFile == "") != (editor.keyFile == "") {
			return fmt.Errorf("--web-cert-file and --web-key-file must be provided together")
		}
		if (editor.certFile != "" || editor.keyFile != "") && !web {
			return fmt.Errorf("--web-cert-file and --web-key-file require edit or run --web")
		}
		options.WebCodeFile = cmp.Or(editor.loginFile, editor.codeFile)
		options.WebReadOnlyCodeFile = editor.readOnlyFile
		options.WebAccountsFile = editor.accountsFile
		if editor.accountsFile != "" && !web {
			return fmt.Errorf("--web-accounts-file requires edit or run --web")
		}
		if options.WebCodeFile != "" && !web {
			return fmt.Errorf("--web-code-file and --web-login-file require edit or run --web")
		}
		if err := checkVariableStoragePaths(*configPath, options.DiagnosticsFile, options.WebCodeFile, options.WebReadOnlyCodeFile, options.WebAccountsFile, editor.certFile, editor.keyFile); err != nil {
			return err
		}
		if args[0] == "run" {
			options.ConfigFile = *configPath
			if err := options.CheckLogPaths(); err != nil {
				return err
			}
		}
		if assets.Enabled {
			if err := configureAssets(*configPath, web); err != nil {
				return err
			}
		}
		if args[0] == "run" || args[0] == "edit" {
			if err := recoverBundleBeforeLoad(*configPath); err != nil {
				return err
			}
		}
		if args[0] == "edit" {
			return runWeb(*configPath, editor, nil, options)
		}
		cfg, err := config.Load(*configPath)
		if err != nil {
			return err
		}
		if err := cfg.Validate(); err != nil {
			return fmt.Errorf("invalid configuration: %w", err)
		}
		if err := app.CheckFeatures(cfg); err != nil {
			return err
		}
		if args[0] == "validate" {
			if err := validateWorkflowDeployment(*configPath, cfg); err != nil {
				return err
			}
			fmt.Printf("configuration %q is valid\n", *configPath)
			return nil
		}
		if web {
			return runWeb(*configPath, editor, cfg, options)
		}
		if cfg.HasWorkflowDeployment() {
			return fmt.Errorf("workflow_set and workflow_set_file require run --web")
		}
		return runGateway(cfg, options)
	default:
		return fmt.Errorf("unknown command %q, expected doctor, test-source, run, edit, validate, migrate, version, update, or rollback", args[0])
	}
}

// Keep manual installations usable without granting access to the directory
// containing the YAML, login codes, or history. Packages set an explicit root.
func configureAssets(configPath string, web bool) error {
	if os.Getenv("STREAMBRIDGE_ASSETS") != "" {
		return nil
	}
	dir, err := filepath.Abs(configPath + ".assets")
	if err != nil {
		return fmt.Errorf("resolve the asset directory: %w", err)
	}
	if web {
		if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
			slog.Warn("asset directory unavailable, set STREAMBRIDGE_ASSETS for uploads")
			return nil
		}
	}
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("default asset directory must be a local directory without symlinks")
	}
	return os.Setenv("STREAMBRIDGE_ASSETS", dir)
}

func runConsole(cfg *config.Config, options app.Options) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return app.RunWithOptions(ctx, cfg, version, options)
}

func changeVersion(args []string) error {
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	var tag string
	var configPath string
	var supervised bool
	var check update.ServiceCheck
	var policy update.Options
	if args[0] == "update" {
		flags.BoolVar(&policy.RequireProvenance, "require-provenance", false, "verify the release archive with GitHub CLI before extracting it")
		flags.StringVar(&policy.Package, "package", "", "use a local platform/edition release archive instead of downloading it")
		flags.StringVar(&policy.Checksums, "checksums", "", "checksum manifest for --package (defaults to SHA256SUMS beside the package)")
		flags.BoolVar(&policy.DryRun, "dry-run", false, "check the staged release and exit without replacing the executable or restarting the service")
		flags.StringVar(&tag, "tag", "latest", "GitHub release tag, e.g. v1.0.0")
		flags.StringVar(&configPath, "config", "", "validate the candidate against this local YAML before replacing it")
		flags.BoolVar(&supervised, "auto-rollback", false, "restart a managed service and restore the previous executable if it fails health checks")
		flags.StringVar(&check.Name, "service", "", "systemd unit, Windows service, or Windows scheduled task (task:\\StreamBridge) for --auto-rollback")
		flags.StringVar(&check.DiagnosticsFile, "diagnostics-file", "", "absolute path to the managed service's rolling diagnostics JSON")
		flags.DurationVar(&check.Timeout, "health-timeout", 90*time.Second, "maximum wait per service health check")
		flags.DurationVar(&check.Window, "health-window", 5*time.Second, "continuous healthy sample interval (3s–60s)")
		flags.BoolVar(&check.RequireVideo, "require-video", false, "require video frame progress on at least one active input")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments after flags")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var installed string
	var err error
	if supervised {
		policy.Service = &check
		installed, err = update.ApplyRelease(ctx, tag, app.Edition, configPath, policy)
	} else if args[0] == "update" {
		var serviceFlag string
		flags.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "service", "diagnostics-file", "health-timeout", "health-window", "require-video":
				serviceFlag = f.Name
			}
		})
		if serviceFlag != "" {
			return fmt.Errorf("--%s requires --auto-rollback", serviceFlag)
		}
		installed, err = update.ApplyRelease(ctx, tag, app.Edition, configPath, policy)
	} else {
		installed, err = update.Rollback(ctx)
	}
	if err != nil {
		return err
	}
	if policy.DryRun {
		fmt.Printf("Verified StreamBridge %s. The installed executable was not changed.\n", installed)
	} else if supervised {
		fmt.Printf("StreamBridge %s service health verified.\n", installed)
	} else {
		fmt.Printf("Installed StreamBridge %s. Restart the gateway to use this executable.\n", installed)
	}
	return nil
}

func runDoctor(args []string) error {
	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	configPath := flags.String("config", "configs/gateway.yaml", "path to YAML configuration")
	jsonOutput := flags.Bool("json", false, "write a JSON report")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments after flags")
	}
	if assets.Enabled {
		if err := configureAssets(*configPath, false); err != nil {
			return err
		}
	}
	report := doctor.Inspect(*configPath)
	if err := doctor.Write(os.Stdout, report, *jsonOutput); err != nil {
		return err
	}
	if doctor.HasFatal(report) {
		return fmt.Errorf("doctor found configuration errors")
	}
	return nil
}
