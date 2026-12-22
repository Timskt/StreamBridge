package update

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type systemdService string

func openService(name string) (managedService, error) {
	return systemdService(strings.TrimSuffix(name, ".service") + ".service"), nil
}

func (s systemdService) close() {}

func (s systemdService) command(ctx context.Context, action string, args ...string) ([]byte, error) {
	argv := []string{"--system", "--no-pager", "--no-ask-password", action}
	argv = append(argv, args...)
	argv = append(argv, string(s))
	cmd := exec.CommandContext(ctx, "systemctl", argv...)
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("systemctl %s failed: %w", action, err)
	}
	return out, nil
}

func (s systemdService) running(parent context.Context, exe, path string) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	out, err := s.command(ctx, "show", "--property=ActiveState,MainPID")
	if err != nil {
		return err
	}
	var active bool
	var pid int
	for line := range strings.SplitSeq(string(out), "\n") {
		if line == "ActiveState=active" {
			active = true
		}
		if value, ok := strings.CutPrefix(line, "MainPID="); ok {
			pid, _ = strconv.Atoi(value)
		}
	}
	if !active || pid <= 1 {
		return errors.New("systemd service is not active")
	}
	proc := "/proc/" + strconv.Itoa(pid)
	running, err := os.Stat(proc + "/exe")
	if err != nil {
		return errors.New("cannot inspect systemd service executable")
	}
	installed, err := os.Stat(exe)
	if err != nil || !os.SameFile(installed, running) {
		return errors.New("systemd service is running a different executable")
	}
	args, err := os.ReadFile(proc + "/cmdline")
	if err != nil {
		return errors.New("cannot verify systemd service command")
	}
	return checkCommand(exe, path, strings.Split(string(bytes.TrimSuffix(args, []byte{0})), "\x00"))
}

func (s systemdService) stop(ctx context.Context) error {
	_, err := s.command(ctx, "stop")
	return err
}

func (s systemdService) start(ctx context.Context) error {
	_, err := s.command(ctx, "start")
	return err
}
