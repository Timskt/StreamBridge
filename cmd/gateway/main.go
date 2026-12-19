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
)

const version = "0.1.0-dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("command failed", "error", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: streambridge <run|validate|version> [flags]")
	}
	switch args[0] {
	case "version":
		fmt.Println(version)
		return nil
	case "run", "validate":
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		configPath := flags.String("config", "configs/gateway.yaml", "path to YAML configuration")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		cfg, err := config.Load(*configPath)
		if err != nil {
			return err
		}
		if err := cfg.Validate(); err != nil {
			return fmt.Errorf("invalid configuration: %w", err)
		}
		if args[0] == "validate" {
			fmt.Printf("configuration %q is valid\n", *configPath)
			return nil
		}

		return runGateway(cfg)
	default:
		return fmt.Errorf("unknown command %q; expected run, validate, or version", args[0])
	}
}

func runConsole(cfg *config.Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return app.Run(ctx, cfg, version)
}
