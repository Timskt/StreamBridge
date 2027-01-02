package update

import (
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Use only the test's uniquely named task. Read back through COM so a setting
// lost when the ScheduledTasks cmdlets serialize CIM data cannot go unnoticed.
const prepareTaskWatch = `
$ErrorActionPreference = 'Stop'
. (Join-Path $env:SB_WATCH_DIR 'task-watch.ps1')
$name = $env:SB_TEST_TASK_NAME
$service = New-Object -ComObject 'Schedule.Service'
$service.Connect()
$folder = $service.GetFolder('\')
$before = $folder.GetTask($name).Definition
Disable-ScheduledTask -TaskName $name -TaskPath '\' | Out-Null
Set-ScheduledTask -TaskName $name -TaskPath '\' -Trigger (New-ScheduledTaskTrigger -AtStartup) | Out-Null
Set-StreamBridgeTaskRecovery -TaskName $name
$task = $folder.GetTask($name)
$def = $task.Definition
if ($task.Enabled -or $task.GetInstances(0).Count -ne 0 -or $def.Principal.UserId -cne $before.Principal.UserId -or
    $def.Actions.Count -ne 1 -or $def.Actions.Item(1).Path -cne $before.Actions.Item(1).Path -or
    $def.Actions.Item(1).Arguments -cne $before.Actions.Item(1).Arguments -or
    $def.Actions.Item(1).WorkingDirectory -cne $before.Actions.Item(1).WorkingDirectory -or
    !$def.Settings.AllowDemandStart -or $def.Settings.MultipleInstances -ne 2 -or
    $def.Settings.ExecutionTimeLimit -ne 'PT0S' -or !$def.Settings.StartWhenAvailable -or
    $def.Settings.RestartCount -ne 3 -or $def.Settings.RestartInterval -ne 'PT1M' -or
    $def.Triggers.Count -ne 1 -or $def.Triggers.Item(1).Delay -ne 'PT30S') {
    throw 'Watch policy or task identity was not preserved.'
}
`

const taskWatchLauncher = `
param([string]$Executable, [string]$Diagnostics)
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'task-watch.ps1')
$exe = Join-Path $PSScriptRoot $Executable
exit (Invoke-StreamBridgeTask -GatewayPath $exe -GatewayArguments @('run', '--diagnostics-file', $Diagnostics))
`

func TestWindowsTaskWatch(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_TEST_SCHEDULED_TASK") != "1" {
		t.Skip("set STREAMBRIDGE_TEST_SCHEDULED_TASK=1 on an elevated Windows test host")
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Fatal("temporary scheduled task test requires an elevated test process")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	dir := t.TempDir()
	id := "StreamBridge-WatchTest-" + rand.Text()
	exe := filepath.Join(dir, id+".exe")
	diagnostics := filepath.Join(dir, "gateway diagnostics.json")
	if err := copyTaskFixture(exe); err != nil {
		t.Fatal(err)
	}
	watch, err := os.ReadFile(filepath.Join("..", "..", "deploy", "windows", "task-watch.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "task-watch.ps1"), watch, 0600); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(dir, "start supervised.ps1")
	if err := os.WriteFile(launcher, []byte(taskWatchLauncher), 0600); err != nil {
		t.Fatal(err)
	}
	service, err := openScheduledTask(`\` + id)
	if err != nil {
		t.Fatal(err)
	}
	task := service.(*scheduledTask)
	controller := task.controller.(windowsTaskController)
	t.Cleanup(func() {
		if err := setWindowsTaskFixture(context.Background(), controller.powershell, id, "", "", nil); err != nil {
			t.Errorf("clean up watched test task: %v", err)
		}
	})
	args := []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", launcher, filepath.Base(exe), diagnostics}
	if err := setWindowsTaskFixture(ctx, controller.powershell, id, controller.powershell, dir, args); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, controller.powershell, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", prepareTaskWatch)
	cmd.Env = append(os.Environ(), "SB_TEST_TASK_NAME="+id, "SB_WATCH_DIR="+dir)
	cmd.WaitDelay = time.Second
	if output, err := cmd.CombinedOutput(); err != nil || len(output) != 0 {
		t.Fatalf("configure test task recovery: %v, %s", err, output)
	}
	baseline, err := controller.query(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := controller.change(ctx, "start", baseline.Revision); err != nil {
		t.Fatal(err)
	}
	guard := ServiceCheck{DiagnosticsFile: diagnostics, Window: 3 * time.Second, Timeout: 20 * time.Second,
		RequireVideo: true, exe: exe, service: task}
	waitForTaskFixture(t, ctx, &guard)
	if err := task.stop(ctx); err != nil {
		t.Fatal(err)
	}
	stopped, err := controller.query(ctx)
	if err != nil || stopped.Enabled || stopped.Revision != baseline.Revision || len(stopped.Engines) != 0 {
		t.Fatalf("supervised task did not stop or settings changed: %v", err)
	}
	if err := os.Remove(diagnostics); err != nil {
		t.Fatalf("diagnostics still open after task stop: %v", err)
	}
	if err := task.start(ctx); err != nil {
		t.Fatal(err)
	}
	waitForTaskFixture(t, ctx, &guard)
	if err := task.stop(ctx); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(exe + ".watch.log")
	if err != nil || strings.Count(string(log), " started 0") != 2 || strings.Contains(string(log), " launch_error ") {
		t.Fatalf("watcher did not launch once per task run: %v", err)
	}
}
