param([switch]$NoBrowser)
$ErrorActionPreference = 'Stop'
$address = 'http://127.0.0.1:18082'
$connectionFile = Join-Path (Split-Path -Parent $PSScriptRoot) 'key\remote-ssh.json'
$client = New-Object Net.WebClient
$client.Proxy = $null
function Test-Workbench {
    try {
        return ($client.DownloadString("$address/api/v1/session") | ConvertFrom-Json).configured -eq $true
    } catch { return $false }
}
try {
    if (!(Test-Workbench)) {
        if (!(Test-Path -LiteralPath $connectionFile -PathType Leaf)) { throw 'Create key/remote-ssh.json using the example in deploy/receive-guide.md.' }
        $settings = Get-Content -LiteralPath $connectionFile -Raw -Encoding UTF8 | ConvertFrom-Json
        if ($settings.host -notmatch '^[a-zA-Z0-9][a-zA-Z0-9.:-]*$' -or $settings.user -notmatch '^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$' -or [string]::IsNullOrWhiteSpace($settings.identityFile)) { throw 'Set host, user and identityFile in key/remote-ssh.json.' }
        $identity = [string]$settings.identityFile
        if (![IO.Path]::IsPathRooted($identity)) { $identity = Join-Path (Split-Path -Parent $connectionFile) $identity }
        if (!(Test-Path -LiteralPath $identity -PathType Leaf)) { throw 'The configured SSH identity file was not found.' }
        $destination = "$($settings.user)@$($settings.host)"
        $tempKey = Join-Path ([IO.Path]::GetTempPath()) ('mcms-ssh-' + [guid]::NewGuid().ToString('N'))
        try {
            $stream = [IO.File]::Open($tempKey, [IO.FileMode]::CreateNew); $stream.Dispose()
            $acl = Get-Acl -LiteralPath $tempKey
            $acl.SetAccessRuleProtection($true,$false)
            $acl.SetAccessRule([Security.AccessControl.FileSystemAccessRule]::new([Security.Principal.WindowsIdentity]::GetCurrent().User,'FullControl','Allow'))
            Set-Acl -LiteralPath $tempKey -AclObject $acl
            [IO.File]::WriteAllBytes($tempKey, [IO.File]::ReadAllBytes($identity))
            $options = @('-NT','-o','BatchMode=yes','-o','StrictHostKeyChecking=yes','-o','IdentitiesOnly=yes','-o','ExitOnForwardFailure=yes','-o','ServerAliveInterval=30','-o','ServerAliveCountMax=3','-o','ConnectTimeout=8','-i',('"'+$tempKey+'"'),'-L','127.0.0.1:18082:127.0.0.1:18082',$destination)
            $connection = Start-Process ssh.exe -ArgumentList $options -WindowStyle Hidden -PassThru
            for ($attempt=0; $attempt -lt 12; $attempt++) {
                if (Test-Workbench) { break }
                if ($connection.HasExited) { throw 'SSH connection failed. Check the known host key and local port.' }
                Start-Sleep -Milliseconds 400
            }
            if (!(Test-Workbench)) { $connection.Kill(); throw 'Remote inbox is not ready.' }
        } finally { if (Test-Path -LiteralPath $tempKey) { Remove-Item -LiteralPath $tempKey } }
    }
    $consoleUrl = "$address/overview"
    Write-Output "MCMS remote console: $consoleUrl"
    if (!$NoBrowser) { Start-Process $consoleUrl }
} finally { $client.Dispose() }
