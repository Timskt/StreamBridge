package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// This script is constant. Values supplied by the caller are read as data.
// The task definition and the registered settings are kept by Task Scheduler.
const taskCommand = `
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)
$service = New-Object -ComObject 'Schedule.Service'
$service.Connect()
$path = $env:STREAMBRIDGE_UPDATE_TASK
$separator = $path.LastIndexOf([char]92)
$folder = $service.GetFolder($path.Substring(0, [Math]::Max(1, $separator)))
$task = $folder.GetTask($path.Substring($separator + 1))
$definition = $task.Definition
if ($definition.Actions.Count -ne 1 -or $definition.Actions.Item(1).Type -ne 0 -or $definition.Settings.MultipleInstances -ne 2 -or -not $definition.Settings.AllowDemandStart) { exit 3 }
$action = $definition.Actions.Item(1)
$hash = [Security.Cryptography.SHA256]::Create()
try {
    # Enabled is the sole field the update temporarily changes.
    $definition.Settings.Enabled = $true
    $revision = [Convert]::ToBase64String($hash.ComputeHash([Text.Encoding]::UTF8.GetBytes($definition.XmlText)))
} finally { $hash.Dispose() }
$operation = $env:STREAMBRIDGE_UPDATE_OPERATION
if ($operation -ne 'query' -and $revision -cne $env:STREAMBRIDGE_UPDATE_REVISION) { exit 4 }
switch ($operation) {
    'query' {
        $instances = $task.GetInstances(0)
        $engines = @()
        for ($i = 1; $i -le $instances.Count; $i++) {
            if ($instances.Count -gt 1) { exit 3 }
            $engines += [uint32]$instances.Item($i).EnginePID
        }
        [pscustomobject]@{Enabled = [bool]$task.Enabled; State = [int]$task.State; Engines = $engines; Action = [string]$action.Path; Arguments = [string]$action.Arguments; Directory = [string]$action.WorkingDirectory; Revision = $revision} | ConvertTo-Json -Compress
    }
    'pause' {
        if (-not $task.Enabled) { exit 5 }
        $task.Enabled = $false
    }
    'stop' {
        if ($task.Enabled) { exit 5 }
        if ($task.GetInstances(0).Count -gt 0) { $task.Stop(0) }
    }
    'resume' { $task.Enabled = $true }
    'start' {
        $task.Enabled = $true
        if ($task.State -ne 2 -and $task.GetInstances(0).Count -eq 0) { $null = $task.Run($null) }
    }
    default { exit 6 }
}
`

type windowsTaskController struct {
	name       string
	powershell string
}

func openScheduledTask(name string) (managedService, error) {
	root, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	powershell := filepath.Join(root, "WindowsPowerShell", "v1.0", "powershell.exe")
	return &scheduledTask{controller: windowsTaskController{name: name, powershell: powershell}}, nil
}

func (c windowsTaskController) query(ctx context.Context) (taskSnapshot, error) {
	output, err := c.invoke(ctx, "query", "")
	if err != nil {
		return taskSnapshot{}, err
	}
	var s taskSnapshot
	if err := json.Unmarshal(output, &s); err != nil || s.Revision == "" || len(s.Engines) > 1 {
		return taskSnapshot{}, errors.New("cannot verify the scheduled task definition or running instances")
	}
	return s, nil
}

func (c windowsTaskController) change(ctx context.Context, operation, revision string) error {
	_, err := c.invoke(ctx, operation, revision)
	return err
}

func (c windowsTaskController) invoke(parent context.Context, operation, revision string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.powershell, "-NoProfile", "-NonInteractive", "-Command", taskCommand)
	cmd.Env = append(os.Environ(), "STREAMBRIDGE_UPDATE_TASK="+c.name,
		"STREAMBRIDGE_UPDATE_OPERATION="+operation, "STREAMBRIDGE_UPDATE_REVISION="+revision)
	cmd.WaitDelay = time.Second
	var output boundedTaskOutput
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			switch exit.ExitCode() {
			case 3:
				return nil, errors.New("scheduled task needs one executable action, IgnoreNew, and on-demand start")
			case 4:
				return nil, errors.New("scheduled task definition changed during upgrade")
			case 5:
				return nil, errors.New("scheduled task was enabled or disabled by another operator")
			}
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if operation == "pause" && cmd.Process != nil {
			err = errors.Join(errTaskPauseUncertain, err)
		}
		return nil, fmt.Errorf("scheduled task %s failed: %w", operation, err)
	}
	return output.buffer.Bytes(), nil
}

func (c windowsTaskController) checkGateway(ctx context.Context, s taskSnapshot, exe, diagnostics string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	processes, err := taskProcessSnapshot()
	if err != nil {
		return err
	}
	var matches int
	for _, process := range processes {
		if process.pid == uint32(os.Getpid()) || !strings.EqualFold(process.name, filepath.Base(exe)) {
			continue
		}
		image, args, err := taskProcessDetails(process.pid, exe)
		if err != nil {
			return err
		}
		if !samePath(exe, image) || args == nil || args[1] != "run" {
			continue
		}
		matches++
		if err := checkCommand(exe, diagnostics, args); err != nil {
			return err
		}
		if err := c.checkOwner(s, processes, process, exe, diagnostics, args); err != nil {
			return err
		}
	}
	if matches != 1 {
		return errors.New("expected one StreamBridge run process for the scheduled task")
	}
	return ctx.Err()
}

func (c windowsTaskController) checkOwner(s taskSnapshot, processes map[uint32]taskProcess, child taskProcess, exe, diagnostics string, args []string) error {
	engine := s.Engines[0]
	if samePath(exe, s.Action) {
		declared, err := windows.DecomposeCommandLine(windows.ComposeCommandLine([]string{s.Action}) + " " + s.Arguments)
		if err != nil {
			return errors.New("cannot verify scheduled task command")
		}
		if err := checkCommand(exe, diagnostics, declared); err != nil {
			return err
		}
		if (child.pid != engine && child.parent != engine) || !slices.Equal(args[1:], declared[1:]) {
			return errors.New("gateway process does not match the scheduled task action")
		}
		return verifyTaskParent(engine, child.pid)
	}
	if !isShellAction(s.Action, c.powershell) {
		return errors.New("scheduled task must execute StreamBridge or a local Windows PowerShell launcher")
	}
	launcher, ok := processes[child.parent]
	if !ok || launcher.pid != engine && launcher.parent != engine {
		return errors.New("gateway is not a child of the scheduled task launcher")
	}
	image, actual, err := taskProcessDetails(launcher.pid, c.powershell)
	if err != nil || !samePath(c.powershell, image) || actual == nil {
		return errors.New("cannot verify the scheduled task PowerShell process")
	}
	declared, err := windows.DecomposeCommandLine("powershell.exe " + s.Arguments)
	if err != nil || !slices.Equal(actual[1:], declared[1:]) {
		return errors.New("running PowerShell arguments differ from the scheduled task action")
	}
	if err := verifyTaskParent(engine, launcher.pid); err != nil {
		return err
	}
	if err := verifyTaskParent(launcher.pid, child.pid); err != nil {
		return err
	}
	return verifyLocalLauncher(s.Directory, declared[1:])
}

// Checking creation times rejects a parent PID that was reused after its
// original process exited.
func verifyTaskParent(parent, child uint32) error {
	if parent == child {
		return nil
	}
	parentTime, pErr := taskProcessCreation(parent)
	childTime, cErr := taskProcessCreation(child)
	if pErr != nil || cErr != nil || parentTime > childTime {
		return errors.New("cannot verify scheduled task process ancestry")
	}
	return nil
}

func taskProcessCreation(pid uint32) (int64, error) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(handle)
	var create, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &create, &exit, &kernel, &user); err != nil {
		return 0, err
	}
	return create.Nanoseconds(), nil
}

func isShellAction(action, powershell string) bool {
	return strings.EqualFold(action, "powershell.exe") || samePath(powershell, action)
}

// A registered PowerShell action must be -File with a resolved, local script.
// Reject inline commands and unverified paths. Honor a task working directory
// for a relative script path, matching Task Scheduler's launch behavior.
func verifyLocalLauncher(directory string, args []string) error {
	for i := 0; i < len(args); i++ {
		switch strings.ToLower(args[i]) {
		case "-noprofile", "-noninteractive", "-nologo", "-nopro", "-nop":
			continue
		case "-executionpolicy", "-windowstyle":
			i++
			continue
		case "-file":
			if i+1 < len(args) && strings.EqualFold(filepath.Ext(args[i+1]), ".ps1") {
				path := canonicalWindowsPath(args[i+1])
				if filepath.IsLocal(path) && filepath.IsAbs(directory) {
					path = filepath.Join(directory, path)
				}
				if localTaskScript(path) {
					return nil
				}
			}
		}
		break
	}
	return errors.New("scheduled task PowerShell action needs -File with a regular local .ps1 launcher")
}

func localTaskScript(path string) bool {
	if !localTaskDrive(path) {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	// Parent junctions can redirect an apparently local path.
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && localTaskDrive(canonicalWindowsPath(resolved))
}

func localTaskDrive(path string) bool {
	volume := filepath.VolumeName(path)
	if !filepath.IsAbs(path) || len(volume) != 2 || volume[1] != ':' {
		return false
	}
	root, err := windows.UTF16PtrFromString(volume + string(os.PathSeparator))
	if err != nil {
		return false
	}
	switch windows.GetDriveType(root) {
	case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE, windows.DRIVE_CDROM, windows.DRIVE_RAMDISK:
		return true
	default:
		return false
	}
}

func (c windowsTaskController) gatewayStopped(ctx context.Context, exe string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	processes, err := taskProcessSnapshot()
	if err != nil {
		return false, err
	}
	for _, process := range processes {
		if process.pid == uint32(os.Getpid()) || !strings.EqualFold(process.name, filepath.Base(exe)) {
			continue
		}
		image, _, err := taskProcessDetails(process.pid, "")
		if err != nil || samePath(exe, image) {
			return false, err
		}
	}
	return true, nil
}

type taskProcess struct {
	pid, parent uint32
	name        string
}

func taskProcessSnapshot() (map[uint32]taskProcess, error) {
	handle, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("inspect processes for scheduled task: %w", err)
	}
	defer windows.CloseHandle(handle)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	processes := make(map[uint32]taskProcess)
	for err = windows.Process32First(handle, &entry); err == nil; err = windows.Process32Next(handle, &entry) {
		processes[entry.ProcessID] = taskProcess{
			pid: entry.ProcessID, parent: entry.ParentProcessID, name: windows.UTF16ToString(entry.ExeFile[:]),
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, fmt.Errorf("inspect processes for scheduled task: %w", err)
	}
	return processes, nil
}

func taskProcessDetails(pid uint32, commandImage string) (string, []string, error) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return "", nil, nil // process exited since the snapshot
	}
	if err != nil {
		return "", nil, errors.New("cannot open scheduled task process")
	}
	defer windows.CloseHandle(handle)
	state, err := windows.WaitForSingleObject(handle, 0)
	if err != nil {
		return "", nil, errors.New("cannot inspect scheduled task process state")
	}
	if state == windows.WAIT_OBJECT_0 {
		return "", nil, nil
	}
	name := make([]uint16, 32768)
	size := uint32(len(name))
	if err := windows.QueryFullProcessImageName(handle, 0, &name[0], &size); err != nil {
		return "", nil, errors.New("cannot inspect scheduled task process image")
	}
	image := windows.UTF16ToString(name[:size])
	if commandImage == "" || !samePath(commandImage, image) {
		return image, nil, nil
	}
	// Windows fills an NTUnicodeString followed by bounded UTF-16 contents.
	data := make([]uint16, 32776)
	var length uint32
	base := unsafe.Pointer(&data[0])
	if err := windows.NtQueryInformationProcess(handle, windows.ProcessCommandLineInformation, base, uint32(len(data)*2), &length); err != nil {
		return "", nil, errors.New("cannot inspect scheduled task process command line")
	}
	header := (*windows.NTUnicodeString)(base)
	pointer := uintptr(unsafe.Pointer(header.Buffer))
	start := uintptr(base)
	end := start + uintptr(len(data)*2)
	if header.Length == 0 || header.Length%2 != 0 || pointer < start+unsafe.Sizeof(*header) || pointer > end || uintptr(header.Length) > end-pointer {
		return "", nil, errors.New("invalid scheduled task process command line")
	}
	args, err := windows.DecomposeCommandLine(windows.UTF16ToString(unsafe.Slice(header.Buffer, int(header.Length/2))))
	if err != nil || len(args) < 2 {
		return "", nil, errors.New("invalid scheduled task process arguments")
	}
	return image, args, nil
}
