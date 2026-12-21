//go:build !lite || liteweb

package main

import (
	"context"
	"errors"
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

func runWeb(configPath string, port int, codeFile string, cfg *config.Config, options app.Options) error {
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
	options.Serve = server.Run
	return app.RunWithOptions(ctx, cfg, version, options)
}
