# Windows PowerShell 5.1 / PowerShell 7. Execute only the repository identity probe.
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$root = Split-Path -Parent $PSScriptRoot
$parseErrors = $null
$ast = [Management.Automation.Language.Parser]::ParseFile((Join-Path $root 'dev.ps1'), [ref]$null, [ref]$parseErrors)
if ($parseErrors) { throw $parseErrors[0] }
$definition = $ast.Find({
    param($node)
    $node -is [Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq 'Get-FrontendProcess'
}, $false)
$probe = $definition.Body.GetScriptBlock()
$source = [IO.File]::ReadAllText((Join-Path $root 'frontend/src/main.ts'))
$packageJSON = [IO.File]::ReadAllText((Join-Path $root 'frontend/package.json'))

# These local functions replace all OS and HTTP lookups. No real port or process is touched.
function Get-NetTCPConnection {
    foreach ($owner in $owners) { [pscustomobject]@{ OwningProcess = $owner } }
}
function Get-CimInstance {
    [pscustomobject]@{ ProcessId = 42; CommandLine = $commandLine }
}
function Invoke-WebRequest($url, $Headers, [switch]$UseBasicParsing, $TimeoutSec) {
    if ($url -eq 'http://localhost:9961/src/main.ts') {
        $map = @{ sourcesContent = @($served) } | ConvertTo-Json -Compress
        $data = [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes($map))
        return [pscustomobject]@{ Content = "//# sourceMappingURL=data:application/json;base64,$data" }
    }
    if ($url -notlike 'http://localhost:9961/@fs/*/frontend/package.json' -or $Headers.Accept -ne 'application/json') {
        throw 'Unexpected manifest request'
    }
    if ($body -eq 'timeout') { throw 'Simulated timeout' }
    return [pscustomobject]@{ Content = $body }
}

$owners = @()
if ($null -ne (& $probe)) { throw 'Empty port returned a process' }
$cases = 1
foreach ($owners in @(@(42), @(42,42), @(42,43))) {
    foreach ($commandLine in 'bun vite', 'other-program') {
        foreach ($served in $source, 'other-repository') {
            foreach ($body in $packageJSON, '{"name":"another-project"}', '<html>', 'timeout') {
                $cases++
                $eligible = ($owners -notcontains 43) -and $commandLine -eq 'bun vite' -and $served -ceq $source
                $failure = $null
                try { $actual = & $probe } catch { $failure = $_.Exception.Message }
                if ($eligible -and $body -ceq $packageJSON) {
                    if ($failure -or $actual.ProcessId -ne 42) { throw "Failed to recognize current worktree. $failure" }
                } elseif (-not $failure) {
                    throw "Case $cases accepted a conflicting service"
                } elseif ($eligible -and $failure -notmatch '9961.*PID 42.*package\.json.*worktree') {
                    throw "Missing conflict instructions. $failure"
                }
            }
        }
    }
}
Write-Output "Frontend ownership: $cases cases passed."
