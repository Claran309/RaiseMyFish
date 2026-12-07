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

function New-SyntheticConfigSingleQuoted([string]$Example, [string]$Dest, [int]$WebPort) {
  $lines = [IO.File]::ReadAllLines($Example, [Text.Encoding]::UTF8)
  $lines = Set-TomlScalar $lines "persona" "dir" "'personas/synthetic'"
  $lines = Set-TomlScalar $lines "web" "addr" ("':" + $WebPort + "'")
  $lines = Set-TomlScalar $lines "channels.live" "script_path" "'tools/bili-whale/danmaku-await.mjs'"
  $lines = Set-TomlScalar $lines "channels.live" "send_script_path" "'tools/bili-whale/danmaku.mjs'"
  $lines = Set-TomlScalar $lines "watch" "enabled" "false"
  $lines = Set-TomlScalar $lines "watch" "auto_start" "false"
  Write-Utf8 $Dest (($lines -join "`n") + "`n")
}

function New-SyntheticConfigEscaped([string]$Example, [string]$Dest, [int]$WebPort) {
  $lines = [IO.File]::ReadAllLines($Example, [Text.Encoding]::UTF8)
  $lines = Set-TomlScalar $lines "persona" "dir" '"personas\\synthetic"'
  $lines = Set-TomlScalar $lines "web" "addr" ('"127.0.0.1:' + $WebPort + '"')
  $lines = Set-TomlScalar $lines "channels.live" "script_path" '"tools\\bili-whale\\danmaku-await.mjs"'
  $lines = Set-TomlScalar $lines "channels.live" "send_script_path" '"tools\\bili-whale\\danmaku.mjs"'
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
    "RUNTIME.json", "MANIFEST.json", "SHA256SUMS", "start.bat", "start.ps1",
    "config/fishd.example.toml", "personas/README.md", "tools/bili-whale/LICENSE"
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
  $ctlVersionOut = Join-Path $tmpRoot "package-fishctl-version.out"
  $ctlVersionErr = Join-Path $tmpRoot "package-fishctl-version.err"
  $ctlVersionRun = Invoke-Native (Join-Path $PackageDir "fishctl.exe") @("version") $ctlVersionOut $ctlVersionErr
  $ctlPrinted = $ctlVersionRun.Stdout.Trim()
  if ($ctlVersionRun.ExitCode -ne 0 -or $ctlPrinted -ne $ExpectedVersion) {
    Fail ("fishctl version mismatch: expected " + $ExpectedVersion + " got " + $ctlPrinted + " " + $ctlVersionRun.Stderr)
  }

  $manifest = Get-Content -LiteralPath (Join-Path $PackageDir "MANIFEST.json") -Raw | ConvertFrom-Json
  if ($manifest.version -ne $ExpectedVersion) { Fail "MANIFEST version mismatch" }
  if (($manifest.git_commit -notmatch '^[0-9a-f]{40}$')) { Fail "MANIFEST git_commit is not a 40-char SHA" }
  if ($manifest.file_count -ne ($actual.Count - 2)) { Fail "MANIFEST file_count does not match payload files" }
  if (-not (Test-Path -LiteralPath $PackageZip)) { Fail ("ZIP is missing: " + $PackageZip) }

  $runtimePath = Join-Path $PackageDir "RUNTIME.json"
  if (-not (Test-Path -LiteralPath $runtimePath)) { Fail "RUNTIME.json is missing" }
  $runtime = Get-Content -LiteralPath $runtimePath -Raw | ConvertFrom-Json
  if ($runtime.version -ne $ExpectedVersion) { Fail "RUNTIME version mismatch" }
  if ($runtime.git_commit -ne $manifest.git_commit) { Fail "RUNTIME git_commit does not match MANIFEST" }
  $fishdHash = (Get-FileHash -LiteralPath (Join-Path $PackageDir "fishd.exe") -Algorithm SHA256).Hash.ToLowerInvariant()
  $fishctlHash = (Get-FileHash -LiteralPath (Join-Path $PackageDir "fishctl.exe") -Algorithm SHA256).Hash.ToLowerInvariant()
  $licenseHash = (Get-FileHash -LiteralPath (Join-Path $PackageDir "tools\bili-whale\LICENSE") -Algorithm SHA256).Hash.ToLowerInvariant()
  if ($runtime.fishd_sha256 -ne $fishdHash) { Fail "RUNTIME fishd hash mismatch" }
  if ($runtime.fishctl_sha256 -ne $fishctlHash) { Fail "RUNTIME fishctl hash mismatch" }
  if ($runtime.live_license_sha256 -ne $licenseHash) { Fail "RUNTIME third-party license hash mismatch" }
  $scriptCount = 0
  foreach ($property in $runtime.live_scripts.PSObject.Properties) {
    $scriptCount++
    $rel = $property.Name
    if ($rel -notmatch '^tools/bili-whale/[^/]+\.mjs$') { Fail ("RUNTIME unsupported live script path: " + $rel) }
    $scriptPath = Join-Path $PackageDir ($rel -replace '/', '\')
    if (-not (Test-Path -LiteralPath $scriptPath -PathType Leaf)) { Fail ("RUNTIME live script missing: " + $rel) }
    $hash = (Get-FileHash -LiteralPath $scriptPath -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($hash -ne ([string]$property.Value).ToLowerInvariant()) { Fail ("RUNTIME live script hash mismatch: " + $rel) }
  }
  if ($scriptCount -lt 4) { Fail "RUNTIME live script manifest is incomplete" }
}

function Invoke-Psql([string]$Bin, [int]$Port, [string]$Db, [string]$Sql) {
  $out = Join-Path $tmpRoot "psql.out"
  $err = Join-Path $tmpRoot "psql.err"
  $run = Invoke-Native (Join-Path $Bin "psql.exe") @(
    "-h", "127.0.0.1", "-p", "$Port", "-U", "postgres", "-d", $Db,
    "-tA", "-v", "ON_ERROR_STOP=1", "-c", $Sql
  ) $out $err
  if ($run.ExitCode -ne 0) {
    throw ("psql failed: " + $run.Stderr.Trim())
  }
  return $run.Stdout.Trim()
}

function Test-ReparsePoint([string]$Path) {
  if (-not (Test-Path -LiteralPath $Path)) { return $false }
  $attrs = [IO.File]::GetAttributes($Path)
  return (($attrs -band [IO.FileAttributes]::ReparsePoint) -ne 0)
}

function Assert-SafeTempPath([string]$Base, [string]$Target) {
  $baseFull = [IO.Path]::GetFullPath($Base).TrimEnd('\')
  $targetFull = [IO.Path]::GetFullPath($Target).TrimEnd('\')
  if ($targetFull -ne $baseFull -and
      -not $targetFull.StartsWith($baseFull + '\', [StringComparison]::OrdinalIgnoreCase)) {
    throw ("path escapes the smoke temp root: " + $targetFull)
  }
  if (Test-ReparsePoint $baseFull) {
    throw ("refusing to use a reparse point base: " + $baseFull)
  }
  if ($targetFull.Length -gt $baseFull.Length) {
    $relative = $targetFull.Substring($baseFull.Length).TrimStart('\')
    $current = $baseFull
    foreach ($segment in ($relative -split '\\')) {
      $current = Join-Path $current $segment
      if (Test-ReparsePoint $current) {
        throw ("refusing to traverse a reparse point in the smoke temp path: " + $current)
      }
    }
  }
}

function Get-ProcessCommandLine([int]$ProcessId) {
  try {
    $cim = Get-CimInstance Win32_Process -Filter "ProcessId=$ProcessId" -ErrorAction Stop
    if ($cim -and -not [string]::IsNullOrWhiteSpace([string]$cim.CommandLine)) {
      return [pscustomobject]@{ Available = $true; CommandLine = [string]$cim.CommandLine }
    }
  } catch {
    return [pscustomobject]@{ Available = $false; CommandLine = ""; Error = $_.Exception.Message }
  }
  return [pscustomobject]@{ Available = $false; CommandLine = ""; Error = "command line unavailable" }
}

function Test-PostgresIdentity {
  param(
    [object]$Pg,
    [switch]$ForStart
  )
  $result = [ordered]@{
    Ok                   = $false
    Reason               = ""
    PsqlVerified         = $false
    CommandLineAvailable = $false
    CommandLineVerified  = $false
    Warnings             = @()
  }
  $proc = Get-Process -Id $Pg.Pid -ErrorAction SilentlyContinue
  if (-not $proc) {
    $result.Reason = "process not found"
    return [pscustomobject]$result
  }
  try {
    $actualExe = [IO.Path]::GetFullPath($proc.Path)
    $expectedExe = [IO.Path]::GetFullPath((Join-Path $Pg.Bin "postgres.exe"))
    if ($actualExe -ne $expectedExe) {
      $result.Reason = "executable mismatch"
      return [pscustomobject]$result
    }
    $ticks = $proc.StartTime.ToUniversalTime().Ticks
    if ([Math]::Abs($ticks - $Pg.StartTicks) -gt (5 * [TimeSpan]::TicksPerSecond)) {
      $result.Reason = "process start time mismatch"
      return [pscustomobject]$result
    }
  } catch {
    $result.Reason = "process identity query failed: " + $_.Exception.Message
    return [pscustomobject]$result
  }

  $pidFile = Join-Path $Pg.Data "postmaster.pid"
  if (-not (Test-Path -LiteralPath $pidFile)) {
    $result.Reason = "postmaster.pid is missing"
    return [pscustomobject]$result
  }
  $pidLines = @(Get-Content -LiteralPath $pidFile -TotalCount 4)
  if ($pidLines.Count -lt 4) {
    $result.Reason = "postmaster.pid is incomplete"
    return [pscustomobject]$result
  }
  if ($pidLines[0].Trim() -ne "$($Pg.Pid)") {
    $result.Reason = "postmaster.pid PID mismatch"
    return [pscustomobject]$result
  }
  if ((Normalize-Path $pidLines[1].Trim()) -ne (Normalize-Path $Pg.Data)) {
    $result.Reason = "postmaster.pid data_directory mismatch"
    return [pscustomobject]$result
  }
  if ($pidLines[3].Trim() -ne "$($Pg.Port)") {
    $result.Reason = "postmaster.pid port mismatch"
    return [pscustomobject]$result
  }

  try {
    $identity = Invoke-Psql $Pg.Bin $Pg.Port "postgres" "SELECT current_setting('data_directory'), current_setting('port');"
    $identityParts = $identity -split '\|'
    if ($identityParts.Count -ne 2 -or
        (Normalize-Path $identityParts[0].Trim()) -ne (Normalize-Path $Pg.Data) -or
        $identityParts[1].Trim() -ne "$($Pg.Port)") {
      $result.Reason = "postgres responder identity mismatch: " + $identity
      return [pscustomobject]$result
    }
    $result.PsqlVerified = $true
  } catch {
    if ($ForStart) {
      $result.Reason = "postgres responder identity query failed: " + $_.Exception.Message
      return [pscustomobject]$result
    }
    $result.Warnings += "psql identity unavailable during stop: " + $_.Exception.Message
  }

  $command = Get-ProcessCommandLine $Pg.Pid
  $result.CommandLineAvailable = $command.Available
  if ($command.Available) {
    $dataArgs = [regex]::Matches($command.CommandLine, '(?i)(?:^|\s)-D\s+(?:"([^"]+)"|(\S+))')
    if ($dataArgs.Count -ne 1) {
      $result.Reason = "postgres command line -D is missing or duplicated"
      return [pscustomobject]$result
    }
    if ($dataArgs[0].Groups[1].Success) {
      $dataArg = $dataArgs[0].Groups[1].Value
    } else {
      $dataArg = $dataArgs[0].Groups[2].Value
    }
    if ((Normalize-Path $dataArg) -ne (Normalize-Path $Pg.Data)) {
      $result.Reason = "postgres command line -D data_directory mismatch"
      return [pscustomobject]$result
    }
    $result.CommandLineVerified = $true
  } else {
    $result.Warnings += "command line unavailable; relying on PID/data_directory/executable/start time/port checks"
  }

  $result.Ok = $true
  return [pscustomobject]$result
}

function Start-TempPostgres([string]$Bin, [string]$Root, [int]$Port) {
  New-Item -ItemType Directory -Force -Path $Root | Out-Null
  Assert-SafeTempPath $tmpRoot $Root
  $data = Join-Path $Root "pgdata"
  Assert-SafeTempPath $Root $data
  $initOut = Join-Path $Root "initdb.out.log"
  $initErr = Join-Path $Root "initdb.err.log"
  $init = Invoke-Native (Join-Path $Bin "initdb.exe") @("-D", $data, "-A", "trust", "-U", "postgres", "--encoding=UTF8", "--no-locale") $initOut $initErr
  if ($init.ExitCode -ne 0) { throw ("initdb failed: " + $init.Stderr.Trim()) }
  $out = Join-Path $Root "postgres.out.log"
  $err = Join-Path $Root "postgres.err.log"
  $args = '-D "' + $data + '" -h 127.0.0.1 -p ' + $Port
  $proc = Start-Process -FilePath (Join-Path $Bin "postgres.exe") -ArgumentList $args -RedirectStandardOutput $out -RedirectStandardError $err -WindowStyle Hidden -PassThru
  $script:pg = [pscustomobject]@{
    Pid       = $proc.Id
    Proc      = $proc
    Data      = $data
    Port      = $Port
    Bin       = $Bin
    StartTicks = $proc.StartTime.ToUniversalTime().Ticks
    Out       = $out
    Err       = $err
  }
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
    throw ("postgres did not become ready: " + $tail)
  }
  $identity = Test-PostgresIdentity $script:pg -ForStart
  if (-not $identity.Ok) {
    throw ("postgres identity verification failed: " + $identity.Reason)
  }
  return $script:pg
}

function Stop-TempPostgres() {
  if (-not $script:pg) {
    $script:pgStopped = $true
    return
  }
  $pg = $script:pg
  $proc = Get-Process -Id $pg.Pid -ErrorAction SilentlyContinue
  if (-not $proc) {
    $script:pgStopped = $true
    return
  }
  $identity = Test-PostgresIdentity $pg -ForStop
  if (-not $identity.Ok) {
    throw ("refusing to stop postgres: " + $identity.Reason)
  }
  foreach ($warning in $identity.Warnings) {
    Write-Host ("[smoke] WARN " + $warning) -ForegroundColor Yellow
  }

  $stopOut = Join-Path $tmpRoot "pg_ctl_stop.out"
  $stopErr = Join-Path $tmpRoot "pg_ctl_stop.err"
  $stopRun = Invoke-Native (Join-Path $pg.Bin "pg_ctl.exe") @("stop", "-D", $pg.Data, "-m", "fast", "-w", "-t", "20") $stopOut $stopErr
  if ($stopRun.ExitCode -ne 0) {
    Write-Host "[smoke] WARN pg_ctl stop is sandbox-blocked; stopping the verified test cluster process directly" -ForegroundColor Yellow
    Stop-Process -Id $pg.Pid -Force
  }
  $deadline = (Get-Date).AddSeconds(15)
  while ((Get-Process -Id $pg.Pid -ErrorAction SilentlyContinue) -and (Get-Date) -lt $deadline) {
    Start-Sleep -Milliseconds 300
  }
  if (Get-Process -Id $pg.Pid -ErrorAction SilentlyContinue) {
    throw "postgres did not stop"
  }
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
  Assert-SafeTempPath $guard $full
  for ($i = 0; $i -lt 8; $i++) {
    if (-not (Test-Path -LiteralPath $full)) { return }
    try {
      Remove-Item -LiteralPath $full -Recurse -Force -ErrorAction Stop
      return
    } catch {
      Start-Sleep -Seconds 1
    }
  }
  throw ("could not remove smoke temp path: " + $full)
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
  Write-Utf8 (Join-Path $install ".env") ('FISH_REFACTOR_DSN="' + $dsn + '"' + "`nFISH_OPERATOR_TOKEN='" + $token + "'`n")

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
  foreach ($dir in @("app\$Version", "app\$RollbackVersion", "config", "personas", "tools\bili-whale", "data", "logs", "state", "tmp")) {
    New-Item -ItemType Directory -Force -Path (Join-Path $stable $dir) | Out-Null
  }
  Copy-Item -LiteralPath (Join-Path $pkg "fishd.exe") -Destination (Join-Path $stable ("app\" + $Version + "\fishd.exe")) -Force
  Copy-Item -LiteralPath (Join-Path $pkg "fishctl.exe") -Destination (Join-Path $stable ("app\" + $Version + "\fishctl.exe")) -Force
  Copy-Item -LiteralPath (Join-Path $pkg "RUNTIME.json") -Destination (Join-Path $stable ("app\" + $Version + "\RUNTIME.json")) -Force
  Copy-Item -LiteralPath (Join-Path $rollbackPkg "fishd.exe") -Destination (Join-Path $stable ("app\" + $RollbackVersion + "\fishd.exe")) -Force
  Copy-Item -LiteralPath (Join-Path $rollbackPkg "fishctl.exe") -Destination (Join-Path $stable ("app\" + $RollbackVersion + "\fishctl.exe")) -Force
  Copy-Item -LiteralPath (Join-Path $rollbackPkg "RUNTIME.json") -Destination (Join-Path $stable ("app\" + $RollbackVersion + "\RUNTIME.json")) -Force
  Copy-Item -Path (Join-Path $pkg "tools\bili-whale\*") -Destination (Join-Path $stable "tools\bili-whale") -Recurse -Force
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

  # F4: single-quoted TOML paths and an empty listen host must resolve to loopback.
  $stableCfgBackup = [IO.File]::ReadAllText($stableCfg, [Text.Encoding]::UTF8)
  try {
    New-SyntheticConfigSingleQuoted (Join-Path $install "config\fishd.example.toml") $stableCfg $webPort
    $singleCheck = Invoke-StartScript -Root $stable -CheckOnly -Label "check-single-quoted"
    if ($singleCheck.ExitCode -ne 0) {
      Fail ("single-quoted config check failed: " + $singleCheck.Stdout.Trim() + " " + $singleCheck.Stderr.Trim())
    }
    if ($singleCheck.Stdout -notmatch [regex]::Escape("127.0.0.1:" + $webPort)) {
      Fail "empty listen host did not resolve to 127.0.0.1 in check-only output"
    }
    $null = Invoke-Runner (Join-Path $stable ("app\" + $Version + "\fishd.exe")) $stableCfg $stable $webPort "single-quoted"
    Pass "single-quoted TOML paths, empty listen host and actual health"

    New-SyntheticConfigEscaped (Join-Path $install "config\fishd.example.toml") $stableCfg $webPort
    $escapedCheck = Invoke-StartScript -Root $stable -CheckOnly -Label "check-escaped"
    if ($escapedCheck.ExitCode -ne 0) {
      Fail ("escaped TOML config check failed: " + $escapedCheck.Stdout.Trim() + " " + $escapedCheck.Stderr.Trim())
    }
    Pass "double-quoted TOML escape handling"
  } finally {
    [IO.File]::WriteAllText($stableCfg, $stableCfgBackup, [Text.UTF8Encoding]::new($false))
  }

  # F2: live script hashes must match the current version RUNTIME.json.
  $toolFile = Join-Path $stable "tools\bili-whale\danmaku.mjs"
  $toolBytes = [IO.File]::ReadAllBytes($toolFile)
  try {
    $mutated = New-Object byte[] ($toolBytes.Length + 1)
    [Array]::Copy($toolBytes, $mutated, $toolBytes.Length)
    $mutated[$toolBytes.Length] = 10
    [IO.File]::WriteAllBytes($toolFile, $mutated)
    $badScript = Invoke-StartScript -Root $stable -CheckOnly -Label "check-script-mismatch"
    if ($badScript.ExitCode -eq 0) { Fail "start.ps1 accepted a mismatched live script" }
    Pass "live script hash mismatch rejected"
  } finally {
    [IO.File]::WriteAllBytes($toolFile, $toolBytes)
  }
  $restoredCheck = Invoke-StartScript -Root $stable -CheckOnly -Label "check-script-restored"
  if ($restoredCheck.ExitCode -ne 0) {
    Fail ("live script restore check failed: " + $restoredCheck.Stdout.Trim() + " " + $restoredCheck.Stderr.Trim())
  }

  # F2: switching versions must not silently pair a version with mismatched tools.
  $rollbackRuntime = Join-Path $stable ("app\" + $RollbackVersion + "\RUNTIME.json")
  $rollbackRuntimeBackup = [IO.File]::ReadAllText($rollbackRuntime, [Text.Encoding]::UTF8)
  try {
    $runtimeObject = $rollbackRuntimeBackup | ConvertFrom-Json
    $firstKey = @($runtimeObject.live_scripts.PSObject.Properties)[0].Name
    $runtimeObject.live_scripts.PSObject.Properties[$firstKey].Value = ('0' * 64)
    [IO.File]::WriteAllText($rollbackRuntime, (($runtimeObject | ConvertTo-Json -Depth 6) + "`n"), [Text.UTF8Encoding]::new($false))
    $badSwitch = Invoke-StartScript -Root $stable -SetVersion $RollbackVersion -Label "set-bad-runtime"
    if ($badSwitch.ExitCode -eq 0) { Fail "SetVersion accepted a mismatched live runtime" }
    $pointer = ([IO.File]::ReadAllText((Join-Path $stable "current.txt"), [Text.Encoding]::UTF8)).Trim()
    if ($pointer -ne $Version) { Fail ("SetVersion changed current.txt despite a mismatched runtime: " + $pointer) }
    Pass "version switch rejects mismatched runtime"
  } finally {
    [IO.File]::WriteAllText($rollbackRuntime, $rollbackRuntimeBackup, [Text.UTF8Encoding]::new($false))
  }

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
