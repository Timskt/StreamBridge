param(
    [Parameter(Mandatory = $true)]
    [string]$GatewayPath,
    [Parameter(Mandatory = $true)]
    [string]$ConfigPath,
    [string]$ServiceName = "StreamBridge",
    [switch]$WatchConfig,
    [string]$DiagnosticsPath,
    [ValidateRange(1, 3600)]
    [int]$StallSeconds = 5
)

$ErrorActionPreference = "Stop"

$gateway = (Resolve-Path -LiteralPath $GatewayPath).Path
$config = (Resolve-Path -LiteralPath $ConfigPath).Path
$binaryPath = '"{0}" run --config "{1}"' -f $gateway, $config
if ($WatchConfig) {
    $binaryPath += ' --watch'
}
if ($DiagnosticsPath) {
    $history = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($DiagnosticsPath)
    if ($history.Contains('"') -or $history.EndsWith('\') -or $history -eq $config -or $history -eq $gateway) {
        throw "Choose a separate diagnostics file."
    }
    $binaryPath += ' --diagnostics-file "{0}" --stall-seconds {1}' -f $history, $StallSeconds
}

$existing = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
if ($existing) {
    throw "Service $ServiceName already exists. Remove it before reinstalling."
}

New-Service -Name $ServiceName `
    -BinaryPathName $binaryPath `
    -DisplayName "StreamBridge ($ServiceName)" `
    -Description "StreamBridge relays RTSP sources to GB28181 SIP platforms." `
    -StartupType Automatic | Out-Null

Write-Host "Created service $ServiceName. If your config references environment variables, supply them to the service before starting it."
Write-Host "Start it with: Start-Service $ServiceName"
