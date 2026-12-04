# Read-EnvFile parses the KEY=VALUE lines of 9routermcp.env (# comments, blank lines).
# Only NINEROUTERMCP_* keys: the file must not change PATH or other process variables.
function Read-EnvFile([string]$Path) {
    $vars = [ordered]@{}
    $n = 0
    foreach ($line in Get-Content -LiteralPath $Path) {
        $n++
        $line = $line.Trim()
        if ($line -eq '' -or $line.StartsWith('#')) { continue }
        if ($line -cnotmatch '^(NINEROUTERMCP_[A-Z_]+)=(.*)$') {
            # Line number only: the line may hold a token.
            throw "${Path}:${n}: expected NINEROUTERMCP_NAME=value"
        }
        $vars[$Matches[1]] = $Matches[2].Trim()
    }
    $vars
}
