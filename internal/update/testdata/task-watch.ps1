$ErrorActionPreference = 'Stop'
. $env:SB_WATCH_LIBRARY

function Assert-WatchTest([bool]$Condition, [string]$Description) {
    if (!$Condition) { throw $Description }
}

Assert-WatchTest ((Get-StreamBridgeWebProbe @('run','--watch','--web','--web-login-file','fixed path')).AbsoluteUri -ceq `
    'http://127.0.0.1:8080/favicon.ico') 'Loopback default and argument with spaces'
Assert-WatchTest ((Get-StreamBridgeWebProbe @('run','-web=T','--web-listen=0.0.0.0','--web-port=18080', `
    '--web-cert-file=cert','--web-key-file=key','--web-code-file=temporary')).AbsoluteUri -ceq `
    'https://127.0.0.1:18080/favicon.ico') 'Wildcard listener probed on loopback over HTTPS'

$invalid = @(
    ,@('run','--web','--web=false','--web-login-file=x')
    ,@('run','--web=trUe','--web-login-file=x')
    ,@('run','--web','false','--web-login-file=x')
    ,@('run','--web-login-file=x')
    ,@('run','--web','--web-login-file=x','--web-code-file=y')
    ,@('run','--web','--web-login-file','')
    ,@('run','--web','--web-login-file=x','--web-listen=192.0.2.5')
    ,@('run','--web','--web-login-file=x','--web-port=0')
    ,@('run','--web','--web-login-file=x','--web-port=65536')
    ,@('run','--web','--web-login-file=x','--web-cert-file=cert')
    ,@('run','--web','--web-login-file=x','--web-cert-file')
)
foreach ($argsToReject in $invalid) {
    $rejected = $false
    try { $null = Get-StreamBridgeWebProbe $argsToReject } catch { $rejected = $true }
    Assert-WatchTest $rejected 'Invalid watcher startup arguments were accepted'
}

# On Windows check the real owner of the Go test server. Only Unix needs
# a stand-in for the Windows TCP table.
if ([Environment]::OSVersion.Platform -eq 'Win32NT') {
    Initialize-StreamBridgeTaskJob
} else {
    Add-Type @'
namespace StreamBridge {
    public static class TaskJob {
        public static int Owner;
        public static bool OwnsPort(int pid, int port) { return pid == Owner; }
    }
}
'@
    [StreamBridge.TaskJob]::Owner = [int]$env:SB_WATCH_LISTENER
}
$owned = [int]$env:SB_WATCH_LISTENER
$http = [Uri]($env:SB_WATCH_HTTP + '/favicon.ico')
$tls = [Uri]($env:SB_WATCH_TLS + '/favicon.ico')
[Net.WebRequest]::DefaultWebProxy = [Net.WebProxy]::new('http://127.0.0.1:1')
Assert-WatchTest (!(Test-StreamBridgeWeb $http ($owned + 1))) 'Listener belonging to a different process accepted'
Assert-WatchTest (!(Test-StreamBridgeWeb ([Uri]($env:SB_WATCH_HTTP + '/favicon.ico?unexpected')) $owned)) 'Off-probe path accepted'
Assert-WatchTest (!(Test-StreamBridgeWeb ([Uri]'http://192.0.2.5:8080/favicon.ico') $owned)) 'Remote host accepted'
Assert-WatchTest (!(Test-StreamBridgeWeb $tls $owned)) 'Untrusted HTTPS certificate accepted'
Assert-WatchTest (Test-StreamBridgeWeb $http $owned) 'Healthy local Web responder failed'
Assert-WatchTest (!(Test-StreamBridgeWeb $http $owned)) 'Missing product header accepted'
Assert-WatchTest (!(Test-StreamBridgeWeb $http $owned)) 'Redirect followed'
Assert-WatchTest (!(Test-StreamBridgeWeb $http $owned)) 'Authentication failure accepted'
Assert-WatchTest (Test-StreamBridgeWeb $http $owned) 'Healthy local Web responder failed on recovery'

$log = Join-Path $env:SB_WATCH_DIR 'watch.log'
$update = Join-Path $env:SB_WATCH_DIR 'upgrade'
function Start-WatchTestWorker([string]$Result) {
    $env:SB_WATCH_RESULT = $Result
    $start = [Diagnostics.ProcessStartInfo]::new($env:SB_WATCH_CHILD, '-test.run=^TestTaskWatchChild$')
    $start.UseShellExecute = $false
    $start.RedirectStandardOutput = $true
    return [Diagnostics.Process]::Start($start)
}

$child = Start-WatchTestWorker 'wait'
try {
    $script:sequence = [Collections.Generic.Queue[bool]]::new()
    foreach ($value in @($false,$false,$true,$false,$false,$false)) { $script:sequence.Enqueue($value) }
    $script:at = [Collections.Generic.List[long]]::new()
    $clock = [Diagnostics.Stopwatch]::StartNew()
    function Test-StreamBridgeWeb {
        $script:at.Add($clock.ElapsedMilliseconds)
        return $script:sequence.Dequeue()
    }
    $exitCode = Wait-StreamBridgeTask $child $http $update $log 200 20 3
    Assert-WatchTest ($exitCode -eq 74 -and $child.HasExited -and $script:at.Count -eq 6) 'Recovery must require consecutive failures'
    # Windows scheduler ticks can round each wait down by nearly 16 ms.
    Assert-WatchTest ($script:at[0] -ge 180 -and $script:at[5] - $script:at[0] -ge 50) 'Startup grace or check interval ignored'
} finally {
    if (!$child.HasExited) { $child.Kill(); $child.WaitForExit() }
    $child.Dispose()
}

foreach ($result in @('0','19')) {
    $child = Start-WatchTestWorker $result
    try {
        Assert-WatchTest ((Wait-StreamBridgeTask $child $null $update $log) -eq [int]$result) 'Gateway exit status did not propagate'
    } finally { $child.Dispose() }
}

$null = [IO.Directory]::CreateDirectory($update)
function Test-StreamBridgeWeb { throw 'Must not probe during update' }
$child = Start-WatchTestWorker '17'
try {
    Assert-WatchTest ((Wait-StreamBridgeTask $child $http $update $log 0 10 1) -eq 0) 'Active update provoked Task Scheduler retry'
} finally {
    if (!$child.HasExited) { $child.Kill(); $child.WaitForExit() }
    $child.Dispose()
}
$lines = [IO.File]::ReadAllLines($log)
Assert-WatchTest (($lines -replace '^[^ ]+ ', '') -join ',' -ceq 'web_recovered 2,web_timeout 3,exit 0,failed 19,upgrade 17') 'Watch reasons must be ordered fixed categories and numeric codes'
[IO.File]::WriteAllBytes($log, [byte[]]::new(65530))
Write-StreamBridgeTaskReason $log started
Assert-WatchTest (([IO.FileInfo]::new($log)).Length -lt 100) 'Watch log failed to wrap within its cap'
