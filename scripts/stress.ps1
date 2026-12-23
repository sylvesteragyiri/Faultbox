<#
.SYNOPSIS
  Run the D15 stress test on Windows, start to finish, without Docker.

.DESCRIPTION
  Builds the server and the load tools, prepares a database of 1,000,000
  events, and runs the server limited to 128 MB and half a CPU core under 30
  minutes of load, three times: on its own, with ten projects that each call
  200 hosts, and with a project that answers 2,000 routes on three app
  servers. If the server doesn't survive a run, the run is
  repeated with 256 MB to see how much it needed. Nothing needs your attention in between, and the PC is
  kept awake. See docs/operations/load-testing.md.

    powershell -ExecutionPolicy Bypass -File .\scripts\stress.ps1 -Quick   # 9-minute rehearsal
    powershell -ExecutionPolicy Bypass -File .\scripts\stress.ps1          # the real one, 3 to 5 hours

  Results go to data\stress\results\. Nothing outside data\stress is touched.

.PARAMETER Quick
  A short rehearsal on a small database, to see that everything works. Its
  numbers mean nothing.

.PARAMETER Port
  Port for the server under test.
#>
param([switch]$Quick, [int]$Port = 18090)
$ErrorActionPreference = 'Stop'

$root = Split-Path -Parent $PSScriptRoot
$work = Join-Path $root 'data\stress'
$name = if ($Quick) { 'quick' } else { 'base' }
$base = Join-Path $work "$name.db"
$copy = Join-Path $work 'run.db'
$results = Join-Path $work ("results\" + (Get-Date -Format 'yyyy-MM-dd-HHmm') + $(if ($Quick) { '-quick' }))
$events = if ($Quick) { 20000 } else { 1000000 }
$projects = if ($Quick) { 1 } else { 10 }
$loadArgs = if ($Quick) { @('-duration', '60s', '-burst-every', '50s', '-burst-for', '10s') } else { @() }

function Write-Step([string]$text) { Write-Host ("{0:HH:mm}  {1}" -f (Get-Date), $text) -ForegroundColor Cyan }
function Invoke-Tool([string]$exe, [string[]]$arguments) {
    & $exe @arguments
    if ($LASTEXITCODE -ne 0) { throw "$(Split-Path -Leaf $exe) failed with exit code $LASTEXITCODE" }
}
function Remove-Database([string]$path) {
    foreach ($f in $path, "$path-wal", "$path-shm", "$path.json") {
        if (Test-Path -LiteralPath $f) { Remove-Item -LiteralPath $f -Force }
    }
}

# Stay awake until this window closes (continuous, system required).
$power = Add-Type -Name Power -Namespace Faultbox -PassThru -MemberDefinition '[DllImport("kernel32.dll")] public static extern uint SetThreadExecutionState(uint flags);'
[void]$power::SetThreadExecutionState([uint32]2147483649)

if (Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue) {
    throw "Port $Port is in use. Choose another with -Port."
}
New-Item -ItemType Directory -Force $work, $results | Out-Null

Push-Location $root
try {
    Write-Step 'Building'
    $env:CGO_ENABLED = '0'
    $server = Join-Path $work 'faultbox.exe'
    $load = Join-Path $work 'load.exe'
    $limit = Join-Path $work 'limit.exe'
    Invoke-Tool 'go' @('build', '-trimpath', '-ldflags=-s -w', '-o', $server, './cmd/faultbox')
    Invoke-Tool 'go' @('build', '-o', $load, './scripts/load')
    Invoke-Tool 'go' @('build', '-o', $limit, './scripts/limit')

    # The .json file is written last, so without it the database is
    # incomplete. After two days the server would start pruning its history.
    Remove-Database $copy
    $ready = (Test-Path "$base.json") -and (Test-Path $base) -and ((Get-Item "$base.json").LastWriteTime -gt (Get-Date).AddDays(-2))
    if (-not $ready) { Remove-Database $base }
    $needGB = if ($Quick) { 3 } elseif ($ready) { 30 } else { 55 }
    $freeGB = [math]::Floor((Get-Item $work).PSDrive.Free / 1GB)
    if ($freeGB -lt $needGB) { throw "The stress test needs $needGB GB of free disk space; there is $freeGB GB." }
    if ($ready) {
        Write-Step "Using the database prepared on $((Get-Item "$base.json").LastWriteTime)"
    } else {
        Write-Step "Preparing a database of $events events$(if (-not $Quick) { ' (about 30 minutes)' })"
        Invoke-Tool $load @('prepare', '-db', $base, '-events', "$events")
    }

    # The same as the container, plus GOMAXPROCS, which Go sets to 2 there.
    $env:FAULTBOX_PORT = "$Port"
    $env:FAULTBOX_DATABASE_PATH = $copy
    $env:FAULTBOX_SECRET = 'stress-test-only-stress-test-only-00'
    $env:FAULTBOX_ADMIN_EMAIL = ''
    $env:FAULTBOX_ADMIN_PASSWORD = ''
    $env:FAULTBOX_PUBLIC_URL = ''
    $env:GOMEMLIMIT = '64MiB'
    $env:GOMAXPROCS = '2'

    # Each run is: how many projects make outgoing calls, how many report
    # requests, and the memory limit.
    $runs = New-Object System.Collections.Queue
    $runs.Enqueue(@(0, 0, 128))
    $runs.Enqueue(@($projects, 0, 128))
    $runs.Enqueue(@(0, 1, 128))
    while ($runs.Count) {
        $outgoing, $requests, $memory = $runs.Dequeue()
        $label = (& { if ($requests) { 'with-requests' } elseif ($outgoing) { 'with-outgoing' } else { 'without-outgoing' } }) + $(if ($memory -ne 128) { "-$($memory)mb" })
        Write-Step "$label`: copying the database"
        Copy-Item -LiteralPath $base -Destination $copy
        Copy-Item -LiteralPath "$base.json" -Destination "$copy.json"
        if ($outgoing) {
            Write-Step "$label`: adding outgoing calls for $outgoing project(s)"
            Invoke-Tool $load @('prepare', '-db', $copy, '-events', '0', '-outgoing', "$outgoing")
        }
        if ($requests) {
            Write-Step "$label`: adding requests for $requests project(s)"
            Invoke-Tool $load @('prepare', '-db', $copy, '-events', '0', '-requests', "$requests")
        }
        # Windows writes a copied file to disk later on. Wait for it, or the
        # first minutes of the run would measure that instead of the server.
        $file = [System.IO.File]::Open($copy, 'Open', 'ReadWrite', 'ReadWrite')
        try { $file.Flush($true) } finally { $file.Dispose() }
        # An SSD keeps working on a large copy after that, and can freeze for
        # seconds meanwhile.
        $settle = if ($Quick) { 60 } else { 600 }
        Write-Step "$label`: letting the disk settle for $($settle / 60) minute(s)"
        Start-Sleep -Seconds $settle
        Write-Step "$label`: running the load$(if (-not $Quick) { ' (30 minutes)' })"
        $url = "http://127.0.0.1:$Port"
        $limitArgs = @('-mem', "$memory", '-cpu', '0.5', '-ready', "$url/ready", '-log', (Join-Path $results "$label.server.log"), $server, '--',
            $load, 'run', '-target', "$copy.json", '-url', $url, '-outgoing', "$outgoing", '-requests', "$requests") + $loadArgs
        $out = @(& $limit @limitArgs)
        $code = $LASTEXITCODE
        $verdict = switch ($code) {
            0 { "RESULT: every target met with $memory MB" }
            2 { "RESULT: the server didn't survive with $memory MB" }
            default { "RESULT: the server survived with $memory MB, but a target was missed" }
        }
        ($out + $verdict) | Out-File -Encoding utf8 (Join-Path $results "$label.txt")
        $out + $verdict | Write-Host
        Remove-Database $copy
        if ($code -eq 2 -and $memory -eq 128) {
            # See how much memory it would have taken.
            $runs.Enqueue(@($outgoing, $requests, 256))
        }
    }
    Write-Step "Done. Results: $results"
    if (-not $Quick) {
        Write-Host "The prepared database is kept for another run: $base ($([math]::Round((Get-Item $base).Length / 1GB)) GB). Delete data\stress when you're finished."
    }
} finally {
    Pop-Location
}
