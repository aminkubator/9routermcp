# Started by Task Scheduler (see install.ps1): loads 9routermcp.env next to this
# script and runs 9routermcp.exe. serve starts again after it exits (5 s, or 60 s
# when it ran under a minute: a crash loop). Logs: logs\<command>.{out,err}.log,
# previous run in *.old.
# shortcut: serve.err.log grows during a run (one line per tool call); add a -log-file
# with rollover to the exe if it gets large.
param([ValidateSet('serve', 'maintain-combos')][string]$Command = 'serve')
$ErrorActionPreference = 'Stop'
. "$PSScriptRoot\envfile.ps1"

$vars = Read-EnvFile "$PSScriptRoot\9routermcp.env"
foreach ($k in $vars.Keys) { Set-Item "env:$k" $vars[$k] }

$exe = "$PSScriptRoot\9routermcp.exe"
if ($Command -eq 'serve') {
    # Stop-ScheduledTask kills this script but not the exe it started: end that one
    # and wait, or the new serve cannot bind the port nor rotate its locked log.
    Get-CimInstance Win32_Process -Filter "Name='9routermcp.exe'" |
        Where-Object { $_.ExecutablePath -eq $exe -and $_.CommandLine -like '* serve' } |
        ForEach-Object { Stop-Process -Id $_.ProcessId -Force; Wait-Process -Id $_.ProcessId -ErrorAction SilentlyContinue }
}

$logs = New-Item -ItemType Directory -Force "$PSScriptRoot\logs"
$out = "$logs\$Command.out.log"
$err = "$logs\$Command.err.log"
while ($true) {
    $started = Get-Date
    foreach ($l in $out, $err) { if (Test-Path $l) { Move-Item -Force $l "$l.old" } }
    $p = Start-Process -FilePath $exe -ArgumentList $Command `
        -NoNewWindow -Wait -PassThru -RedirectStandardOutput $out -RedirectStandardError $err
    if ($Command -ne 'serve') { exit $p.ExitCode }
    Start-Sleep -Seconds $(if (((Get-Date) - $started).TotalMinutes -lt 1) { 60 } else { 5 })
}
