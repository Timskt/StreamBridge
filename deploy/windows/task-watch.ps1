# Dot-source from a dedicated Windows PowerShell -File task, then exit with
# Invoke-StreamBridgeTask's return value. Task Scheduler owns all retries.

function Set-StreamBridgeTaskRecovery {
    [CmdletBinding(SupportsShouldProcess = $true)]
    param(
        [Parameter(Mandatory)][string]$TaskName,
        [string]$TaskPath = '\'
    )
    $ErrorActionPreference = 'Stop'
    if ($TaskName.IndexOfAny([char[]]'*?[]\') -ge 0 -or $TaskPath.IndexOfAny([char[]]'*?[]') -ge 0 -or
        !$TaskPath.StartsWith('\') -or !$TaskPath.EndsWith('\')) {
        throw 'Specify one scheduled task without wildcards.'
    }
    $matchesByName = @(Get-ScheduledTask -TaskName $TaskName -TaskPath $TaskPath)
    if ($matchesByName.Count -ne 1 -or $matchesByName[0].TaskName -ne $TaskName -or $matchesByName[0].TaskPath -ne $TaskPath) {
        throw 'Expected a unique scheduled task at the supplied path.'
    }
    $task = $matchesByName[0]
    $service = New-Object -ComObject 'Schedule.Service'
    $service.Connect()
    $folder = $service.GetFolder($TaskPath.Substring(0, [Math]::Max(1, $TaskPath.Length - 1)))
    $registered = $folder.GetTask($TaskName)
    if ($task.State -ne 'Disabled' -or $task.Settings.Enabled -or $task.Actions.Count -ne 1 -or
        $registered.Enabled -or $registered.GetInstances(0).Count -ne 0 -or
        $task.Actions[0].Execute -notin @('powershell.exe', (Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe')) -or
        $task.Actions[0].Arguments -notmatch '(?i)^\s*(?:(?:-NoProfile|-NoPro|-NoP|-NoLogo|-NonInteractive|-ExecutionPolicy\s+\w+|-WindowStyle\s+\w+)\s+)*-File\s+') {
        throw 'Disable and stop the existing single-action Windows PowerShell -File task first.'
    }
    $triggers = $task.Triggers
    $boot = @($triggers | Where-Object { $_.CimClass.CimClassName -eq 'MSFT_TaskBootTrigger' -and $_.Enabled })
    if ($boot.Count -ne 1) { throw 'Expected one enabled at-startup trigger.' }
    if (!$PSCmdlet.ShouldProcess($task.TaskPath + $task.TaskName, 'Configure bounded task recovery')) { return }
    $boot[0].Delay = 'PT30S'
    $settings = $task.Settings
    $settings.AllowDemandStart = $true
    $settings.ExecutionTimeLimit = 'PT0S'
    $settings.MultipleInstances = 2 # TASK_INSTANCES_IGNORE_NEW
    $settings.RestartInterval = 'PT1M'
    $settings.RestartCount = 3
    $settings.StartWhenAvailable = $true
    $settings.Enabled = $false
    Set-ScheduledTask -TaskName $TaskName -TaskPath $TaskPath -Settings $settings -Trigger $triggers | Out-Null
}

function Initialize-StreamBridgeTaskJob {
    # Join the launcher to a nested, non-inheritable kill-on-close job BEFORE
    # starting the gateway. This avoids a race between Start and assignment.
    # Only this dedicated -File host owns the handle; the OS closes it on exit.
    if ('StreamBridge.TaskJob' -as [type]) { throw 'A dedicated task host is required.' }
    Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
namespace StreamBridge {
    public static class TaskJob {
        [StructLayout(LayoutKind.Sequential)]
        struct Limits {
            public long ProcessTime, JobTime;
            public uint Flags;
            public UIntPtr MinWorkingSet, MaxWorkingSet;
            public uint ActiveProcesses;
            public UIntPtr Affinity;
            public uint Priority, Scheduling;
            public ulong ReadOps, WriteOps, OtherOps, ReadBytes, WriteBytes, OtherBytes;
            public UIntPtr ProcessMemory, JobMemory, PeakProcess, PeakJob;
        }
        [DllImport("kernel32.dll")] static extern IntPtr CreateJobObject(IntPtr security, string name);
        [DllImport("kernel32.dll")] static extern bool SetInformationJobObject(IntPtr job, int kind, ref Limits limits, int size);
        [DllImport("kernel32.dll")] static extern bool AssignProcessToJobObject(IntPtr job, IntPtr process);
        [DllImport("kernel32.dll")] static extern bool CloseHandle(IntPtr handle);
        [DllImport("iphlpapi.dll")] static extern uint GetExtendedTcpTable(IntPtr table, ref int size, bool sort, int family, int kind, int reserved);

        public static void Attach() {
            IntPtr job = CreateJobObject(IntPtr.Zero, null);
            if (job == IntPtr.Zero) throw new InvalidOperationException();
            var limits = new Limits { Flags = 0x2000 }; // JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
            if (!SetInformationJobObject(job, 9, ref limits, Marshal.SizeOf(limits)) ||
                !AssignProcessToJobObject(job, new IntPtr(-1))) {
                CloseHandle(job);
                throw new InvalidOperationException();
            }
        }

        // IPv4 TCP_TABLE_OWNER_PID_LISTENER. A different instance on the same
        // port must not make a stuck gateway appear healthy.
        public static bool OwnsPort(int pid, int port) {
            int size = 0;
            GetExtendedTcpTable(IntPtr.Zero, ref size, false, 2, 3, 0);
            if (size < 4 || size > 1024 * 1024) return false;
            IntPtr table = Marshal.AllocHGlobal(size);
            try {
                if (GetExtendedTcpTable(table, ref size, false, 2, 3, 0) != 0) return false;
                int count = Marshal.ReadInt32(table);
                const int rowSize = 24; // MIB_TCPROW_OWNER_PID
                if (count > (size - 4) / rowSize) return false;
                for (int index = 0; index < count; index++) {
                    int row = 4 + index * rowSize;
                    int address = Marshal.ReadInt32(table, row + 4);
                    if (address != 0 && address != 0x0100007f) continue;
                    int localPort = (Marshal.ReadByte(table, row + 8) << 8) | Marshal.ReadByte(table, row + 9);
                    if (localPort == port && Marshal.ReadInt32(table, row + 20) == pid) return true;
                }
                return false;
            } finally { Marshal.FreeHGlobal(table); }
        }
    }
}
'@
    [StreamBridge.TaskJob]::Attach()
}

function Get-StreamBridgeWebProbe {
    param([string[]]$GatewayArguments)
    if ($GatewayArguments[0] -cne 'run') { throw 'Expected run arguments.' }
    $enabled = $false
    $hostIP = '127.0.0.1'
    $port = '8080'
    $cert = $keyFile = $login = $code = $false
    for ($i = 1; $i -lt $GatewayArguments.Length; $i++) {
        $pair = $GatewayArguments[$i] -split '=', 2
        if ($pair[0] -cnotmatch '^--?[a-z][a-z-]*$') { throw 'Invalid run argument.' }
        $key = $pair[0].TrimStart('-')
        if ($key -cin @('web','watch')) {
            if ($pair.Count -eq 2 -and $pair[1] -cnotin @('true','True','TRUE','1','t','T','false','False','FALSE','0','f','F')) {
                throw 'Invalid boolean flag.'
            }
            if ($key -ceq 'web') { $enabled = $pair.Count -eq 1 -or $pair[1] -in @('true', '1', 't') }
            continue
        }
        if ($pair.Count -eq 2) { $value = $pair[1] } else { $value = $GatewayArguments[++$i] }
        if ($null -eq $value) { throw 'Missing flag value.' }
        switch -CaseSensitive ($key) {
            'web-listen' { $hostIP = $value }
            'web-port' { $port = $value }
            'web-cert-file' { $cert = !!$value }
            'web-key-file' { $keyFile = !!$value }
            'web-login-file' { $login = !!$value }
            'web-code-file' { $code = !!$value }
        }
    }
    if (!$enabled -or $login -eq $code -or $keyFile -ne $cert -or $hostIP -notin @('127.0.0.1', '0.0.0.0') -or
        $port -notmatch '^[1-9][0-9]{0,4}$' -or [int]$port -gt 65535) {
        throw 'Web checks require a fixed port, loopback access, one private login or code file, and a complete TLS pair if enabled.'
    }
    $scheme = if ($cert) { 'https' } else { 'http' }
    # The editor answers this path without initializing or compressing the SPA.
    return [Uri]('{0}://127.0.0.1:{1}/favicon.ico' -f $scheme, $port)
}

function Test-StreamBridgeWeb {
    param([Uri]$Probe, [int]$ProcessId)
    if ($Probe.Host -ne '127.0.0.1' -or $Probe.Scheme -notin @('http','https') -or $Probe.UserInfo -or
        $Probe.PathAndQuery -cne '/favicon.ico' -or $Probe.Fragment) { return $false }
    $response = $null
    try {
        if (![StreamBridge.TaskJob]::OwnsPort($ProcessId, $Probe.Port)) { return $false }
        $request = [Net.HttpWebRequest]::CreateHttp($Probe)
        $request.Method = 'HEAD'
        $request.Host = '127.0.0.1:' + $Probe.Port
        $request.Proxy = $null
        $request.AllowAutoRedirect = $false
        $request.UseDefaultCredentials = $false
        $request.KeepAlive = $false
        $request.Timeout = 2000
        $request.ReadWriteTimeout = 2000
        $request.MaximumResponseHeadersLength = 16
        $response = $request.GetResponse()
        return [int]$response.StatusCode -eq 204 -and
            $response.Headers['X-Content-Type-Options'] -eq 'nosniff' -and
            $response.Headers['Cross-Origin-Resource-Policy'] -eq 'same-origin' -and
            $response.Headers['Cache-Control'] -eq 'no-store'
    } catch [Net.WebException] {
        $response = $_.Exception.Response
        return $false
    } catch { return $false }
    finally { if ($response) { $response.Dispose() } }
}

function Write-StreamBridgeTaskReason {
    param([string]$Path, [ValidateSet('started','exit','failed','web_timeout','web_recovered','upgrade','launch_error')][string]$Reason, [int]$Code = 0)
    # A fixed, non-sensitive vocabulary. Never stringify a command, exception,
    # path, request, response, credential or environment value into the file.
    $line = '{0:yyyy-MM-ddTHH:mm:ssZ} {1} {2}' -f [DateTime]::UtcNow, $Reason, $Code
    $file = $null
    try {
        if ([IO.File]::Exists($Path) -and ([IO.File]::GetAttributes($Path) -band [IO.FileAttributes]::ReparsePoint)) { return }
        $file = [IO.File]::Open($Path, 'OpenOrCreate', 'ReadWrite', 'Read')
        if ($file.Length -gt 65536) { return }
        $bytes = [Text.Encoding]::ASCII.GetBytes($line + [Environment]::NewLine)
        if ($file.Length + $bytes.Length -gt 65536) { $file.SetLength(0) }
        $file.Position = $file.Length
        $file.Write($bytes, 0, $bytes.Length)
    } catch { return }
    finally { if ($file) { $file.Dispose() } }
}

function Wait-StreamBridgeTask {
    param(
        [Diagnostics.Process]$Process, [Uri]$Probe, [string]$UpdateDirectory, [string]$ReasonLog,
        [int]$GraceMilliseconds = 30000, [int]$IntervalMilliseconds = 10000, [int]$FailureThreshold = 3
    )
    if (!$Probe) {
        $Process.WaitForExit()
    } else {
        $failures = 0
        $delay = $GraceMilliseconds
        while (!$Process.WaitForExit($delay)) {
            $delay = $IntervalMilliseconds
            if ([IO.Directory]::Exists($UpdateDirectory)) {
                $failures = 0
                continue
            }
            if (Test-StreamBridgeWeb $Probe $Process.Id) {
                if ($failures) { Write-StreamBridgeTaskReason $ReasonLog web_recovered $failures }
                $failures = 0
                continue
            }
            $failures++
            if ($failures -lt $FailureThreshold -or $Process.HasExited -or [IO.Directory]::Exists($UpdateDirectory)) { continue }
            Write-StreamBridgeTaskReason $ReasonLog web_timeout $failures
            try { $Process.Kill() } catch {
                if ($Process.HasExited) { break }
                throw
            }
            $null = $Process.WaitForExit(5000)
            if ([IO.Directory]::Exists($UpdateDirectory)) { return 0 }
            return 74
        }
    }
    if ($Process.ExitCode -eq 0) {
        Write-StreamBridgeTaskReason $ReasonLog exit
        return 0
    }
    if ([IO.Directory]::Exists($UpdateDirectory)) {
        Write-StreamBridgeTaskReason $ReasonLog upgrade $Process.ExitCode
        return 0
    }
    Write-StreamBridgeTaskReason $ReasonLog failed $Process.ExitCode
    return $Process.ExitCode
}

function Invoke-StreamBridgeTask {
    [CmdletBinding()]
    param(
        [Parameter(Mandatory)][string]$GatewayPath,
        [Parameter(Mandatory)][string[]]$GatewayArguments,
        [switch]$CheckWeb
    )
    $ErrorActionPreference = 'Stop'
    $process = $reasonLog = $null
    try {
        if ($GatewayPath -notmatch '^[A-Za-z]:\\.+\.exe$' -or $GatewayArguments[0] -cne 'run') { return 70 }
        $exe = (Resolve-Path -LiteralPath $GatewayPath).ProviderPath
        $reasonLog = $exe + '.watch.log'
        $probe = $null
        if ($CheckWeb) { $probe = Get-StreamBridgeWebProbe $GatewayArguments }
        $quoted = foreach ($arg in $GatewayArguments) {
            if ($arg -match '["\r\n\x00]') { throw 'Invalid launch argument.' }
            '"' + ($arg -replace '(\\+)$', '$1$1') + '"'
        }
        Initialize-StreamBridgeTaskJob
        $start = [Diagnostics.ProcessStartInfo]::new()
        $start.FileName = $exe
        $start.Arguments = $quoted -join ' '
        $start.WorkingDirectory = (Get-Location).ProviderPath
        $start.UseShellExecute = $false
        $start.CreateNoWindow = $true
        $process = [Diagnostics.Process]::Start($start)
        Write-StreamBridgeTaskReason $reasonLog started
        return Wait-StreamBridgeTask $process $probe ($exe + '.update') $reasonLog
    } catch {
        if (!$reasonLog) { return 70 }
        Write-StreamBridgeTaskReason $reasonLog launch_error
        if ([IO.Directory]::Exists($exe + '.update')) { return 0 }
        return 70
    } finally {
        if ($process) { $process.Dispose() }
    }
}
