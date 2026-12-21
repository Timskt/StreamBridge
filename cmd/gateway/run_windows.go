package main

import (
	"context"
	"log/slog"

	"golang.org/x/sys/windows/svc"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

type windowsService struct {
	cfg     *config.Config
	options app.Options
}

func runGateway(cfg *config.Config, options app.Options) error {
	service, err := svc.IsWindowsService()
	if err != nil {
		return err
	}
	if !service {
		return runConsole(cfg, options)
	}
	// New-Service installs a single-service process. Windows ignores the
	// dispatch table name for SERVICE_WIN32_OWN_PROCESS.
	return svc.Run("StreamBridge", windowsService{cfg: cfg, options: options})
}

func (s windowsService) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- app.RunWithOptions(ctx, s.cfg, version, s.options) }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case req := <-requests:
			switch req.Cmd {
			case svc.Interrogate:
				status <- req.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending, WaitHint: 65000}
				cancel()
			}
		case err := <-done:
			if err != nil {
				slog.Error("StreamBridge service failed", "error", err)
				return true, 1
			}
			return false, 0
		}
	}
}
