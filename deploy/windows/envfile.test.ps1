# Self-check for Read-EnvFile:  powershell -NoProfile -File deploy\windows\envfile.test.ps1
$ErrorActionPreference = 'Stop'
. "$PSScriptRoot\envfile.ps1"
$f = New-TemporaryFile
try {
    Set-Content -LiteralPath $f "# comment`n`nNINEROUTERMCP_TOKEN=ab=cd `nNINEROUTERMCP_ADDR=127.0.0.1:8092"
    $v = Read-EnvFile $f
    if ($v.Count -ne 2 -or $v.NINEROUTERMCP_TOKEN -ne 'ab=cd') { throw 'valid file parsed wrong' }

    # Other variables are refused, and the error never echoes the line (it may be a secret).
    foreach ($bad in 'PATH=C:\evil', 'ninerouterMCP_TOKEN=evil', 'NINEROUTERMCP_TOKEN evil') {
        Set-Content -LiteralPath $f $bad
        $msg = try { Read-EnvFile $f | Out-Null; 'accepted' } catch { $_.Exception.Message }
        if ($msg -eq 'accepted' -or $msg -like '*evil*') { throw "bad line '$bad' -> $msg" }
    }
    'ok'
} finally {
    Remove-Item -LiteralPath $f
}
