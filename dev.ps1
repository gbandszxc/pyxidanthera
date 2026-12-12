# Compatible with Windows PowerShell 5.1 and PowerShell 7.
# Keep this file ASCII so Windows PowerShell does not require a UTF-8 BOM.
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$root = $PSScriptRoot
$cliArgs = @($args)

function Show-Help {
    @'
Usage: ./dev.ps1 <command>
       ./dev.ps1 -h | --help

  dev [start|stop|restart]       Desktop dev service (mygo dev; default: start)
  frontend [start|stop|restart]  Vite service on 9961 (bun; default: start)
  build [release|debug]   Package installers with mygo build; default: release
  install                 Install frontend dependencies (frozen lockfile)
  check                   Frontend type check/build + mygo doctor/vet
  test                    Go unit and integration tests (offline)
  test-live               Live pixiv API tests (PIXIV_LIVE_FP/PIXIV_LIVE_PIXIV=1; serial)
  test-ui                 Frontend acceptance pages batch (Vite dev + headless Chrome)
  logs [app|COMMAND] [-f]  Last 100 lines; -f/--follow watches new lines
                          COMMAND: dev, frontend, build, install, check, test, test-live, test-ui

No arguments show help. Extra/unknown arguments are errors (exit 2).
Commands run from the repository, regardless of your current directory.
Missing frontend tools are installed from the frozen lockfile when needed.
Console logs: .dev/logs/<command>.log (overwritten on each invocation).
App logs: data/logs/app.log (debug/dev data only).
Requires Go 1.27+ (the mygo CLI comes from go.mod's tool directive) and Bun in PATH.
Services run in the background; use stop to end services; logs COMMAND -f watches output.
Examples: ./dev.ps1 dev start; ./dev.ps1 frontend restart; ./dev.ps1 dev stop
'@ | Write-Host
}

function Require-Command([string]$name) {
    if (-not (Get-Command $name -ErrorAction SilentlyContinue)) {
        throw "Missing command: $name. Install it and add it to PATH."
    }
}

function Initialize-Tools {
    if (-not (Get-Command go -ErrorAction SilentlyContinue) -and $env:GOROOT) {
        $bin = Join-Path $env:GOROOT 'bin'
        if (Test-Path -LiteralPath (Join-Path $bin 'go.exe')) {
            $env:PATH = "$bin;$env:PATH"
        }
    }
    Require-Command go
}

function Invoke-Logged([string]$executable, [string[]]$arguments, [string]$directory, [string]$logPath = $script:logPath) {
    Write-Host "> $executable $($arguments -join ' ')"
    Push-Location -LiteralPath $directory
    $writer = [IO.StreamWriter]::new($logPath, $true, [Text.UTF8Encoding]::new($false))
    try {
        # PS 5.1 converts native stderr into ErrorRecords. Preserve the native
        # exit code instead of treating compiler progress as a terminating error.
        $ErrorActionPreference = 'Continue'
        & $executable @arguments 2>&1 | ForEach-Object {
            # Empty native stderr lines stringify as the exception type on 5.1.
            $text = if ($_ -is [Management.Automation.ErrorRecord]) { $_.Exception.Message } else { "$_" }
            $writer.WriteLine($text)
            $writer.Flush()
            Write-Host $text
        }
        $code = $LASTEXITCODE
    } finally {
        $writer.Dispose()
        Pop-Location
    }
    if ($code -ne 0) { exit $code }
}

function Ensure-FrontendDependencies([string]$logPath) {
    $frontend = Join-Path $root 'frontend'
    $bin = Join-Path $frontend 'node_modules/.bin'
    $suffix = if ([Environment]::OSVersion.Platform -eq [PlatformID]::Win32NT) { '.exe' } else { '' }
    if ((Test-Path -LiteralPath (Join-Path $bin "vite$suffix") -PathType Leaf) -and
        (Test-Path -LiteralPath (Join-Path $bin "vue-tsc$suffix") -PathType Leaf)) { return }
    Write-Host "Frontend tools are missing. Installing from bun.lock. Log: $logPath"
    Invoke-Logged 'bun' @('install', '--frozen-lockfile') $frontend $logPath
}

function Get-ServiceRecord([string]$name) {
    $path = Join-Path $root ".dev/pids/$name.json"
    if (-not (Test-Path -LiteralPath $path)) { return $null }
    $record = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
    if ("$($record.pid)" -notmatch '^[1-9][0-9]*$') { throw "Invalid service record: $path" }
    $process = Get-CimInstance Win32_Process -Filter "ProcessId=$($record.pid)"
    if (-not $process -or "$($process.CreationDate.ToUniversalTime().Ticks)" -ne "$($record.created)") {
        Remove-Item -LiteralPath $path
        return $null
    }
    $line = "$($process.CommandLine)".Replace('\', '/')
    if ($record.external) {
        if ($line -notmatch 'vite') { throw "Refusing to stop changed process $($record.pid)." }
        $verified = Get-FrontendProcess
        if (-not $verified -or $verified.ProcessId -ne $record.pid) { throw 'Adopted frontend no longer matches this repository.' }
    } elseif ($line.IndexOf("$root/dev.ps1".Replace('\', '/'), [StringComparison]::OrdinalIgnoreCase) -lt 0 -or $line -notmatch "__run $name(?:\s|$)") {
        throw "Service record does not match its process: $path"
    }
    return $record
}

function Save-ServiceRecord([string]$name, $process, [bool]$external, [bool]$ownsFrontend = $false) {
    $record = @{
        pid = $process.ProcessId
        created = "$($process.CreationDate.ToUniversalTime().Ticks)"
        external = $external
        ownsFrontend = $ownsFrontend
    }
    [IO.File]::WriteAllText((Join-Path $root ".dev/pids/$name.json"), ($record | ConvertTo-Json), [Text.UTF8Encoding]::new($false))
}

function Get-FrontendProcess {
    $listeners = @(Get-NetTCPConnection -LocalPort 9961 -State Listen -ErrorAction SilentlyContinue | Select-Object -ExpandProperty OwningProcess -Unique)
    if ($listeners.Count -eq 0) { return $null }
    if ($listeners.Count -ne 1) { throw 'Port 9961 has multiple owners; refusing to manage it.' }
    $process = Get-CimInstance Win32_Process -Filter "ProcessId=$($listeners[0])"
    # Bun runs Vite in-process, so the command line may name vite.js, a .bin/vite
    # shim or only bun; the served sources below are the real identity check.
    if (-not $process -or "$($process.CommandLine)" -notmatch 'vite') {
        throw "Port 9961 belongs to another program (PID $($listeners[0])); refusing to stop it."
    }
    # Vite started through a package manager can have only relative paths in its
    # command line. Verify both its served source and access to this repository's
    # package file.
    $response = Invoke-WebRequest 'http://localhost:9961/src/main.ts' -UseBasicParsing -TimeoutSec 3
    if ($response.Content -notmatch 'sourceMappingURL=data:application/json;base64,([A-Za-z0-9+/=]+)') {
        throw 'Port 9961 is not a verifiable repository Vite server.'
    }
    $map = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($matches[1])) | ConvertFrom-Json
    $sourceText = [IO.File]::ReadAllText((Join-Path $root 'frontend/src/main.ts')).Replace("`r`n", "`n").Trim()
    if (-not (@($map.sourcesContent) | Where-Object { $_.Replace("`r`n", "`n").Trim() -ceq $sourceText })) {
        throw 'Port 9961 serves another repository; refusing to manage it.'
    }
    $packagePath = "$root/frontend/package.json".Replace('\', '/')
    $packageUrl = "http://localhost:9961/@fs/" + [Uri]::EscapeUriString($packagePath)
    $mismatch = "Port 9961 serves a Vite instance (PID $($process.ProcessId)) that cannot serve this worktree's package.json. Stop it from its own worktree and retry."
    try {
        $package = Invoke-WebRequest $packageUrl -Headers @{ Accept = 'application/json' } -UseBasicParsing -TimeoutSec 3
        $manifest = $package.Content | ConvertFrom-Json
    } catch {
        throw "$mismatch Probe failed: $($_.Exception.Message)"
    }
    if ($manifest.name -ne 'pyxi-frontend') {
        throw $mismatch
    }
    return $process
}

function Stop-ServiceTree([string]$name) {
    $record = Get-ServiceRecord $name
    if (-not $record -and $name -eq 'frontend') {
        $vite = Get-FrontendProcess
        if ($vite) { Save-ServiceRecord 'frontend' $vite $true; $record = Get-ServiceRecord 'frontend' }
    }
    if (-not $record) { Write-Host "$name is not running."; return }
    # Re-check identity immediately before terminating the entire owned tree.
    $record = Get-ServiceRecord $name
    if (-not $record) { return }
    & taskkill.exe /PID $record.pid /T /F | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "Cannot stop $name (PID $($record.pid))." }
    Remove-Item -LiteralPath (Join-Path $root ".dev/pids/$name.json")
    if ($name -eq 'dev' -and $record.ownsFrontend) { Stop-ServiceTree 'frontend' }
    Remove-Item -LiteralPath (Join-Path $root ".dev/pids/$name.ready") -ErrorAction SilentlyContinue
    if ($name -eq 'frontend') {
        $deadline = (Get-Date).AddSeconds(10)
        while (Get-NetTCPConnection -LocalPort 9961 -State Listen -ErrorAction SilentlyContinue) {
            if ((Get-Date) -ge $deadline) { throw 'Port 9961 did not become free after stopping frontend.' }
            Start-Sleep -Milliseconds 200
        }
    }
    Write-Host "Stopped $name (PID $($record.pid))."
}

function Start-ServiceWorker([string]$name, [bool]$ownsFrontend = $false) {
    $executable = (Get-Process -Id $PID).Path
    $readyPath = Join-Path $root ".dev/pids/$name.ready"
    Remove-Item -LiteralPath $readyPath -ErrorAction SilentlyContinue
    $worker = Start-Process -FilePath $executable -ArgumentList @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', "`"$root/dev.ps1`"", '__run', $name) -WorkingDirectory $root -WindowStyle Hidden -RedirectStandardOutput (Join-Path $root ".dev/logs/$name.stdout.log") -RedirectStandardError (Join-Path $root ".dev/logs/$name.stderr.log") -PassThru
    $process = Get-CimInstance Win32_Process -Filter "ProcessId=$($worker.Id)"
    if (-not $process) { throw "$name worker exited during startup; see .dev/logs/$name.stderr.log." }
    Save-ServiceRecord $name $process $false $ownsFrontend
    $deadline = (Get-Date).AddSeconds(20)
    do {
        Start-Sleep -Milliseconds 300
        if ($worker.HasExited) {
            Remove-Item -LiteralPath (Join-Path $root ".dev/pids/$name.json") -ErrorAction SilentlyContinue
            $detail = [string](Get-Content -LiteralPath (Join-Path $root ".dev/logs/$name.stderr.log") -Raw)
            throw "$name exited during startup: $($detail.Trim()). See .dev/logs/$name.log."
        }
        if ($name -eq 'dev') {
            if ((Test-Path -LiteralPath $readyPath) -and (Get-Content -LiteralPath $readyPath -Raw) -eq "$($worker.Id)") { break }
        } elseif ((Get-NetTCPConnection -LocalPort 9961 -State Listen -ErrorAction SilentlyContinue) -and (Get-FrontendProcess)) { break }
        if ((Get-Date) -ge $deadline) { Stop-ServiceTree $name; throw "$name initialization timed out; see .dev/logs/$name.log." }
    } while ($true)
    Write-Host "Started $name (PID $($worker.Id)). Log: .dev/logs/$name.log"
    if ($name -eq 'dev') { Write-Host 'Toolchain initialized; the app window opens after Go builds. Watch: ./dev.ps1 logs dev -f' }
}

function Start-ManagedService([string]$name) {
    $existing = Get-ServiceRecord $name
    if ($existing) { Write-Host "$name is already running (PID $($existing.pid))."; return }
    $vite = Get-FrontendProcess
    if ($name -eq 'frontend' -and $vite) {
        Save-ServiceRecord 'frontend' $vite $true
        Write-Host "frontend is already running (adopted repository Vite PID $($vite.ProcessId))."
        return
    }
    Require-Command bun
    if ($name -eq 'dev') {
        Initialize-Tools
        $frontendRecord = Get-ServiceRecord 'frontend'
        $ownsFrontend = -not $vite -and -not $frontendRecord
        Start-ManagedService 'frontend'
        try { Start-ServiceWorker 'dev' $ownsFrontend }
        catch { if ($ownsFrontend) { Stop-ServiceTree 'frontend' }; throw }
    } else {
        Ensure-FrontendDependencies (Join-Path $root '.dev/logs/install.log')
        Start-ServiceWorker 'frontend'
    }
}

function Manage-Service([string]$name, [string]$action) {
    if ([Environment]::OSVersion.Platform -ne [PlatformID]::Win32NT) { throw 'Use dev.sh for service management on macOS/Linux.' }
    New-Item -ItemType Directory -Force -Path (Join-Path $root '.dev/pids'), (Join-Path $root '.dev/logs') | Out-Null
    $hash = [Security.Cryptography.SHA256]::Create()
    try { $key = [BitConverter]::ToString($hash.ComputeHash([Text.Encoding]::UTF8.GetBytes($root.ToLowerInvariant()))).Replace('-', '') }
    finally { $hash.Dispose() }
    $mutex = [Threading.Mutex]::new($false, "Local\pixiv-dev-$key")
    $locked = $false
    try {
        try { $locked = $mutex.WaitOne(30000) } catch [Threading.AbandonedMutexException] { $locked = $true }
        if (-not $locked) { throw 'Another service operation is still running.' }
        if ($action -in @('stop', 'restart')) { Stop-ServiceTree $name }
        if ($action -in @('start', 'restart')) { Start-ManagedService $name }
    } finally {
        if ($locked) { $mutex.ReleaseMutex() }
        $mutex.Dispose()
    }
}

$workerMode = $cliArgs.Count -eq 2 -and $cliArgs[0] -ceq '__run' -and $cliArgs[1] -cin @('dev', 'frontend')
if ($workerMode) { $cliArgs = @($cliArgs[1]) }

if ($cliArgs.Count -eq 0 -or ($cliArgs.Count -eq 1 -and $cliArgs[0] -cin @('-h', '--help'))) {
    Show-Help
    exit 0
}
$command = $cliArgs[0]
$valid = @('dev', 'frontend', 'build', 'install', 'check', 'test', 'test-live', 'test-ui', 'logs')
$invalid = $command -cnotin $valid
$mode = 'release'
$source = 'app'
$follow = $false
$action = 'start'
if ($command -cin @('dev', 'frontend')) {
    if ($cliArgs.Count -gt 2) { $invalid = $true }
    if ($cliArgs.Count -eq 2) { $action = $cliArgs[1] }
    if ($action -cnotin @('start', 'stop', 'restart')) { $invalid = $true }
} elseif ($command -ceq 'build') {
    if ($cliArgs.Count -gt 2) { $invalid = $true }
    if ($cliArgs.Count -eq 2) { $mode = $cliArgs[1] }
    if ($mode -cnotin @('release', 'debug')) { $invalid = $true }
} elseif ($command -ceq 'logs') {
    $rest = @($cliArgs | Select-Object -Skip 1)
    if ($rest.Count -gt 0 -and $rest[-1] -cin @('-f', '--follow')) {
        $follow = $true
        $rest = @($rest | Select-Object -First ($rest.Count - 1))
    }
    if ($rest.Count -gt 1) { $invalid = $true }
    if ($rest.Count -eq 1) { $source = $rest[0] }
    if ($source -cnotin @('app', 'dev', 'frontend', 'build', 'install', 'check', 'test', 'test-live', 'test-ui')) { $invalid = $true }
} elseif ($cliArgs.Count -ne 1) {
    $invalid = $true
}
if ($invalid) {
    [Console]::Error.WriteLine('Invalid command or arguments. Run ./dev.ps1 -h.')
    exit 2
}

try {
    if ($command -cin @('dev', 'frontend') -and -not $workerMode) {
        Manage-Service $command $action
        exit 0
    }
    if ($command -ceq 'logs') {
        $path = if ($source -ceq 'app') { Join-Path $root 'data/logs/app.log' } else { Join-Path $root ".dev/logs/$source.log" }
        if (-not (Test-Path -LiteralPath $path -PathType Leaf)) { throw "Log not found: $path. Run the corresponding command first." }
        Write-Host "Log: $path"
        if ($follow) { Get-Content -LiteralPath $path -Encoding UTF8 -Tail 100 -Wait }
        else { Get-Content -LiteralPath $path -Encoding UTF8 -Tail 100 }
        exit 0
    }
    $logDir = Join-Path $root '.dev/logs'
    New-Item -ItemType Directory -Force -Path $logDir | Out-Null
    $script:logPath = Join-Path $logDir "$command.log"
    # Explicit UTF-8, including on Windows PowerShell 5.1.
    [IO.File]::WriteAllText($script:logPath, '', [Text.UTF8Encoding]::new($false))
    Write-Host "Log: $script:logPath"
    $frontend = Join-Path $root 'frontend'
    if ($command -cin @('dev', 'frontend', 'build', 'install', 'check', 'test-ui')) { Require-Command bun }
    if ($command -cin @('dev', 'build', 'check', 'test', 'test-live')) { Initialize-Tools }
    if ($command -ceq 'test-ui') { Require-Command node }
    if ($command -cin @('build', 'check', 'test-ui')) { Ensure-FrontendDependencies $script:logPath }
    switch -CaseSensitive ($command) {
        'dev' {
            # Vite is managed by this script (frontend service), so mygo dev only
            # builds and launches the app; it still waits for devUrl to answer.
            [IO.File]::WriteAllText((Join-Path $root '.dev/pids/dev.ready'), "$PID")
            Invoke-Logged 'go' @('tool', 'mygo', 'dev', '-skip-dev-command') $root
        }
        'frontend' { Invoke-Logged 'bun' @('run', 'dev') $frontend }
        'build' {
            $buildArgs = @('tool', 'mygo', 'build')
            if ($mode -ceq 'debug') { $buildArgs += '-debug' }
            Invoke-Logged 'go' $buildArgs $root
        }
        'install' { Invoke-Logged 'bun' @('install', '--frozen-lockfile') $frontend }
        'check' {
            Invoke-Logged 'bun' @('run', 'build') $frontend
            Invoke-Logged 'go' @('tool', 'mygo', 'doctor') $root
            Invoke-Logged 'go' @('tool', 'mygo', 'vet') $root
        }
        'test' { Invoke-Logged 'go' @('test', '-count=1', './...') $root }
        # Live pixiv API tests: slow + network + real login state, so opt-in.
        # Package and test parallelism get pinned to 1 to keep the shared session
        # under pixiv rate limits.
        'test-live' {
            $env:PIXIV_LIVE_FP = '1'
            $env:PIXIV_LIVE_PIXIV = '1'
            Invoke-Logged 'go' @('test', '-count=1', '-p', '1', '-parallel', '1', '-timeout', '30m', '-v', '-run', '^TestLive', './...') $root
        }
        # Acceptance pages: Vite dev server in frontend/ + headless Chrome.
        'test-ui' { Invoke-Logged 'node' @('tests/run.mjs', '--dev') $frontend }
    }
    exit 0
} catch {
    if ($workerMode -and (Get-Variable logPath -Scope Script -ErrorAction SilentlyContinue)) {
        [IO.File]::AppendAllText($script:logPath, ($_.Exception.Message + [Environment]::NewLine), [Text.UTF8Encoding]::new($false))
    }
    [Console]::Error.WriteLine($_.Exception.Message)
    exit 1
}
