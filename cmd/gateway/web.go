//go:build !lite || liteweb

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/editor"
)

func runWeb(configPath string, web webOptions, cfg *config.Config, options app.Options) error {
	for _, path := range []string{configPath, web.loginFile, web.codeFile, web.readOnlyFile, web.accountsFile, options.DiagnosticsFile, options.LogFile} {
		if path != "" {
			if err := editor.CheckOutsideAssets(path); err != nil {
				return err
			}
		}
	}
	primaryCodePath := web.loginFile
	if primaryCodePath == "" {
		primaryCodePath = web.codeFile
	}
	if web.readOnlyFile != "" && sameWebCodePath(web.readOnlyFile, primaryCodePath) {
		return errors.New("read-only and editor login codes require separate files")
	}
	readOnlyCode := ""
	if web.readOnlyFile != "" {
		var readErr error
		readOnlyCode, readErr = readWebReadOnlyCode(web.readOnlyFile, configPath, options.DiagnosticsFile)
		if readErr != nil {
			return readErr
		}
	}
	var server *editor.Server
	var err error
	if web.loginFile != "" {
		code, readErr := readWebLogin(web.loginFile, configPath, options.DiagnosticsFile)
		if readErr != nil {
			return readErr
		}
		server, err = editor.ListenWithCodesAt(configPath, net.JoinHostPort(web.listen, strconv.Itoa(web.port)), code, readOnlyCode)
	} else if web.readOnlyFile != "" {
		server, err = editor.ListenWithReadOnlyCodeAt(configPath, net.JoinHostPort(web.listen, strconv.Itoa(web.port)), readOnlyCode)
	} else {
		server, err = editor.ListenWithAddress(configPath, net.JoinHostPort(web.listen, strconv.Itoa(web.port)))
	}
	if err != nil {
		return err
	}
	defer server.Close()
	if cfg != nil && web.port == 0 && cfg.RTSPListen != "" {
		if err := server.AvoidRTSPPort(cfg.RTSPListen); err != nil {
			return err
		}
	}
	if err := server.ConfigureVariableNamespaces(cfg); err != nil {
		return err
	}
	if web.accountsFile != "" {
		if err := editor.CheckAccountPath(web.accountsFile, configPath); err != nil {
			return err
		}
		if sameWebCodePath(web.accountsFile, web.certFile) || sameWebCodePath(web.accountsFile, primaryCodePath) || sameWebCodePath(web.accountsFile, web.readOnlyFile) || sameWebCodePath(web.accountsFile, web.keyFile) {
			return errors.New("monitoring accounts require a separate private file")
		}
		data, err := readPrivateWebFile(web.accountsFile, configPath, options.DiagnosticsFile, 65536, errors.New("--web-accounts-file requires a private regular file up to 64 KiB"))
		if err != nil {
			return err
		}
		if err := server.ConfigureAccounts(data); err != nil {
			return err
		}
	}
	if web.certFile != "" {
		server.SetSecureScheme(true)
	}
	if cfg != nil {
		if err := validateWorkflowDeployment(configPath, cfg); err != nil {
			return err
		}
	}
	if web.loginFile == "" && web.codeFile == "" {
		info, err := os.Stdout.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice == 0 {
			return fmt.Errorf("use an interactive terminal or --web-code-file to keep the editor code out of logs")
		}
	}
	if web.codeFile != "" {
		cleanup, err := writeWebCode(web.codeFile, configPath, options.DiagnosticsFile, server.Code())
		if err != nil {
			return err
		}
		defer func() {
			if err := cleanup(); err != nil {
				slog.Warn("remove editor code file", "error", err)
			}
		}()
	}
	// In run mode the gateway must finish binding its listeners before
	// clients can use the announced address and temporary login file.
	serve := func(ctx context.Context, gateway *app.Gateway) error {
		if web.loginFile != "" {
			fmt.Println("已从独立文件加载工作台登录码")
		} else if web.codeFile == "" {
			fmt.Println("临时编辑码", server.Code())
		}
		fmt.Println("配置与状态页面")
		for _, address := range server.Addresses() {
			fmt.Println(address)
		}
		if web.certFile != "" {
			return server.RunTLS(ctx, gateway, web.certFile, web.keyFile)
		}
		return server.Run(ctx, gateway)
	}
	if cfg == nil {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return serve(ctx, nil)
	}
	options.ValidateWorkflowDeployment = func(candidate *config.Config) error {
		return validateWorkflowDeployment(configPath, candidate)
	}
	options.Serve = func(ctx context.Context, gateway *app.Gateway) error {
		if err := server.ConfigureWorkflowDeployment(cfg, options.WatchPath != ""); err != nil {
			return err
		}
		return serve(ctx, gateway)
	}
	return runGateway(cfg, options)
}

// Only read the explicitly selected file at startup. A missing or malformed
// login must fail startup rather than leave an unattended random credential.
func readWebLogin(path, configPath, historyPath string) (string, error) {
	return readWebCode(path, configPath, historyPath, "--web-login-file")
}

func readWebReadOnlyCode(path, configPath, historyPath string) (string, error) {
	return readWebCode(path, configPath, historyPath, "--web-readonly-login-file")
}

func readWebCode(path, configPath, historyPath, flag string) (string, error) {
	invalid := fmt.Errorf("%s requires a separate private regular file containing one login code", flag)
	data, err := readPrivateWebFile(path, configPath, historyPath, 130, invalid)
	if err != nil {
		return "", err
	}
	line, terminated := strings.CutSuffix(data, "\n")
	if terminated {
		line = strings.TrimSuffix(line, "\r")
	}
	return line, nil
}

func readPrivateWebFile(path, configPath, historyPath string, limit int64, invalid error) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return "", invalid
	}
	for _, reserved := range []string{configPath, historyPath} {
		if reserved == "" {
			continue
		}
		other, err := os.Stat(reserved)
		if err != nil && !os.IsNotExist(err) || os.SameFile(info, other) {
			return "", invalid
		}
	}
	file, err := os.Open(path)
	if err != nil {
		return "", invalid
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(opened, info) {
		return "", invalid
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		return "", invalid
	}
	return string(data), nil
}

func sameWebCodePath(first, second string) bool {
	if first == "" || second == "" {
		return false
	}
	firstAbsolute, firstErr := filepath.Abs(first)
	secondAbsolute, secondErr := filepath.Abs(second)
	if firstErr != nil || secondErr != nil {
		return false
	}
	if runtime.GOOS == "windows" && strings.EqualFold(firstAbsolute, secondAbsolute) || firstAbsolute == secondAbsolute {
		return true
	}
	firstInfo, firstErr := os.Stat(first)
	secondInfo, secondErr := os.Stat(second)
	return firstErr == nil && secondErr == nil && os.SameFile(firstInfo, secondInfo)
}

// Keep the file locked for the lifetime of its owner. Only a leftover code
// with our format can be refreshed after an unclean shutdown.
func writeWebCode(path, configPath, historyPath, code string) (func() error, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	previous, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, other := range []string{configPath, historyPath} {
		if other == "" {
			continue
		}
		absolute, err := filepath.Abs(other)
		if err != nil {
			return nil, err
		}
		info, _ := os.Stat(absolute)
		if absolute == path || runtime.GOOS == "windows" && strings.EqualFold(absolute, path) || os.SameFile(previous, info) {
			return nil, errors.New("choose a separate path for the editor code")
		}
	}
	flags := os.O_RDWR
	if previous == nil {
		flags |= os.O_CREATE | os.O_EXCL
	} else if !previous.Mode().IsRegular() || previous.Size() > 160 || runtime.GOOS != "windows" && previous.Mode().Perm()&0077 != 0 {
		return nil, errors.New("editor code path must be a private regular file")
	}
	file, err := os.OpenFile(path, flags, 0600)
	if err != nil {
		return nil, fmt.Errorf("open editor code file: %w", err)
	}
	opened, err := file.Stat()
	if err != nil || previous != nil && !os.SameFile(previous, opened) {
		file.Close()
		return nil, errors.New("editor code path changed during startup")
	}
	if err := lockCodeFile(file); err != nil {
		file.Close()
		return nil, fmt.Errorf("lock editor code file: %w", err)
	}
	if previous != nil {
		old, err := io.ReadAll(io.LimitReader(file, 161))
		body, tagged := strings.CutPrefix(string(old), "sbw-")
		body, terminated := strings.CutSuffix(body, "\n")
		if err != nil || !tagged || !terminated || len(body) < 26 || strings.Trim(body, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
			file.Close()
			return nil, errors.New("editor code path contains an unrelated file")
		}
	}
	cleanup := func() error {
		closeErr := file.Close()
		current, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return closeErr
		}
		if err == nil && os.SameFile(current, opened) {
			data, readErr := os.ReadFile(path)
			if readErr == nil && string(data) == code+"\n" {
				return errors.Join(closeErr, os.Remove(path))
			}
			err = readErr
		}
		return errors.Join(closeErr, err)
	}
	if _, err = file.WriteAt([]byte(code+"\n"), 0); err == nil {
		err = file.Truncate(int64(len(code) + 1))
	}
	if err != nil {
		return nil, errors.Join(err, cleanup())
	}
	return cleanup, nil
}
