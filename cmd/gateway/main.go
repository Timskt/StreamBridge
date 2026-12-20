package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/editor"
)

var version = "0.2.0-dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("command failed", "error", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: streambridge <run|edit|validate|version> [flags]")
	}
	switch args[0] {
	case "version":
		fmt.Println(version)
		return nil
	case "run", "edit", "validate":
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		configPath := flags.String("config", "configs/gateway.yaml", "path to YAML configuration")
		web := args[0] == "edit"
		port := 8080
		var codeFile string
		if args[0] == "run" {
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
		if codeFile != "" && !web {
			return fmt.Errorf("--web-code-file requires edit or run --web")
		}
		if args[0] == "edit" {
			return runWeb(*configPath, port, codeFile, nil)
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
		if web {
			return runWeb(*configPath, port, codeFile, cfg)
		}
		return runGateway(cfg)
	default:
		return fmt.Errorf("unknown command %q, expected run, edit, validate, or version", args[0])
	}
}

func runConsole(cfg *config.Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return app.Run(ctx, cfg, version)
}

func runWeb(configPath string, port int, codeFile string, cfg *config.Config) error {
	server, err := editor.Listen(configPath, port)
	if err != nil {
		return err
	}
	defer server.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if codeFile == "" {
		info, err := os.Stdout.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice == 0 {
			return fmt.Errorf("use an interactive terminal or --web-code-file to keep the editor code out of logs")
		}
		fmt.Println("临时编辑码", server.Code())
	} else {
		if filepath.Clean(codeFile) == filepath.Clean(configPath) {
			return fmt.Errorf("choose a separate path for the editor code")
		}
		file, err := os.OpenFile(codeFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return fmt.Errorf("create editor code file: %w", err)
		}
		created, statErr := file.Stat()
		defer func() {
			current, err := os.Lstat(codeFile)
			if err == nil && os.SameFile(created, current) {
				if err := os.Remove(codeFile); err != nil {
					slog.Warn("remove editor code file", "error", err)
				}
			}
		}()
		_, writeErr := fmt.Fprintln(file, server.Code())
		if err := errors.Join(statErr, writeErr, file.Close()); err != nil {
			return fmt.Errorf("write editor code file: %w", err)
		}
	}
	fmt.Println("本机配置与状态页面", server.Address())
	if cfg == nil {
		return server.Run(ctx, nil)
	}
	return app.RunWithStatus(ctx, cfg, version, server.Run)
}
