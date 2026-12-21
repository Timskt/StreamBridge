package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/doctor"
	"streambridge/internal/update"
)

var version = "0.3.0-dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("command failed", "error", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: streambridge <run|edit|validate|doctor|version|update|rollback> [flags]")
	}
	switch args[0] {
	case "doctor":
		return runDoctor(args[1:])
	case "version":
		fmt.Println(version)
		return nil
	case "update", "rollback":
		return changeVersion(args)
	case "run", "edit", "validate":
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		configPath := flags.String("config", "configs/gateway.yaml", "path to YAML configuration")
		web := args[0] == "edit"
		port := 8080
		var codeFile string
		var watch bool
		var options app.Options
		if args[0] == "run" {
			flags.BoolVar(&watch, "watch", false, "apply changes to the YAML configuration every two seconds")
			flags.StringVar(&options.DiagnosticsFile, "diagnostics-file", "", "periodically replace a private rolling diagnostics JSON file")
			flags.Int64Var(&options.StallSeconds, "stall-seconds", 5, "alert after this many seconds without a video frame (1-3600)")
			flags.BoolVar(&web, "web", false, "enable local configuration and status page")
		}
		if args[0] != "validate" {
			flags.IntVar(&port, "web-port", port, "loopback port for the web page (0 selects a free port)")
			flags.StringVar(&codeFile, "web-code-file", "", "create a private temporary editor code file instead of printing to a terminal")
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
		if codeFile != "" && !web {
			return fmt.Errorf("--web-code-file requires edit or run --web")
		}
		if args[0] == "edit" {
			return runWeb(*configPath, port, codeFile, nil, options)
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
			fmt.Printf("configuration %q is valid\n", *configPath)
			return nil
		}
		if web {
			return runWeb(*configPath, port, codeFile, cfg, options)
		}
		return runGateway(cfg, options)
	default:
		return fmt.Errorf("unknown command %q, expected doctor, run, edit, validate, version, update, or rollback", args[0])
	}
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
	if args[0] == "update" {
		flags.StringVar(&tag, "tag", "latest", "GitHub release tag, e.g. v1.0.0")
		flags.StringVar(&configPath, "config", "", "validate the candidate against this local YAML before replacing it")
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
	if args[0] == "update" {
		installed, err = update.ApplyWithEdition(ctx, tag, app.Edition, configPath)
	} else {
		installed, err = update.Rollback(ctx)
	}
	if err != nil {
		return err
	}
	fmt.Printf("Installed StreamBridge %s. Restart the gateway to use this executable.\n", installed)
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
	report := doctor.Inspect(*configPath)
	if err := doctor.Write(os.Stdout, report, *jsonOutput); err != nil {
		return err
	}
	if doctor.HasFatal(report) {
		return fmt.Errorf("doctor found configuration errors")
	}
	return nil
}
