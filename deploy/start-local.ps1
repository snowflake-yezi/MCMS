param([switch]$NoBrowser)

$ErrorActionPreference = 'Stop'
Set-Location -LiteralPath (Split-Path -Parent $PSScriptRoot)
& (Join-Path $PSScriptRoot 'init-env.ps1')

$compose = @('-d', 'Ubuntu', '--', 'docker', 'compose', '--env-file', 'deploy/.env', '-f', 'deploy/compose.yaml')
& wsl.exe @compose up -d --wait --wait-timeout 120
if ($LASTEXITCODE -ne 0) { throw 'Docker Compose could not start MCMS. See the error above.' }

$containerId = & wsl.exe @compose ps -q caddy
if ($LASTEXITCODE -ne 0 -or $containerId -notmatch '^[0-9a-f]{12,64}$') { throw 'Cannot locate the MCMS web container.' }
$keepAlive = @('-d', 'Ubuntu', '--', 'flock', '-n', "/tmp/mcms-$containerId.lock", 'docker', 'wait', $containerId)
Start-Process -FilePath 'wsl.exe' -ArgumentList $keepAlive -WindowStyle Hidden

$binding = & wsl.exe @compose port caddy 80
if ($LASTEXITCODE -ne 0 -or $binding -notmatch '^127\.0\.0\.1:\d+$') { throw 'Cannot determine the local MCMS address.' }
$address = "http://$binding"
$client = New-Object Net.WebClient
$client.Proxy = $null
try {
    $status = $client.DownloadString("$address/api/v1/status") | ConvertFrom-Json
    if (-not $status.ready) { throw 'MCMS dependencies are not ready.' }
} finally { $client.Dispose() }
Write-Output "MCMS ready at $address"
if (-not $NoBrowser) { Start-Process $address }
