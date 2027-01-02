package update

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"streambridge/internal/status"
)

const unhealthyTaskFixture = "StreamBridge test executable with unhealthy registration"

func TestWindowsScheduledTaskLocalLauncher(t *testing.T) {
	directory := t.TempDir()
	name := "start gateway.ps1"
	path := filepath.Join(directory, name)
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-NoProfile", "-File", path}, {"-File", name}, {"-ExecutionPolicy", "Bypass", "-File", name}} {
		if err := verifyLocalLauncher(directory, args); err != nil {
			t.Fatalf("rejected regular local script: %v", err)
		}
	}
	unc := string([]byte{92, 92}) + filepath.Join("example.invalid", "share", name)
	for _, args := range [][]string{{"-Command", path}, {"-File", "missing.ps1"}, {"-File", unc}, {"-File", filepath.Join("..", name)}} {
		if err := verifyLocalLauncher(directory, args); err == nil {
			t.Fatalf("accepted a nonlocal, missing or inline launcher: %v", args)
		}
	}
}

const registerTaskFixture = `
$ErrorActionPreference = 'Stop'
$service = New-Object -ComObject 'Schedule.Service'
$service.Connect()
$folder = $service.GetFolder('\')
$name = $env:SB_TEST_TASK_NAME
if ([string]::IsNullOrEmpty($env:SB_TEST_TASK_ACTION)) {
    foreach ($task in $folder.GetTasks(1)) {
        if ($task.Name -cne $name) { continue }
        $task.Enabled = $false
        if ($task.GetInstances(0).Count -ne 0) { $task.Stop(0) }
        $folder.DeleteTask($name, 0)
        break
    }
    exit
}
$definition = $service.NewTask(0)
$definition.Settings.MultipleInstances = 2
$definition.Settings.AllowDemandStart = $true
$definition.Settings.DisallowStartIfOnBatteries = $false
$definition.Settings.StopIfGoingOnBatteries = $false
$definition.Settings.ExecutionTimeLimit = 'PT5M'
$definition.Settings.RestartCount = 1
$definition.Settings.RestartInterval = 'PT1M'
$action = $definition.Actions.Create(0)
$action.Path = $env:SB_TEST_TASK_ACTION
$action.Arguments = $env:SB_TEST_TASK_ARGS
$action.WorkingDirectory = $env:SB_TEST_TASK_DIR
$null = $folder.RegisterTaskDefinition($name, $definition, 2, 'SYSTEM', $null, 5, $null)
`

func TestWindowsScheduledTaskController(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_TEST_SCHEDULED_TASK") != "1" {
		t.Skip("set STREAMBRIDGE_TEST_SCHEDULED_TASK=1 on an elevated Windows test host")
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Fatal("temporary scheduled task test requires an elevated test process")
	}
	for _, launch := range []string{"direct", "powershell"} {
		t.Run(launch, func(t *testing.T) {
			dir := t.TempDir()
			id := "StreamBridge-UpdateTest-" + rand.Text()
			exe := filepath.Join(dir, id+".exe")
			if err := copyTaskFixture(exe); err != nil {
				t.Fatal(err)
			}
			diagnostics := filepath.Join(dir, "gateway diagnostics.json")
			service, err := openScheduledTask(`\` + id)
			if err != nil {
				t.Fatal(err)
			}
			task := service.(*scheduledTask)
			controller := task.controller.(windowsTaskController)
			action := exe
			args := []string{"run", "--diagnostics-file", diagnostics}
			if launch == "powershell" {
				script := filepath.Join(dir, "start gateway.ps1")
				contents := "param([string]$Executable, [string]$Diagnostics)\n" +
					"& (Join-Path $PSScriptRoot $Executable) run --diagnostics-file $Diagnostics\n" +
					"exit $LASTEXITCODE\n"
				if err := os.WriteFile(script, []byte(contents), 0600); err != nil {
					t.Fatal(err)
				}
				action = controller.powershell
				args = []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", script, filepath.Base(exe), diagnostics}
			}
			t.Cleanup(func() {
				if err := setWindowsTaskFixture(context.Background(), controller.powershell, id, "", "", nil); err != nil {
					t.Errorf("clean up temporary test task: %v", err)
				}
			})
			if err := setWindowsTaskFixture(t.Context(), controller.powershell, id, action, dir, args); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			original, err := controller.query(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := controller.change(ctx, "start", original.Revision); err != nil {
				t.Fatal(err)
			}
			guard := ServiceCheck{DiagnosticsFile: diagnostics, Window: 3 * time.Second, Timeout: 20 * time.Second,
				RequireVideo: true, exe: exe, service: task}
			waitForTaskFixture(t, ctx, &guard)
			wrong := filepath.Join(dir, "wrong rollout diagnostics.json")
			if err := os.WriteFile(wrong, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := task.running(ctx, exe, wrong); err == nil || !strings.Contains(err.Error(), "diagnostics path does not match") {
				t.Fatalf("wrong diagnostics accepted or check incomplete: %v", err)
			}
			exerciseWindowsTaskRollback(t, ctx, &guard)
			if err := task.stop(ctx); err != nil {
				t.Fatal(err)
			}
			stopped, err := controller.query(ctx)
			if err != nil || stopped.Enabled || stopped.Revision != original.Revision || len(stopped.Engines) != 0 {
				t.Fatalf("temporary task did not stop or its settings changed: %v", err)
			}
		})
	}
}

func exerciseWindowsTaskRollback(t *testing.T, ctx context.Context, guard *ServiceCheck) {
	t.Helper()
	work := guard.exe + ".update"
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(work, "candidate.exe")
	if err := copyTaskFixture(candidate); err != nil {
		t.Fatal(err)
	}
	trailer, err := os.OpenFile(candidate, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = trailer.WriteString(unhealthyTaskFixture)
	if err := errors.Join(err, trailer.Close()); err != nil {
		t.Fatal(err)
	}
	before, err := digest(guard.exe)
	if err != nil {
		t.Fatal(err)
	}
	after, err := digest(candidate)
	if err != nil {
		t.Fatal(err)
	}
	err = guard.install(ctx, guard.exe, candidate, before, after)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "registration") ||
		!strings.Contains(err.Error(), "restored previous executable and verified service health") {
		t.Fatalf("registration fault did not roll back with a healthy restart: %v", err)
	}
	if got, err := digest(guard.exe); err != nil || got != before {
		t.Fatalf("current executable was not restored: %v", err)
	}
	if got, err := digest(guard.exe + ".previous"); err != nil || got != after {
		t.Fatalf("failed candidate was not retained: %v", err)
	}
}

func TestMain(m *testing.M) {
	// A copied Go test binary stands in for the scheduled gateway process.
	if len(os.Args) == 4 && os.Args[1] == "run" && os.Args[2] == "--diagnostics-file" {
		if err := runWindowsTaskFixture(os.Args[3]); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runWindowsTaskFixture(diagnostics string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	file, err := os.Open(exe)
	if err != nil {
		return err
	}
	trailer := make([]byte, len(unhealthyTaskFixture))
	_, seekErr := file.Seek(-int64(len(trailer)), io.SeekEnd)
	_, readErr := io.ReadFull(file, trailer)
	if err := errors.Join(seekErr, readErr, file.Close()); err != nil {
		return err
	}
	state := "registered"
	if string(trailer) == unhealthyTaskFixture {
		state = "retrying"
	}
	started := time.Now()
	monitor := status.NewMonitor(started, 5, nil)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for i := 0; i < 180; i++ {
		monitor.Record(time.Now(), status.Snapshot{Running: true, UptimeSeconds: int64(i), Sources: []status.Source{{
			ID: "camera", State: "streaming", Flow: status.Flow{VideoFrames: uint64(i + 1)},
			Targets: []status.Target{{ID: "platform", State: state}},
		}}})
		// A Windows reader can briefly prevent atomic replacement. Keep
		// sampling so the next export still contains continuous history.
		if err := monitor.WriteHistory(diagnostics); err != nil && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return err
		}
		<-ticker.C
	}
	return nil
}

func copyTaskFixture(dest string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	source, err := os.Open(self)
	if err != nil {
		return err
	}
	defer source.Close()
	file, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, source)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

func setWindowsTaskFixture(parent context.Context, shell, id, action, dir string, args []string) error {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, "-NoProfile", "-NonInteractive", "-Command", registerTaskFixture)
	cmd.WaitDelay = time.Second
	cmd.Env = append(os.Environ(), "SB_TEST_TASK_NAME="+id, "SB_TEST_TASK_ACTION="+action,
		"SB_TEST_TASK_DIR="+dir, "SB_TEST_TASK_ARGS="+windows.ComposeCommandLine(args))
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func waitForTaskFixture(t *testing.T, ctx context.Context, guard *ServiceCheck) {
	t.Helper()
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		_, err := guard.health(time.Time{}, nil)
		if err == nil {
			if _, err = guard.baseline(ctx); err == nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("could not verify scheduled test gateway: %v", err)
		case <-ticker.C:
		}
	}
}
