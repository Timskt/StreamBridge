param(
    [Parameter(Mandatory = $true)]
    [string]$GatewayPath,
    [Parameter(Mandatory = $true)]
    [string]$ConfigPath,
    [string]$ServiceName = "StreamBridge",
    [switch]$WatchConfig,
    [string]$DiagnosticsPath,
    [string]$AssetsDirectory,
    [switch]$EnableWeb,
    [ValidateRange(1, 65535)]
    [int]$WebPort = 8080,
    [string]$WebListen = "127.0.0.1",
    [string]$WebCodeFile,
    [ValidateRange(1, 3600)]
    [int]$StallSeconds = 5
)

$ErrorActionPreference = "Stop"

$gateway = (Resolve-Path -LiteralPath $GatewayPath).Path
$config = (Resolve-Path -LiteralPath $ConfigPath).Path
$existing = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
if ($existing) {
    throw "Service $ServiceName already exists. Remove it before reinstalling."
}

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

if (-not $AssetsDirectory) {
    $AssetsDirectory = Join-Path (Join-Path $env:ProgramData 'StreamBridge') 'assets'
}
$assets = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($AssetsDirectory)
$assetDrive = [System.IO.Path]::GetPathRoot($assets)
if (-not $assetDrive -or $assetDrive -notmatch '^[A-Za-z]:\\$') {
    throw 'The assets directory must be on a local drive.'
}
if ($assets.Contains('"') -or $assets.EndsWith('\') -or $assets -eq $config -or $assets -eq $gateway) {
    throw 'Choose a separate local assets directory.'
}
if ($assets -ieq (Split-Path -Parent $config) -or $assets -ieq (Split-Path -Parent $gateway)) {
    throw 'Keep writable assets separate from the configuration and program directories.'
}
if (Test-Path -LiteralPath $assets) {
    $assetFolder = Get-Item -LiteralPath $assets -Force
    if (-not $assetFolder.PSIsContainer -or ($assetFolder.Attributes -band [System.IO.FileAttributes]::ReparsePoint)) {
        throw 'The assets directory must be a regular local directory.'
    }
} else {
    New-Item -ItemType Directory -Path $assets -Force | Out-Null
    $assetFolder = Get-Item -LiteralPath $assets -Force
}
$assetAcl = New-Object System.Security.AccessControl.DirectorySecurity
$assetAcl.SetSecurityDescriptorSddlForm('O:BAG:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)')
Set-Acl -LiteralPath $assets -AclObject $assetAcl

if ($EnableWeb -and -not $WebCodeFile) {
    if ($ServiceName -notmatch '^[a-zA-Z0-9_-]+$') {
        throw "Specify a private -WebCodeFile for this service name."
    }
    $WebCodeFile = Join-Path $env:ProgramData "StreamBridge\$ServiceName-web\session.web-code"
}
if (-not $EnableWeb -and $WebCodeFile) {
    throw "-WebCodeFile requires -EnableWeb."
}
if ($EnableWeb) {
    $codeFile = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($WebCodeFile)
    $codeDirectory = Split-Path -Parent $codeFile
    if ($codeFile.Contains('"') -or $codeFile.EndsWith('\') -or $codeFile -eq $config -or $codeFile -eq $gateway -or ($DiagnosticsPath -and $codeFile -eq $history)) {
        throw "Choose a separate editor code file path without quote characters."
    }
    if (Test-Path -LiteralPath $codeFile) {
        throw "The editor code file must not already exist. Choose a fresh path."
    }
    if (Test-Path -LiteralPath $codeDirectory) {
        $directoryItems = @(Get-ChildItem -LiteralPath $codeDirectory -Force)
        if ($directoryItems.Count -ne 0) {
            throw "Use a new, empty directory dedicated to the temporary editor code file."
        }
    } else {
        New-Item -ItemType Directory -Path $codeDirectory -Force | Out-Null
    }
    $folder = Get-Item -LiteralPath $codeDirectory -Force
    if (-not $folder.PSIsContainer -or ($folder.Attributes -band [System.IO.FileAttributes]::ReparsePoint)) {
        throw "Choose a regular local directory for the editor code."
    }
    # Locale-independent SIDs for LocalSystem and BUILTIN\Administrators.
    $acl = New-Object System.Security.AccessControl.DirectorySecurity
    $acl.SetSecurityDescriptorSddlForm('O:BAG:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)')
    Set-Acl -LiteralPath $codeDirectory -AclObject $acl
    $webIP = $null
    if (-not [System.Net.IPAddress]::TryParse($WebListen, [ref]$webIP) -or $webIP.AddressFamily -ne [System.Net.Sockets.AddressFamily]::InterNetwork) {
        throw "Specify a literal IPv4 address for -WebListen."
    }
    $binaryPath += ' --web --web-port {0} --web-listen {1} --web-code-file "{2}"' -f $WebPort, $WebListen, $codeFile
}

New-Service -Name $ServiceName `
    -BinaryPathName $binaryPath `
    -DisplayName "StreamBridge ($ServiceName)" `
    -Description "StreamBridge relays RTSP sources to GB28181 SIP platforms." `
    -StartupType Disabled | Out-Null
$serviceKey = 'HKLM:\SYSTEM\CurrentControlSet\Services\{0}' -f $ServiceName
New-ItemProperty -LiteralPath $serviceKey -Name Environment -PropertyType MultiString `
    -Value @('STREAMBRIDGE_ASSETS={0}' -f $assets) -Force | Out-Null
Set-Service -Name $ServiceName -StartupType Automatic

Write-Host "Created service $ServiceName. If your config references environment variables, supply them to the service before starting it."
Write-Host ("Controlled local assets directory: {0}" -f $assets)
if ($EnableWeb) {
    Write-Host ("The web workbench listens on {0}:{1}. Temporary code file: {2}" -f $WebListen, $WebPort, $codeFile)
}
Write-Host "Start it with: Start-Service $ServiceName"
