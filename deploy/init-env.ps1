$ErrorActionPreference = 'Stop'
$envFile = Join-Path $PSScriptRoot '.env'
if (Test-Path -LiteralPath $envFile) {
    Write-Output 'Using existing deploy/.env'
    return
}

$bytes = New-Object byte[] 32
$random = [System.Security.Cryptography.RandomNumberGenerator]::Create()
try {
    $random.GetBytes($bytes)
    $password = [Convert]::ToBase64String($bytes)
    $random.GetBytes($bytes)
    $secretsKey = [BitConverter]::ToString($bytes).Replace('-', '').ToLowerInvariant()
} finally { $random.Dispose() }
$file = [IO.File]::Open($envFile, [IO.FileMode]::CreateNew, [IO.FileAccess]::Write)
try {
    $content = [Text.Encoding]::ASCII.GetBytes("MCMS_DB_PASSWORD=$password`nMCMS_SECRETS_KEY=$secretsKey`n")
    $file.Write($content, 0, $content.Length)
} finally { $file.Dispose() }
Write-Output 'Created deploy/.env'
