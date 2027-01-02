package update

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

type windowsService struct{ *mgr.Service }

func openService(name string) (managedService, error) {
	if task, ok := scheduledTaskName(name); ok {
		return openScheduledTask(task)
	}
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return nil, err
	}
	defer windows.CloseServiceHandle(scm)
	key, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	handle, err := windows.OpenService(scm, key, windows.SERVICE_QUERY_STATUS|windows.SERVICE_QUERY_CONFIG|windows.SERVICE_START|windows.SERVICE_STOP)
	if err != nil {
		return nil, err
	}
	return windowsService{&mgr.Service{Name: name, Handle: handle}}, nil
}

func (s windowsService) close() { _ = s.Close() }

func (s windowsService) running(ctx context.Context, exe, path string) error {
	state, err := s.Query()
	if err != nil || state.State != svc.Running || state.ProcessId == 0 {
		return errors.New("Windows service is not running")
	}
	config, err := s.Config()
	if err != nil || config.ServiceType != windows.SERVICE_WIN32_OWN_PROCESS {
		return errors.New("expected a dedicated StreamBridge Windows service")
	}
	args, err := windows.DecomposeCommandLine(config.BinaryPathName)
	if err != nil {
		return errors.New("cannot verify Windows service command")
	}
	if err := checkCommand(exe, path, args); err != nil {
		return err
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, state.ProcessId)
	if err != nil {
		return errors.New("cannot inspect Windows service executable")
	}
	defer windows.CloseHandle(process)
	buf := make([]uint16, 32768)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(process, 0, &buf[0], &n); err != nil || !samePath(exe, windows.UTF16ToString(buf[:n])) {
		return errors.New("Windows service is running a different executable")
	}
	return ctx.Err()
}

func (s windowsService) stop(ctx context.Context) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	requested := false
	for {
		state, err := s.Query()
		if err != nil {
			return err
		}
		switch state.State {
		case svc.Stopped:
			return nil
		case svc.Running, svc.Paused:
			if !requested {
				if _, err := s.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
					return err
				}
				requested = true
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s windowsService) start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return err
	}
	return nil
}
