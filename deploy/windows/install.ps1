<#
.SYNOPSIS
Installs, updates or removes 9routermcp on Windows for the current user (no admin).
Run it as the user that runs 9router (the CLI token is derived from %USERPROFILE%\.9router).

.EXAMPLE
powershell -NoProfile -ExecutionPolicy Bypass -File deploy\windows\install.ps1 -Exe dist\9routermcp-windows-amd64.exe
.EXAMPLE
powershell -NoProfile -ExecutionPolicy Bypass -File deploy\windows\install.ps1 -Uninstall
#>
[CmdletBinding()]
param(
    [string]$Exe = "$PSScriptRoot\..\..\dist\9routermcp-windows-amd64.exe",
    [string]$Dir = "$env:LOCALAPPDATA\9routermcp",
    [switch]$Uninstall
)
$ErrorActionPreference = 'Stop'
$me = [Security.Principal.WindowsIdentity]::GetCurrent()
$serve, $combos = '9routermcp', '9routermcp-combos'

# Stop what runs now: an update must replace the exe, an uninstall must leave nothing running.
foreach ($t in $serve, $combos) {
    if (Get-ScheduledTask -TaskName $t -ErrorAction SilentlyContinue) {
        Stop-ScheduledTask -TaskName $t
        if ($Uninstall) { Unregister-ScheduledTask -TaskName $t -Confirm:$false }
    }
}
# Wait for the exit: until then Windows keeps the exe locked and Copy-Item fails.
Get-Process 9routermcp -ErrorAction SilentlyContinue | Where-Object Path -eq "$Dir\9routermcp.exe" |
    ForEach-Object { $_.Kill(); $_.WaitForExit() }
if ($Uninstall) {
    Write-Host "Removed the tasks. Token, config, logs and state stay in $Dir: delete that folder when no longer needed."
    return
}

# The folder holds the MCP token and the 9router access it grants: only this user,
# SYSTEM and Administrators (SIDs, so it works on any Windows language).
New-Item -ItemType Directory -Force $Dir | Out-Null
icacls $Dir /inheritance:r /grant:r "*$($me.User.Value):(OI)(CI)F" '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' | Out-Null
if ($LASTEXITCODE -ne 0) { throw "icacls failed on $Dir" }

Copy-Item -LiteralPath $Exe -Destination "$Dir\9routermcp.exe" -Force
Copy-Item "$PSScriptRoot\run.ps1", "$PSScriptRoot\envfile.ps1" -Destination $Dir -Force

$envFile = "$Dir\9routermcp.env"
if (-not (Test-Path $envFile)) {
    $b = [byte[]]::new(24)
    [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($b)
    $token = -join ($b | ForEach-Object { $_.ToString('x2') })
    Set-Content -LiteralPath $envFile -Encoding UTF8 @"
# Read by run.ps1: NINEROUTERMCP_NAME=value lines only. After a change restart:
#   Stop-ScheduledTask 9routermcp; Start-ScheduledTask 9routermcp
# Other variables and their defaults: 9routermcp.exe help
NINEROUTERMCP_TOKEN=$token
NINEROUTERMCP_AUDIT_FILE=$Dir\state\audit.jsonl
# NINEROUTERMCP_ADDR=127.0.0.1:8092
# NINEROUTERMCP_ALLOW_WRITE=true
# NINEROUTERMCP_DATA_DIR=$env:USERPROFILE\.9router
# NINEROUTERMCP_ROUTER_TOKEN=
# NINEROUTERMCP_ROUTER_API_KEY=
# NINEROUTERMCP_AGENT_COMBOS=Agent
"@
}
. "$Dir\envfile.ps1"
$vars = Read-EnvFile $envFile  # fail now, not later in a hidden task

# Runs only while this user is logged on, like 9router itself; no password is stored.
$ps = "$env:SystemRoot\System32\WindowsPowerShell\v1.0\powershell.exe"
function New-RunAction([string]$Command) {
    New-ScheduledTaskAction -Execute $ps -WorkingDirectory $Dir `
        -Argument "-NoProfile -NonInteractive -WindowStyle Hidden -ExecutionPolicy Bypass -File `"$Dir\run.ps1`" $Command"
}
$principal = New-ScheduledTaskPrincipal -UserId $me.Name -LogonType Interactive -RunLevel Limited

Register-ScheduledTask -TaskName $serve -Force -Principal $principal `
    -Description '9routermcp MCP server (serve)' `
    -Action (New-RunAction 'serve') `
    -Trigger (New-ScheduledTaskTrigger -AtLogOn -User $me.Name) `
    -Settings (New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew `
        -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries) | Out-Null

Register-ScheduledTask -TaskName $combos -Force -Principal $principal `
    -Description '9routermcp maintain-combos: hourly check of the models in 9router combos' `
    -Action (New-RunAction 'maintain-combos') `
    -Trigger (New-ScheduledTaskTrigger -Once -At (Get-Date).AddMinutes(10) -RepetitionInterval (New-TimeSpan -Hours 1)) `
    -Settings (New-ScheduledTaskSettingsSet -ExecutionTimeLimit (New-TimeSpan -Minutes 10) -MultipleInstances IgnoreNew `
        -StartWhenAvailable -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries) | Out-Null

Start-ScheduledTask -TaskName $serve

if ($vars.NINEROUTERMCP_TLS_CERT) {
    Write-Host 'TLS is on: check https://<addr>/healthz yourself.'
} else {
    $addr = if ($vars.NINEROUTERMCP_ADDR) { $vars.NINEROUTERMCP_ADDR } else { '127.0.0.1:8092' }  # = config.go default
    $url = 'http://' + ($addr -replace '^(0\.0\.0\.0)?:', '127.0.0.1:') + '/healthz'
    $ok = $false
    foreach ($i in 1..10) {
        Start-Sleep -Seconds 1
        try { Invoke-WebRequest -UseBasicParsing -TimeoutSec 2 $url | Out-Null; $ok = $true; break } catch { }
    }
    if (-not $ok) { throw "9routermcp does not answer on $url; see $Dir\logs\serve.err.log" }
    Write-Host "9routermcp is up: $url"
}
Write-Host "Token: Select-String '^NINEROUTERMCP_TOKEN=' '$envFile'"
