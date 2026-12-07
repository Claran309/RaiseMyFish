# Stage 2.5 stable package smoke test (ASCII-safe for PowerShell 5.1+).
# Builds the candidate package, verifies the whitelist/version/hashes, then
# exercises a fresh install and a versioned upgrade/rollback against an
# isolated native PostgreSQL 17 cluster with synthetic data only.
param(
  [string]$Version = "v2.0.3-rc.1",
  [string]$RollbackVersion = "v2.0.2-synthetic",
  [string]$PgBin = "",
  [switch]$Keep
)
$ErrorActionPreference = "Stop"

$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$tmpRoot = Join-Path $repoRoot ".worktree-tmp\dist-smoke"
$psExe = (Get-Command powershell -CommandType Application -ErrorAction Stop | Select-Object -First 1).Source
$pythonExe = (Get-Command python -CommandType Application -ErrorAction Stop | Select-Object -First 1).Source
$runnerPath = Join-Path $PSScriptRoot "dist-smoke-runner.py"
$buildScript = Join-Path $PSScriptRoot "build-dist.ps1"

$script:passed = 0
$script:failed = $false
$script:pg = $null
$script:pgStopped = $false

function Step([string]$Message) {
  Write-Host ("[smoke] " + $Message)
}

function Pass([string]$Message) {
  $script:passed++
  Write-Host ("[smoke] PASS " + $Message) -ForegroundColor Green
}

function Fail([string]$Message) {
  $script:failed = $true
  throw ("[smoke] FAIL " + $Message)
}

function Get-FreePort {
  for ($i = 0; $i -lt 200; $i++) {
    $port = Get-Random -Minimum 56000 -Maximum 58999
    $listener = $null
    try {
      $listener = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, $port)
      $listener.Start()
      $listener.Stop()
      return $port
    } catch {
      if ($listener) { $listener.Stop() }
    }
  }
  throw "Could not reserve a loopback port in 56000..58999."
}

function Set-TomlScalar([string[]]$Lines, [string]$Section, [string]$Key, [string]$Value) {
  $out = New-Object System.Collections.Generic.List[string]
  $current = ""
  $done = $false
  foreach ($line in $Lines) {
    if ($line -match '^\s*\[([^\]]+)\]\s*$') {
      $current = $Matches[1].Trim()
    }
    if (-not $done -and $current -eq $Section -and $line -match ('^\s*' + [regex]::Escape($Key) + '\s*=')) {
      $out.Add($Key + " = " + $Value)
      $done = $true
    } else {
      $out.Add($line)
    }
  }
  if (-not $done) {
    throw ("config template is missing [" + $Section + "]." + $Key)
  }
  return ,$out.ToArray()
}

function Write-Utf8([string]$Path, [string]$Text) {
  [IO.File]::WriteAllText($Path, $Text, [Text.UTF8Encoding]::new($false))
}

function Invoke-Native {
  param(
    [string]$Exe,
    [string[]]$Arguments,
    [string]$StdoutPath,
    [string]$StderrPath
  )
  $old = $ErrorActionPreference
  $ErrorActionPreference = "Continue"
  try {
    & $Exe @Arguments 1> $StdoutPath 2> $StderrPath
    $code = $LASTEXITCODE
  } finally {
    $ErrorActionPreference = $old
  }
  $stdout = ""
  $stderr = ""
  if (Test-Path -LiteralPath $StdoutPath) { $stdout = [IO.File]::ReadAllText($StdoutPath) }
  if (Test-Path -LiteralPath $StderrPath) { $stderr = [IO.File]::ReadAllText($StderrPath) }
  return [pscustomobject]@{ ExitCode = $code; Stdout = $stdout; Stderr = $stderr }
}

function Invoke-StartScript {
  param(
    [string]$Root,
    [string]$SetVersion = "",
    [switch]$CheckOnly,
    [string]$Label
  )
  $params = @{}
  if ($SetVersion -ne "") { $params["SetVersion"] = $SetVersion }
  if ($CheckOnly) { $params["CheckOnly"] = $true }
  $out = Join-Path $tmpRoot ("start-" + $Label + ".out")
  $err = Join-Path $tmpRoot ("start-" + $Label + ".err")
  $old = $ErrorActionPreference
  $ErrorActionPreference = "Continue"
  try {
    & (Join-Path $Root "start.ps1") @params 1> $out 2> $err
    $code = $LASTEXITCODE
  } finally {
    $ErrorActionPreference = $old
  }
  $stdout = ""
  $stderr = ""
  if (Test-Path -LiteralPath $out) { $stdout = [IO.File]::ReadAllText($out) }
  if (Test-Path -LiteralPath $err) { $stderr = [IO.File]::ReadAllText($err) }
  return [pscustomobject]@{ ExitCode = $code; Stdout = $stdout; Stderr = $stderr }
}

function New-SyntheticPersona([string]$Dir) {
  New-Item -ItemType Directory -Force -Path $Dir | Out-Null
  $files = @{
    "meta.yaml"  = "name: synthetic`nversion: v1`nchannels: [live, dm]`n"
    "soul.md"    = "You are a synthetic test fish.`n"
    "rules.md"   = "Facts over persona.`n"
    "samples.md" = "OK.`n"
    "context.md" = "## live`nShort.`n## dm`nLonger is fine.`n"
  }
  foreach ($name in $files.Keys) {
    Write-Utf8 (Join-Path $Dir $name) $files[$name]
  }
}

function New-SyntheticConfig([string]$Example, [string]$Dest, [string]$PersonaRel, [int]$WebPort) {
  $lines = [IO.File]::ReadAllLines($Example, [Text.Encoding]::UTF8)
  $lines = Set-TomlScalar $lines "persona" "dir" ('"' + $PersonaRel + '"')
  $lines = Set-TomlScalar $lines "web" "addr" ('"127.0.0.1:' + $WebPort + '"')
  $lines = Set-TomlScalar $lines "watch" "enabled" "false"
  $lines = Set-TomlScalar $lines "watch" "auto_start" "false"
  Write-Utf8 $Dest (($lines -join "`n") + "`n")
}

function Normalize-Path([string]$Path) {
  return ([IO.Path]::GetFullPath($Path)).TrimEnd('\').Replace('\', '/').ToLowerInvariant()
}

function Get-RelativePath([string]$BaseDir, [string]$Path) {
  $base = $BaseDir.TrimEnd('\')
  $full = $Path
  if ($full.StartsWith($base, [StringComparison]::OrdinalIgnoreCase)) {
    $full = $full.Substring($base.Length).TrimStart('\')
  }
  return ($full -replace '\\', '/')
}

function Assert-Package([string]$PackageDir, [string]$PackageZip, [string]$ExpectedVersion) {
  $actual = @()
  foreach ($file in @(Get-ChildItem -LiteralPath $PackageDir -Recurse -File)) {
    $actual += (Get-RelativePath $PackageDir $file.FullName)
  }
  $expected = @(
    "fishd.exe", "fishctl.exe", "README.md", "LICENSE", ".env.example",
    "MANIFEST.json", "SHA256SUMS", "start.bat", "start.ps1",
    "config/fishd.example.toml", "personas/README.md"
  )
  foreach ($rel in $actual) {
    if ($expected -contains $rel) { continue }
    if ($rel -match '^tools/bili-whale/[^/]+\.mjs$') { continue }
    Fail ("package contains unexpected file: " + $rel)
  }
  foreach ($rel in $expected) {
    if (-not ($actual -contains $rel)) { Fail ("package is missing required file: " + $rel) }
  }
  foreach ($rel in $actual) {
    if ($rel -match '(^|/)\.env$' -or $rel -match '(^|/)config/fishd\.toml$' -or
        $rel -match 'dafeiyu' -or $rel -match 'soul-memories' -or $rel -match 'viewers\.md') {
      Fail ("package contains private path: " + $rel)
    }
  }

  $sumPath = Join-Path $PackageDir "SHA256SUMS"
  if (-not (Test-Path -LiteralPath $sumPath)) { Fail "SHA256SUMS is missing" }
  foreach ($line in [IO.File]::ReadAllLines($sumPath, [Text.Encoding]::UTF8)) {
    if ([string]::IsNullOrWhiteSpace($line)) { continue }
    $parts = $line -split '  ', 2
    if ($parts.Count -ne 2) { Fail ("invalid SHA256SUMS line: " + $line) }
    $target = Join-Path $PackageDir $parts[1]
    if (-not (Test-Path -LiteralPath $target -PathType Leaf)) { Fail ("SHA256SUMS target missing: " + $parts[1]) }
    $hash = (Get-FileHash -LiteralPath $target -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($hash -ne $parts[0]) { Fail ("SHA256SUMS mismatch: " + $parts[1]) }
  }

  $versionOut = Join-Path $tmpRoot "package-version.out"
  $versionErr = Join-Path $tmpRoot "package-version.err"
  $versionRun = Invoke-Native (Join-Path $PackageDir "fishd.exe") @("version") $versionOut $versionErr
  $printed = $versionRun.Stdout.Trim()
  if ($versionRun.ExitCode -ne 0 -or $printed -ne $ExpectedVersion) {
    Fail ("fishd version mismatch: " + $printed + " " + $versionRun.Stderr)
  }

  $manifest = Get-Content -LiteralPath (Join-Path $PackageDir "MANIFEST.json") -Raw | ConvertFrom-Json
  if ($manifest.version -ne $ExpectedVersion) { Fail "MANIFEST version mismatch" }
  if (($manifest.git_commit -notmatch '^[0-9a-f]{40}$')) { Fail "MANIFEST git_commit is not a 40-char SHA" }
  if (-not (Test-Path -LiteralPath $PackageZip)) { Fail ("ZIP is missing: " + $PackageZip) }
}

function Invoke-Psql([string]$Bin, [int]$Port, [string]$Db, [string]$Sql) {
  $out = Join-Path $tmpRoot "psql.out"
  $err = Join-Path $tmpRoot "psql.err"
  $run = Invoke-Native (Join-Path $Bin "psql.exe") @(
    "-h", "127.0.0.1", "-p", "$Port", "-U", "postgres", "-d", $Db,
    "-tA", "-v", "ON_ERROR_STOP=1", "-c", $Sql
  ) $out $err
  if ($run.ExitCode -ne 0) {
    Fail ("psql failed: " + $run.Stderr.Trim())
  }
  return $run.Stdout.Trim()
}

function Start-TempPostgres([string]$Bin, [string]$Root, [int]$Port) {
  New-Item -ItemType Directory -Force -Path $Root | Out-Null
  $data = Join-Path $Root "pgdata"
  $initOut = Join-Path $Root "initdb.out.log"
  $initErr = Join-Path $Root "initdb.err.log"
  $init = Invoke-Native (Join-Path $Bin "initdb.exe") @("-D", $data, "-A", "trust", "-U", "postgres", "--encoding=UTF8", "--no-locale") $initOut $initErr
  if ($init.ExitCode -ne 0) { Fail ("initdb failed: " + $init.Stderr.Trim()) }
  $out = Join-Path $Root "postgres.out.log"
  $err = Join-Path $Root "postgres.err.log"
  $args = '-D "' + $data + '" -h 127.0.0.1 -p ' + $Port
  $proc = Start-Process -FilePath (Join-Path $Bin "postgres.exe") -ArgumentList $args -RedirectStandardOutput $out -RedirectStandardError $err -WindowStyle Hidden -PassThru
  $ready = $false
  for ($i = 0; $i -lt 80; $i++) {
    $proc.Refresh()
    if ($proc.HasExited) { break }
    $readyOut = Join-Path $Root "pg_isready.out"
    $readyErr = Join-Path $Root "pg_isready.err"
    $readyRun = Invoke-Native (Join-Path $Bin "pg_isready.exe") @("-h", "127.0.0.1", "-p", "$Port", "-U", "postgres", "-d", "postgres") $readyOut $readyErr
    if ($readyRun.ExitCode -eq 0) { $ready = $true; break }
    Start-Sleep -Milliseconds 300
  }
  if (-not $ready) {
    $tail = (Get-Content -LiteralPath $err -Tail 20 -ErrorAction SilentlyContinue | Out-String).Trim()
    Fail ("postgres did not become ready: " + $tail)
  }
  $pidFile = Join-Path $data "postmaster.pid"
  $pidLines = @(Get-Content -LiteralPath $pidFile -TotalCount 2)
  if ($pidLines.Count -lt 2) { Fail "postmaster.pid is incomplete" }
  if ($pidLines[0].Trim() -ne "$($proc.Id)") { Fail "postmaster.pid does not match the spawned postgres process" }
  if ((Normalize-Path $pidLines[1].Trim()) -ne (Normalize-Path $data)) {
    Fail "postmaster.pid data_directory does not match the spawned test cluster"
  }
  $identity = Invoke-Psql $Bin $Port "postgres" "SELECT current_setting('data_directory'), current_setting('port');"
  $identityParts = $identity -split '\|'
  if ($identityParts.Count -ne 2 -or
      (Normalize-Path $identityParts[0].Trim()) -ne (Normalize-Path $data) -or
      $identityParts[1].Trim() -ne "$Port") {
    Fail ("postgres identity mismatch: " + $identity)
  }
  return [pscustomobject]@{ Proc = $proc; Data = $data; Port = $Port; Bin = $Bin; Out = $out; Err = $err }
}

function Stop-TempPostgres() {
  if (-not $script:pg) { return }
  $pg = $script:pg
  $proc = Get-Process -Id $pg.Proc.Id -ErrorAction SilentlyContinue
  if (-not $proc) {
    $script:pgStopped = $true
    return
  }
  $pidFile = Join-Path $pg.Data "postmaster.pid"
  if (-not (Test-Path -LiteralPath $pidFile)) { Fail "refusing to stop postgres: postmaster.pid is missing" }
  $pidLines = @(Get-Content -LiteralPath $pidFile -TotalCount 2)
  if ($pidLines.Count -lt 2) { Fail "refusing to stop postgres: postmaster.pid is incomplete" }
  if ($pidLines[0].Trim() -ne "$($pg.Proc.Id)") { Fail "refusing to stop postgres: postmaster.pid mismatch" }
  if ((Normalize-Path $pidLines[1].Trim()) -ne (Normalize-Path $pg.Data)) {
    Fail "refusing to stop postgres: data_directory mismatch"
  }
  if ($proc.Path -ne (Join-Path $pg.Bin "postgres.exe")) { Fail "refusing to stop postgres: executable mismatch" }

  $stopOut = Join-Path $tmpRoot "pg_ctl_stop.out"
  $stopErr = Join-Path $tmpRoot "pg_ctl_stop.err"
  $stopRun = Invoke-Native (Join-Path $pg.Bin "pg_ctl.exe") @("stop", "-D", $pg.Data, "-m", "fast", "-w", "-t", "20") $stopOut $stopErr
  if ($stopRun.ExitCode -ne 0) {
    Write-Host "[smoke] WARN pg_ctl stop is sandbox-blocked; stopping the verified test cluster process directly" -ForegroundColor Yellow
    Stop-Process -Id $pg.Proc.Id -Force
  }
  $deadline = (Get-Date).AddSeconds(15)
  while ((Get-Process -Id $pg.Proc.Id -ErrorAction SilentlyContinue) -and (Get-Date) -lt $deadline) {
    Start-Sleep -Milliseconds 300
  }
  if (Get-Process -Id $pg.Proc.Id -ErrorAction SilentlyContinue) { Fail "postgres did not stop" }
  $script:pgStopped = $true
}

function Invoke-Runner([string]$Exe, [string]$Config, [string]$Cwd, [int]$Port, [string]$Label) {
  $fishdOut = Join-Path $tmpRoot ("runner-" + $Label + ".fishd.out.log")
  $fishdErr = Join-Path $tmpRoot ("runner-" + $Label + ".fishd.err.log")
  $runnerErrLog = Join-Path $tmpRoot ("runner-" + $Label + ".runner.err.log")
  $arguments = @(
    $runnerPath,
    "--exe", $Exe,
    "--config", $Config,
    "--cwd", $Cwd,
    "--port", "$Port",
    "--out", $fishdOut,
    "--err", $fishdErr,
    "--token-env", "FISH_OPERATOR_TOKEN"
  )
  $old = $ErrorActionPreference
  $ErrorActionPreference = "Continue"
  try {
    $output = & $pythonExe @arguments 2> $runnerErrLog
    $code = $LASTEXITCODE
  } finally {
    $ErrorActionPreference = $old
  }
  $text = (($output | Out-String).Trim())
  $runnerErr = ""
  if (Test-Path -LiteralPath $runnerErrLog) { $runnerErr = [IO.File]::ReadAllText($runnerErrLog).Trim() }
  $last = (($output | Select-Object -Last 1) | Out-String).Trim()
  if ($code -ne 0) {
    Fail ("runner failed (" + $Label + "): " + $text + " " + $runnerErr)
  }
  try {
    $result = $last | ConvertFrom-Json
  } catch {
    Fail ("runner returned non-JSON output (" + $Label + "): " + $text)
  }
  if (-not $result.healthz) { Fail ("healthz failed (" + $Label + ")") }
  if (-not $result.readyz) { Fail ("readyz failed (" + $Label + ")") }
  if (-not $result.login) { Fail ("panel login page failed (" + $Label + ")") }
  if ($result.shutdown_status -ne 200) { Fail ("shutdown endpoint failed (" + $Label + "): " + $result.shutdown_status) }
  if (-not $result.graceful) { Fail ("graceful shutdown failed (" + $Label + "): exit_code=" + $result.exit_code) }
  return $result
}

function Remove-SmokeTemp {
  $full = [IO.Path]::GetFullPath($tmpRoot)
  $guard = [IO.Path]::GetFullPath((Join-Path $repoRoot ".worktree-tmp"))
  if (-not $full.StartsWith($guard + [IO.Path]::DirectorySeparatorChar, [StringComparison]::OrdinalIgnoreCase)) {
    Fail "refusing to remove an unexpected smoke temp path"
  }
  if (Test-Path -LiteralPath $full) { Remove-Item -LiteralPath $full -Recurse -Force }
}

if (Test-Path -LiteralPath $tmpRoot) { Remove-Item -LiteralPath $tmpRoot -Recurse -Force }
New-Item -ItemType Directory -Force -Path $tmpRoot | Out-Null
$env:GOTMPDIR = Join-Path $repoRoot ".worktree-tmp\go"
$env:GOCACHE = Join-Path $repoRoot ".worktree-tmp\gocache"
New-Item -ItemType Directory -Force -Path $env:GOTMPDIR, $env:GOCACHE | Out-Null

$pgBin = $PgBin
if ([string]::IsNullOrWhiteSpace($pgBin)) {
  $candidates = @("C:\Program Files\PostgreSQL\17\bin", "C:\Program Files\PostgreSQL\17\bin")
  foreach ($candidate in $candidates) {
    if (Test-Path -LiteralPath (Join-Path $candidate "initdb.exe")) { $pgBin = $candidate; break }
  }
}
if ([string]::IsNullOrWhiteSpace($pgBin) -or -not (Test-Path -LiteralPath (Join-Path $pgBin "initdb.exe"))) {
  Fail "PostgreSQL 17 bin directory was not found; pass -PgBin."
}

try {
  Step ("building candidate " + $Version)
  $currentOut = ".worktree-tmp\dist-smoke\dist-current"
  $buildOut = Join-Path $tmpRoot "build-current.out"
  $buildErr = Join-Path $tmpRoot "build-current.err"
  $buildRun = Invoke-Native $psExe @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", $buildScript, "-Version", $Version, "-AllowDirty", "-OutputDir", $currentOut, "-Branch", "stage2.5/stable-release") $buildOut $buildErr
  Write-Host $buildRun.Stdout.TrimEnd()
  if ($buildRun.ExitCode -ne 0) { Fail ("candidate build failed: " + $buildRun.Stderr.Trim()) }
  Pass "candidate package build"

  Step ("building synthetic rollback " + $RollbackVersion)
  $rollbackOut = ".worktree-tmp\dist-smoke\dist-rollback"
  $rollbackOutLog = Join-Path $tmpRoot "build-rollback.out"
  $rollbackErrLog = Join-Path $tmpRoot "build-rollback.err"
  $rollbackRun = Invoke-Native $psExe @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", $buildScript, "-Version", $RollbackVersion, "-AllowDirty", "-OutputDir", $rollbackOut, "-Branch", "stage2.5/stable-release", "-SkipZip") $rollbackOutLog $rollbackErrLog
  Write-Host $rollbackRun.Stdout.TrimEnd()
  if ($rollbackRun.ExitCode -ne 0) { Fail ("rollback package build failed: " + $rollbackRun.Stderr.Trim()) }
  Pass "synthetic rollback package build"

  $pkg = Join-Path $tmpRoot ("dist-current\RaiseMyFish-" + $Version + "-windows-amd64")
  $zip = $pkg + ".zip"
  $rollbackPkg = Join-Path $tmpRoot ("dist-rollback\RaiseMyFish-" + $RollbackVersion + "-windows-amd64")
  Assert-Package $pkg $zip $Version
  Pass "package whitelist, version and SHA256SUMS"

  $install = Join-Path $tmpRoot "install"
  New-Item -ItemType Directory -Force -Path $install | Out-Null
  Expand-Archive -LiteralPath $zip -DestinationPath $install -Force
  if (-not (Test-Path -LiteralPath (Join-Path $install "fishd.exe"))) { Fail "ZIP extraction is incomplete" }
  Pass "ZIP extraction"

  $pgPort = Get-FreePort
  $webPort = Get-FreePort
  $script:pg = Start-TempPostgres $pgBin (Join-Path $tmpRoot "postgres") $pgPort
  $createdbOut = Join-Path $tmpRoot "createdb.out"
  $createdbErr = Join-Path $tmpRoot "createdb.err"
  $createdbRun = Invoke-Native (Join-Path $pgBin "createdb.exe") @("-h", "127.0.0.1", "-p", "$pgPort", "-U", "postgres", "rmf_dist_smoke_test") $createdbOut $createdbErr
  if ($createdbRun.ExitCode -ne 0) { Fail ("createdb failed: " + $createdbRun.Stderr.Trim()) }
  $null = Invoke-Psql $pgBin $pgPort "rmf_dist_smoke_test" "CREATE EXTENSION IF NOT EXISTS vector; CREATE EXTENSION IF NOT EXISTS pg_trgm;"
  Pass ("isolated native PG17 cluster on 127.0.0.1:" + $pgPort)

  foreach ($item in @(Get-ChildItem env:FISH_* -ErrorAction SilentlyContinue)) {
    Remove-Item -LiteralPath ("Env:" + $item.Name) -ErrorAction SilentlyContinue
  }
  $dsn = "postgres://postgres@127.0.0.1:" + $pgPort + "/rmf_dist_smoke_test?sslmode=disable"
  $token = "stage2.5-smoke-token"
  $env:FISH_REFACTOR_DSN = $dsn
  $env:FISH_OPERATOR_TOKEN = $token

  $installCfg = Join-Path $install "config\fishd.toml"
  $installPersona = Join-Path $install "personas\synthetic"
  New-SyntheticPersona $installPersona
  New-SyntheticConfig (Join-Path $install "config\fishd.example.toml") $installCfg "personas/synthetic" $webPort
  Write-Utf8 (Join-Path $install ".env") ("FISH_REFACTOR_DSN=" + $dsn + "`nFISH_OPERATOR_TOKEN=" + $token + "`n")

  Step "fresh install check-only"
  Remove-Item Env:FISH_REFACTOR_DSN, Env:FISH_OPERATOR_TOKEN -ErrorAction SilentlyContinue
  $checkOut = Join-Path $tmpRoot "install-check.out"
  $checkErr = Join-Path $tmpRoot "install-check.err"
  $checkRun = Invoke-Native (Join-Path $install "start.bat") @("-CheckOnly") $checkOut $checkErr
  if ($checkRun.ExitCode -ne 0) {
    Fail ("start.bat -CheckOnly failed: " + $checkRun.Stdout.Trim() + " " + $checkRun.Stderr.Trim())
  }
  if ($checkRun.Stdout -notmatch [regex]::Escape($Version)) { Fail "check-only output does not contain the version" }
  Pass "fresh install check-only (start.bat + .env)"

  $env:FISH_REFACTOR_DSN = $dsn
  $env:FISH_OPERATOR_TOKEN = $token
  $installFishd = Join-Path $install "fishd.exe"
  $migrateOut = Join-Path $tmpRoot "migrate.out"
  $migrateErr = Join-Path $tmpRoot "migrate.err"
  $migrate1 = Invoke-Native $installFishd @("-config", $installCfg, "migrate") $migrateOut $migrateErr
  Write-Host $migrate1.Stdout.TrimEnd()
  if ($migrate1.ExitCode -ne 0) { Fail ("first migrate failed: " + $migrate1.Stderr.Trim()) }
  $migrate2 = Invoke-Native $installFishd @("-config", $installCfg, "migrate") $migrateOut $migrateErr
  Write-Host $migrate2.Stdout.TrimEnd()
  if ($migrate2.ExitCode -ne 0) { Fail ("second migrate failed: " + $migrate2.Stderr.Trim()) }
  $migrationCount = Invoke-Psql $pgBin $pgPort "rmf_dist_smoke_test" "SELECT count(*) FROM refactor_schema_migrations;"
  if ($migrationCount -ne "10") { Fail ("unexpected migration count: " + $migrationCount) }
  Pass "migrate is idempotent (10 migrations)"

  $currentResult = Invoke-Runner $installFishd $installCfg $install $webPort "fresh-install"
  Pass ("fresh install health and graceful shutdown (exit=" + $currentResult.exit_code + ")")

  Step "versioned stable root and upgrade/rollback"
  $stable = Join-Path $tmpRoot "stable"
  foreach ($dir in @("app\$Version", "app\$RollbackVersion", "config", "personas", "data", "logs", "state", "tmp")) {
    New-Item -ItemType Directory -Force -Path (Join-Path $stable $dir) | Out-Null
  }
  Copy-Item -LiteralPath (Join-Path $pkg "fishd.exe") -Destination (Join-Path $stable ("app\" + $Version + "\fishd.exe")) -Force
  Copy-Item -LiteralPath (Join-Path $pkg "fishctl.exe") -Destination (Join-Path $stable ("app\" + $Version + "\fishctl.exe")) -Force
  Copy-Item -LiteralPath (Join-Path $rollbackPkg "fishd.exe") -Destination (Join-Path $stable ("app\" + $RollbackVersion + "\fishd.exe")) -Force
  Copy-Item -LiteralPath (Join-Path $rollbackPkg "fishctl.exe") -Destination (Join-Path $stable ("app\" + $RollbackVersion + "\fishctl.exe")) -Force
  Copy-Item -LiteralPath (Join-Path $install "start.ps1") -Destination (Join-Path $stable "start.ps1") -Force
  Copy-Item -LiteralPath (Join-Path $install "start.bat") -Destination (Join-Path $stable "start.bat") -Force
  Copy-Item -LiteralPath $installPersona -Destination (Join-Path $stable "personas\synthetic") -Recurse -Force
  $stableCfg = Join-Path $stable "config\fishd.toml"
  New-SyntheticConfig (Join-Path $install "config\fishd.example.toml") $stableCfg "personas/synthetic" $webPort
  Write-Utf8 (Join-Path $stable "data\synthetic-marker.txt") "stage2.5-synthetic-marker`n"
  $null = Invoke-Psql $pgBin $pgPort "rmf_dist_smoke_test" "CREATE TABLE IF NOT EXISTS stage25_smoke_marker(id int primary key, note text); INSERT INTO stage25_smoke_marker(id,note) VALUES (1,'synthetic-marker') ON CONFLICT (id) DO NOTHING;"

  $setCurrent = Invoke-StartScript -Root $stable -SetVersion $Version -Label "set-current"
  if ($setCurrent.ExitCode -ne 0) { Fail ("SetVersion current failed: " + $setCurrent.Stderr.Trim()) }
  $pointer = ([IO.File]::ReadAllText((Join-Path $stable "current.txt"), [Text.Encoding]::UTF8)).Trim()
  if ($pointer -ne $Version) { Fail ("current.txt mismatch: " + $pointer) }
  $stableCheck = Invoke-StartScript -Root $stable -CheckOnly -Label "check-current"
  if ($stableCheck.ExitCode -ne 0) { Fail ("stable check-only failed: " + $stableCheck.Stdout.Trim() + " " + $stableCheck.Stderr.Trim()) }
  if ($stableCheck.Stdout -notmatch [regex]::Escape($Version)) { Fail "stable check-only output does not contain the version" }
  Pass "versioned pointer and check-only"

  $null = Invoke-Runner (Join-Path $stable ("app\" + $Version + "\fishd.exe")) $stableCfg $stable $webPort "upgrade-current"
  $dbState = Invoke-Psql $pgBin $pgPort "rmf_dist_smoke_test" "SELECT (SELECT count(*) FROM refactor_schema_migrations) || '|' || (SELECT note FROM stage25_smoke_marker WHERE id=1);"
  if ($dbState -ne "10|synthetic-marker") { Fail ("DB state changed after upgrade: " + $dbState) }
  Pass "upgrade health and DB state"

  $setRollback = Invoke-StartScript -Root $stable -SetVersion $RollbackVersion -Label "set-rollback"
  if ($setRollback.ExitCode -ne 0) { Fail ("SetVersion rollback failed: " + $setRollback.Stderr.Trim()) }
  $pointer = ([IO.File]::ReadAllText((Join-Path $stable "current.txt"), [Text.Encoding]::UTF8)).Trim()
  if ($pointer -ne $RollbackVersion) { Fail ("rollback current.txt mismatch: " + $pointer) }
  $rollbackVersionOut = Join-Path $tmpRoot "rollback-version.out"
  $rollbackVersionErr = Join-Path $tmpRoot "rollback-version.err"
  $rollbackVersionRun = Invoke-Native (Join-Path $stable ("app\" + $RollbackVersion + "\fishd.exe")) @("version") $rollbackVersionOut $rollbackVersionErr
  $rollbackVersionText = $rollbackVersionRun.Stdout.Trim()
  if ($rollbackVersionRun.ExitCode -ne 0 -or $rollbackVersionText -ne $RollbackVersion) {
    Fail ("rollback binary version mismatch: " + $rollbackVersionText + " " + $rollbackVersionRun.Stderr.Trim())
  }
  $null = Invoke-Runner (Join-Path $stable ("app\" + $RollbackVersion + "\fishd.exe")) $stableCfg $stable $webPort "rollback"
  $dbState = Invoke-Psql $pgBin $pgPort "rmf_dist_smoke_test" "SELECT (SELECT count(*) FROM refactor_schema_migrations) || '|' || (SELECT note FROM stage25_smoke_marker WHERE id=1);"
  if ($dbState -ne "10|synthetic-marker") { Fail ("DB state changed after rollback: " + $dbState) }
  if (([IO.File]::ReadAllText((Join-Path $stable "data\synthetic-marker.txt"))).Trim() -ne "stage2.5-synthetic-marker") {
    Fail "synthetic data marker was lost during rollback"
  }
  Pass "rollback health and synthetic data persistence"

  $setBack = Invoke-StartScript -Root $stable -SetVersion $Version -Label "set-back"
  if ($setBack.ExitCode -ne 0) { Fail ("SetVersion upgrade-back failed: " + $setBack.Stderr.Trim()) }
  $null = Invoke-Runner (Join-Path $stable ("app\" + $Version + "\fishd.exe")) $stableCfg $stable $webPort "upgrade-back"
  $dbState = Invoke-Psql $pgBin $pgPort "rmf_dist_smoke_test" "SELECT (SELECT count(*) FROM refactor_schema_migrations) || '|' || (SELECT note FROM stage25_smoke_marker WHERE id=1);"
  if ($dbState -ne "10|synthetic-marker") { Fail ("DB state changed after upgrade-back: " + $dbState) }
  Pass "upgrade-back health and DB state"

  Write-Host ("[smoke] SUMMARY " + $script:passed + " checks passed") -ForegroundColor Green
  exit 0
} catch {
  $script:failed = $true
  Write-Host ("[smoke] ERROR " + $_.Exception.Message) -ForegroundColor Red
  exit 1
} finally {
  Set-Location -LiteralPath $repoRoot
  try {
    Stop-TempPostgres
  } catch {
    $script:failed = $true
    Write-Host ("[smoke] WARN postgres cleanup failed: " + $_.Exception.Message) -ForegroundColor Yellow
  }
  if ($script:failed -or $Keep) {
    Write-Host ("[smoke] temp retained: " + $tmpRoot) -ForegroundColor Yellow
  } elseif ($script:pgStopped) {
    try { Remove-SmokeTemp } catch { Write-Host ("[smoke] WARN temp cleanup failed: " + $_.Exception.Message) -ForegroundColor Yellow }
  }
}
