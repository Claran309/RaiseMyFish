# Stage 2.5 stable package smoke test (ASCII-safe for PowerShell 5.1+).
# Builds the candidate package, verifies the whitelist/version/hashes, then
# exercises a fresh install and a versioned upgrade/rollback against an
# isolated native PostgreSQL 17 cluster with synthetic data only.
param(
  [string]$Version = "v2.0.3-rc.1",
  [string]$RollbackVersion = "v2.0.2-synthetic",
  [string]$PgBin = "",
  [switch]$Keep,
  [switch]$SecuritySelfTest
)
$ErrorActionPreference = "Stop"

$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$tmpRoot = Join-Path $repoRoot ".worktree-tmp\dist-smoke"
$psExe = (Get-Command powershell -CommandType Application -ErrorAction Stop | Select-Object -First 1).Source
$runnerPath = Join-Path $PSScriptRoot "dist-smoke-runner.py"
$buildScript = Join-Path $PSScriptRoot "build-dist.ps1"

$script:passed = 0
$script:failed = $false
$script:bodyOk = $false
$script:pg = $null
$script:pgStopped = $false
$script:cleanupErrors = @()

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

function Get-SmokeExitCode([bool]$BodyOk, [string[]]$CleanupErrors) {
  if ($BodyOk -and @($CleanupErrors).Count -eq 0) { return 0 }
  return 1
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

function Get-PgCimInfo([int]$ProcessId) {
  try {
    $cim = Get-CimInstance Win32_Process -Filter "ProcessId=$ProcessId" -ErrorAction Stop
    if (-not $cim) {
      return [pscustomobject]@{ Available = $false; Error = "CIM returned no process row" }
    }
    return [pscustomobject]@{
      Available      = $true
      ExecutablePath = [string]$cim.ExecutablePath
      CreationDate   = $cim.CreationDate
      CommandLine    = [string]$cim.CommandLine
      Error          = ""
    }
  } catch {
    return [pscustomobject]@{ Available = $false; Error = $_.Exception.Message }
  }
}

function Get-PgOwnershipState {
  param(
    [object]$Pg,
    [scriptblock]$CimProvider = $null
  )
  $result = [ordered]@{
    State               = "unverified"
    Reason              = ""
    Pid                 = 0
    CimAvailable        = $false
    CommandLineVerified = $false
  }
  if (-not $Pg -or -not $Pg.Proc) {
    $result.Reason = "no pinned process handle"
    return [pscustomobject]$result
  }
  try {
    $Pg.Proc.Refresh()
  } catch {
    $result.Reason = "pinned process handle refresh failed: " + $_.Exception.Message
    return [pscustomobject]$result
  }
  if ($Pg.Proc.HasExited) {
    $result.State = "not_running"
    $result.Reason = "process handle has exited"
    return [pscustomobject]$result
  }

  $pidFile = Join-Path $Pg.Data "postmaster.pid"
  if (-not (Test-Path -LiteralPath $pidFile)) {
    $result.State = "no_pidfile"
    $result.Reason = "postmaster.pid is missing"
    return [pscustomobject]$result
  }
  $pidLines = @(Get-Content -LiteralPath $pidFile -TotalCount 4 -ErrorAction Stop)
  if ($pidLines.Count -lt 4) {
    $result.Reason = "postmaster.pid is incomplete"
    return [pscustomobject]$result
  }
  $pidNum = 0
  if (-not [int]::TryParse($pidLines[0].Trim(), [ref]$pidNum) -or $pidNum -le 0) {
    $result.Reason = "postmaster.pid invalid PID"
    return [pscustomobject]$result
  }
  $result.Pid = $pidNum
  if ($pidNum -ne $Pg.Pid) {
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

  if ($CimProvider) {
    $cim = & $CimProvider $Pg.Pid
  } else {
    $cim = Get-PgCimInfo $Pg.Pid
  }
  $result.CimAvailable = [bool]$cim.Available
  if (-not $cim.Available) {
    $result.Reason = "CIM ownership query unavailable: " + [string]$cim.Error
    return [pscustomobject]$result
  }
  if ([string]::IsNullOrWhiteSpace([string]$cim.ExecutablePath)) {
    $result.Reason = "CIM returned no executable path"
    return [pscustomobject]$result
  }
  if ((Normalize-Path ([string]$cim.ExecutablePath)) -ne (Normalize-Path $Pg.ExePath)) {
    $result.Reason = "executable mismatch"
    return [pscustomobject]$result
  }
  try {
    $ticks = ([datetime]$cim.CreationDate).ToUniversalTime().Ticks
  } catch {
    $result.Reason = "CIM creation time unavailable"
    return [pscustomobject]$result
  }
  if ([Math]::Abs($ticks - $Pg.StartTicks) -gt (5 * [TimeSpan]::TicksPerSecond)) {
    $result.Reason = "start time mismatch"
    return [pscustomobject]$result
  }
  $dataArgs = [regex]::Matches([string]$cim.CommandLine, '(?i)(?:^|\s)-D\s+(?:"([^"]+)"|(\S+))')
  if ($dataArgs.Count -ne 1) {
    $result.Reason = "command line -D is missing or duplicated"
    return [pscustomobject]$result
  }
  if ($dataArgs[0].Groups[1].Success) {
    $dataArg = $dataArgs[0].Groups[1].Value
  } else {
    $dataArg = $dataArgs[0].Groups[2].Value
  }
  if ((Normalize-Path $dataArg) -ne (Normalize-Path $Pg.Data)) {
    $result.Reason = "command line -D data_directory mismatch"
    return [pscustomobject]$result
  }
  $result.State = "owned_running"
  $result.Reason = "verified"
  $result.CommandLineVerified = $true
  return [pscustomobject]$result
}

function Invoke-PgCtlCommand([object]$Pg, [string]$Mode) {
  if ($Mode -eq "status") {
    $arguments = @("status", "-D", $Pg.Data)
  } else {
    $arguments = @("stop", "-D", $Pg.Data, "-m", $Mode, "-w", "-t", "20")
  }
  $out = Join-Path $tmpRoot ("pg_ctl_" + $Mode + ".out")
  $err = Join-Path $tmpRoot ("pg_ctl_" + $Mode + ".err")
  return Invoke-Native (Join-Path $Pg.Bin "pg_ctl.exe") $arguments $out $err
}

function Stop-OwnedPostgres {
  param(
    [object]$Pg,
    [scriptblock]$PgCtlRunner = $null,
    [scriptblock]$CimProvider = $null
  )
  $errors = New-Object System.Collections.Generic.List[string]
  if (-not $Pg -or -not $Pg.Proc) { return @() }
  try { $Pg.Proc.Refresh() } catch {
    $errors.Add("pinned process handle refresh failed: " + $_.Exception.Message)
    return @($errors.ToArray())
  }
  if ($Pg.Proc.HasExited) { return @() }

  $state = Get-PgOwnershipState $Pg -CimProvider $CimProvider
  switch ($state.State) {
    "not_running" { return @() }
    "no_pidfile" {
      # Pre-pidfile half-start: only the pinned owned handle may be terminated.
      try {
        $Pg.Proc.Kill()
        if (-not $Pg.Proc.WaitForExit(5000)) {
          $errors.Add("pre-pidfile owned process handle did not exit within 5s")
        }
      } catch {
        $errors.Add("failed terminating pre-pidfile owned process handle: " + $_.Exception.Message)
      }
      return @($errors.ToArray())
    }
    "unverified" {
      $errors.Add("refusing to stop unverified postgres: " + $state.Reason)
      return @($errors.ToArray())
    }
    "owned_running" {
      $runner = $PgCtlRunner
      if (-not $runner) { $runner = { param($P, $M) Invoke-PgCtlCommand $P $M } }
      $stopRun = & $runner $Pg "fast"
      $stopCode = $stopRun.ExitCode
      if ($stopCode -ne 0) {
        $statusRun = & $runner $Pg "status"
        if ($statusRun.ExitCode -eq 3) {
          $stopCode = 0
        } else {
          $immediateRun = & $runner $Pg "immediate"
          $stopCode = $immediateRun.ExitCode
        }
      }
      if ($stopCode -ne 0) {
        $errors.Add("pg_ctl stop failed for owned PID $($Pg.Pid); refusing force termination")
        return @($errors.ToArray())
      }
      try {
        if (-not $Pg.Proc.WaitForExit(5000)) {
          $errors.Add("owned postgres process handle did not exit within 5s")
        }
      } catch {
        $errors.Add("failed waiting for owned postgres handle exit: " + $_.Exception.Message)
      }
      return @($errors.ToArray())
    }
    default {
      $errors.Add("refusing to stop postgres in unknown ownership state: " + $state.State)
      return @($errors.ToArray())
    }
  }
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
    Pid        = $proc.Id
    Proc       = $proc
    Data       = $data
    Port       = $Port
    Bin        = $Bin
    ExePath    = (Join-Path $Bin "postgres.exe")
    StartTicks = $proc.StartTime.ToUniversalTime().Ticks
    Out        = $out
    Err        = $err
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
  $ownership = Get-PgOwnershipState $script:pg
  if ($ownership.State -ne "owned_running") {
    throw ("postgres ownership verification failed: " + $ownership.State + " / " + $ownership.Reason)
  }
  $identity = Invoke-Psql $Bin $Port "postgres" "SELECT current_setting('data_directory'), current_setting('port');"
  $identityParts = $identity -split '\|'
  if ($identityParts.Count -ne 2 -or
      (Normalize-Path $identityParts[0].Trim()) -ne (Normalize-Path $data) -or
      $identityParts[1].Trim() -ne "$Port") {
    throw ("postgres responder identity mismatch: " + $identity)
  }
  return $script:pg
}

function Stop-TempPostgres {
  if (-not $script:pg) {
    $script:pgStopped = $true
    return @()
  }
  $errors = @(Stop-OwnedPostgres $script:pg)
  if ($errors.Count -eq 0) {
    $script:pgStopped = $true
  }
  return $errors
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

function Get-SmokeCleanupAttributes([string]$Path) {
  # Inspect ancestors from the volume root down, before accessing their children.
  $chain = [Collections.Generic.Stack[string]]::new()
  for ($part = $Path; $part; $part = [IO.Path]::GetDirectoryName($part)) {
    $chain.Push($part)
  }
  while ($chain.Count -gt 0) {
    $part = $chain.Pop()
    try {
      $attrs = [IO.File]::GetAttributes($part)
    } catch [IO.FileNotFoundException], [IO.DirectoryNotFoundException] {
      return $null
    }
    if ($attrs -band [IO.FileAttributes]::ReparsePoint) {
      throw ("refusing smoke cleanup through reparse point: " + $part)
    }
    if ($chain.Count -gt 0 -and -not ($attrs -band [IO.FileAttributes]::Directory)) {
      throw ("smoke cleanup ancestor is not a directory: " + $part)
    }
  }
  return $attrs
}

function Remove-SmokeTemp([string]$Path) {
  $full = [IO.Path]::GetFullPath($Path).TrimEnd('\')
  $guard = [IO.Path]::GetFullPath((Join-Path $repoRoot ".worktree-tmp"))
  if (-not $full.StartsWith($guard + [IO.Path]::DirectorySeparatorChar, [StringComparison]::OrdinalIgnoreCase)) {
    throw ("refusing to remove a path outside the smoke temp root: " + $full)
  }
  for ($i = 0; $i -lt 8; $i++) {
    $attrs = Get-SmokeCleanupAttributes $full
    if ($null -eq $attrs) { return }
    if (-not ($attrs -band [IO.FileAttributes]::Directory)) {
      throw ("smoke cleanup target is not a directory: " + $full)
    }

    # Check the entire tree before deleting anything. Never enumerate through a link.
    $paths = [Collections.Generic.List[string]]::new()
    $paths.Add($full)
    for ($j = 0; $j -lt $paths.Count; $j++) {
      $attrs = Get-SmokeCleanupAttributes $paths[$j]
      if ($attrs -band [IO.FileAttributes]::Directory) {
        $paths.AddRange([IO.Directory]::GetFileSystemEntries($paths[$j]))
      }
    }

    # Recheck each path and delete leaves first with non-recursive APIs.
    $deleteError = $null
    for ($j = $paths.Count - 1; $j -ge 0; $j--) {
      $entry = $paths[$j]
      $attrs = Get-SmokeCleanupAttributes $entry
      if ($null -eq $attrs) { continue }
      try {
        if ($attrs -band [IO.FileAttributes]::Directory) {
          [IO.Directory]::Delete($entry, $false)
        } else {
          if ($attrs -band [IO.FileAttributes]::ReadOnly) {
            [IO.File]::SetAttributes($entry, ($attrs -band (-bnot [IO.FileAttributes]::ReadOnly)))
          }
          [IO.File]::Delete($entry)
        }
      } catch {
        $deleteError = $_.Exception.Message
        break
      }
    }
    if ($null -eq $deleteError) { return }
    if ($i -lt 7) {
      Start-Sleep -Seconds 1
    }
  }
  throw ("could not remove smoke temp path: " + $full + " / " + $deleteError)
}

$script:selfPass = 0
$script:selfFail = 0
$script:selfBlocked = 0
function Pass-Self([string]$Message) {
  $script:selfPass++
  Write-Host ("[security] PASS " + $Message) -ForegroundColor Green
}
function Block-Self([string]$Message) {
  $script:selfBlocked++
  Write-Host ("[security] BLOCKED-ENV " + $Message) -ForegroundColor Yellow
}
function Fail-Self([string]$Message) {
  $script:selfFail++
  Write-Host ("[security] FAIL " + $Message) -ForegroundColor Red
}

function New-SelfTestProcess {
  return Start-Process -FilePath $psExe -ArgumentList @("-NoProfile", "-Command", "Start-Sleep -Seconds 60") -WindowStyle Hidden -PassThru
}

function New-FakePg([object]$Proc, [string]$Data, [int]$Port) {
  return [pscustomobject]@{
    Pid        = $Proc.Id
    Proc       = $Proc
    Data       = $Data
    Port       = $Port
    Bin        = "C:\fake-pg\bin"
    ExePath    = "C:\fake-pg\bin\postgres.exe"
    StartTicks = $Proc.StartTime.ToUniversalTime().Ticks
  }
}

function Write-FakePostmasterPid([string]$Data, [int]$ProcessId, [int]$Port) {
  New-Item -ItemType Directory -Force -Path $Data | Out-Null
  $lines = @(
    "$ProcessId",
    ($Data -replace '\\', '/'),
    "0",
    "$Port"
  )
  Write-Utf8 (Join-Path $Data "postmaster.pid") (($lines -join "`n") + "`n")
}

function New-FakeCimProvider([object]$Pg, [string]$ExeOverride = "", [string]$CommandOverride = "") {
  $exe = $ExeOverride
  if ([string]::IsNullOrWhiteSpace($exe)) { $exe = $Pg.ExePath }
  $command = $CommandOverride
  if ([string]::IsNullOrWhiteSpace($command)) {
    $command = '-D "' + $Pg.Data + '" -h 127.0.0.1 -p ' + $Pg.Port
  }
  $start = $Pg.Proc.StartTime
  return {
    param($ProcessId)
    [pscustomobject]@{
      Available      = $true
      ExecutablePath = $exe
      CreationDate   = $start
      CommandLine    = $command
      Error          = ""
    }
  }.GetNewClosure()
}

function New-UnavailableCimProvider {
  return {
    param($ProcessId)
    [pscustomobject]@{
      Available = $false
      Error     = "mock CIM unavailable"
    }
  }.GetNewClosure()
}

function Invoke-SecuritySelfTest {
  $selfRoot = Join-Path $repoRoot ".worktree-tmp\sr01-security-selftest"
  Remove-SmokeTemp $selfRoot
  New-Item -ItemType Directory -Force -Path $selfRoot | Out-Null
  $dummies = New-Object System.Collections.Generic.List[object]
  $bodyComplete = $false
  try {
    # 1. Normal owned-running stop with a mock pg_ctl and a controlled process handle.
    $p1 = New-SelfTestProcess
    $dummies.Add($p1)
    $d1 = Join-Path $selfRoot "normal-data"
    Write-FakePostmasterPid $d1 $p1.Id 55991
    $pg1 = New-FakePg $p1 $d1 55991
    $cim1 = New-FakeCimProvider $pg1
    $state1 = Get-PgOwnershipState -Pg $pg1 -CimProvider $cim1
    if ($state1.State -eq "owned_running") { Pass-Self "normal PG identity accepted" } else { Fail-Self ("normal identity: " + $state1.State + " / " + $state1.Reason) }
    $mockStop1 = { param($P, $M) $p1.Kill(); [pscustomobject]@{ ExitCode = 0; Stdout = ""; Stderr = "" } }.GetNewClosure()
    $errors1 = @(Stop-OwnedPostgres -Pg $pg1 -PgCtlRunner $mockStop1 -CimProvider $cim1)
    $p1.Refresh()
    if ($errors1.Count -eq 0 -and $p1.HasExited) { Pass-Self "normal owned stop uses pg_ctl and pinned handle" } else { Fail-Self ("normal stop failed: " + ($errors1 -join "; ")) }

    # 2. Half-start (no postmaster.pid) may terminate only the pinned owned handle.
    $p2 = New-SelfTestProcess
    $dummies.Add($p2)
    $d2 = Join-Path $selfRoot "half-start-data"
    New-Item -ItemType Directory -Force -Path $d2 | Out-Null
    $pg2 = New-FakePg $p2 $d2 55992
    $state2 = Get-PgOwnershipState -Pg $pg2
    if ($state2.State -eq "no_pidfile") { Pass-Self "half-start state detected" } else { Fail-Self ("half-start state: " + $state2.State) }
    $errors2 = @(Stop-OwnedPostgres -Pg $pg2)
    $p2.Refresh()
    if ($errors2.Count -eq 0 -and $p2.HasExited) { Pass-Self "half-start cleanup uses pinned owned handle" } else { Fail-Self ("half-start cleanup failed: " + ($errors2 -join "; ")) }

    # 3. Identity mismatch must refuse force termination.
    $p3 = New-SelfTestProcess
    $dummies.Add($p3)
    $d3 = Join-Path $selfRoot "mismatch-data"
    Write-FakePostmasterPid $d3 $p3.Id 55993
    $pg3 = New-FakePg $p3 $d3 55993
    $cim3 = New-FakeCimProvider $pg3 -ExeOverride "C:\fake-pg\bin\wrong.exe"
    $state3 = Get-PgOwnershipState -Pg $pg3 -CimProvider $cim3
    $errors3 = @(Stop-OwnedPostgres -Pg $pg3 -CimProvider $cim3)
    $p3.Refresh()
    if ($state3.State -eq "unverified" -and $errors3.Count -gt 0 -and -not $p3.HasExited) {
      Pass-Self "identity mismatch refuses force termination"
    } else {
      Fail-Self ("identity mismatch guard failed: state=" + $state3.State + " errors=" + ($errors3 -join "; "))
    }

    # 4. CIM unavailable must fail closed.
    $p4 = New-SelfTestProcess
    $dummies.Add($p4)
    $d4 = Join-Path $selfRoot "cim-unavailable-data"
    Write-FakePostmasterPid $d4 $p4.Id 55994
    $pg4 = New-FakePg $p4 $d4 55994
    $cim4 = New-UnavailableCimProvider
    $state4 = Get-PgOwnershipState -Pg $pg4 -CimProvider $cim4
    $errors4 = @(Stop-OwnedPostgres -Pg $pg4 -CimProvider $cim4)
    $p4.Refresh()
    if ($state4.State -eq "unverified" -and $errors4.Count -gt 0 -and -not $p4.HasExited) {
      Pass-Self "CIM unavailable fails closed"
    } else {
      Fail-Self ("CIM unavailable guard failed: state=" + $state4.State + " errors=" + ($errors4 -join "; "))
    }

    # 5. Cleanup failure must produce a nonzero exit decision.
    $p5 = New-SelfTestProcess
    $dummies.Add($p5)
    $d5 = Join-Path $selfRoot "cleanup-fail-data"
    Write-FakePostmasterPid $d5 $p5.Id 55995
    $pg5 = New-FakePg $p5 $d5 55995
    $cim5 = New-FakeCimProvider $pg5
    $mockStop5 = { param($P, $M) [pscustomobject]@{ ExitCode = 1; Stdout = ""; Stderr = "mock pg_ctl failure" } }.GetNewClosure()
    $errors5 = @(Stop-OwnedPostgres -Pg $pg5 -PgCtlRunner $mockStop5 -CimProvider $cim5)
    $exit5 = Get-SmokeExitCode $true $errors5
    $p5.Refresh()
    if ($errors5.Count -gt 0 -and $exit5 -eq 1 -and -not $p5.HasExited) {
      Pass-Self "cleanup failure returns nonzero and preserves process"
    } else {
      Fail-Self ("cleanup failure exit guard failed: exit=" + $exit5 + " errors=" + ($errors5 -join "; "))
    }

    # 6. Exercise real cleanup against a junction at, above and below the target.
    $tree = Join-Path $selfRoot "cleanup-tree"
    $nested = Join-Path $tree "nested"
    $outside = Join-Path $selfRoot "outside-cleanup-tree"
    $outsideChild = Join-Path $outside "child"
    $link = Join-Path $nested "junction"
    $sentinel = Join-Path $outsideChild "sentinel.txt"
    $localFile = Join-Path $tree "local.txt"
    $marker = "synthetic smoke cleanup sentinel"
    New-Item -ItemType Directory -Force -Path $nested, $outsideChild | Out-Null
    Write-Utf8 $sentinel $marker
    Write-Utf8 $localFile $marker
    New-Item -ItemType Junction -Path $link -Target $outside -ErrorAction Stop | Out-Null
    try {
      foreach ($case in @(
        @{ Path = $link; Name = "junction target" },
        @{ Path = (Join-Path $link "child"); Name = "junction ancestor" },
        @{ Path = $tree; Name = "nested junction" }
      )) {
        $rejected = $false
        try {
          Remove-SmokeTemp $case.Path
        } catch {
          if ($_.Exception.Message -ne ("refusing smoke cleanup through reparse point: " + $link)) {
            throw
          }
          $rejected = $true
        }
        if ($rejected -and [IO.File]::Exists($sentinel) -and [IO.File]::ReadAllText($sentinel) -ceq $marker -and
            [IO.File]::Exists($localFile) -and [IO.File]::ReadAllText($localFile) -ceq $marker) {
          Pass-Self ("cleanup rejected " + $case.Name + " and preserved both sentinel files")
        } else {
          Fail-Self ("cleanup failed to reject " + $case.Name + " or preserve both sentinel files")
        }
      }
    } finally {
      $null = Get-SmokeCleanupAttributes $nested
      # Non-recursive Directory.Delete removes the junction entry only.
      [IO.Directory]::Delete($link, $false)
    }
    if ($script:selfFail -eq 0) {
      Remove-SmokeTemp $tree
      if (-not [IO.Directory]::Exists($tree) -and [IO.File]::ReadAllText($sentinel) -ceq $marker) {
        Pass-Self "cleanup removes an ordinary tree after unlinking the junction intact"
      } else {
        Fail-Self "ordinary cleanup or junction unlink damaged the fixture"
      }
    }

    # Real PG start/stop requires working CIM + pg_ctl; this sandbox marks it BLOCKED-ENV.
    Block-Self "real PG start/stop under fail-closed CIM/pg_ctl (Reviewer environment required)"
    $bodyComplete = $true
  } finally {
    foreach ($dummy in $dummies) {
      try {
        $dummy.Refresh()
        if (-not $dummy.HasExited) {
          $dummy.Kill()
          if (-not $dummy.WaitForExit(5000)) { throw "owned dummy did not exit within 5s" }
        }
      } catch {
        Fail-Self ("self-test process cleanup failed: " + $_.Exception.Message)
      }
    }
    if ($bodyComplete -and $script:selfFail -eq 0) {
      try { Remove-SmokeTemp $selfRoot } catch {
        Fail-Self ("self-test temp cleanup failed: " + $_.Exception.Message)
      }
    }
    if (-not $bodyComplete -or $script:selfFail -gt 0) {
      Write-Host ("[security] temp retained: " + $selfRoot) -ForegroundColor Yellow
    }
  }
  Write-Host ("[security] SUMMARY pass=" + $script:selfPass + " fail=" + $script:selfFail + " blocked_env=" + $script:selfBlocked)
  if ($script:selfFail -gt 0) { return 1 }
  return 0
}

if ($SecuritySelfTest) {
  try {
    $selfCode = Invoke-SecuritySelfTest
  } catch {
    Write-Host ("[security] ERROR " + $_.Exception.Message) -ForegroundColor Red
    $selfCode = 1
  }
  exit $selfCode
}

try {
  Remove-SmokeTemp $tmpRoot
} catch {
  Write-Host ("[smoke] CLEANUP-FAIL " + $_.Exception.Message) -ForegroundColor Red
  Write-Host ("[smoke] temp retained: " + $tmpRoot) -ForegroundColor Yellow
  exit 1
}
$pythonExe = (Get-Command python -CommandType Application -ErrorAction Stop | Select-Object -First 1).Source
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

  $script:bodyOk = $true
  Write-Host ("[smoke] SUMMARY " + $script:passed + " checks passed") -ForegroundColor Green
} catch {
  $script:failed = $true
  Write-Host ("[smoke] ERROR " + $_.Exception.Message) -ForegroundColor Red
} finally {
  Set-Location -LiteralPath $repoRoot
  $cleanupErrors = @()
  if ($script:pg) {
    try {
      $cleanupErrors = @(Stop-TempPostgres)
    } catch {
      $cleanupErrors += ("postgres cleanup failed: " + $_.Exception.Message)
    }
  } else {
    $script:pgStopped = $true
  }
  if ($cleanupErrors.Count -eq 0 -and $script:pgStopped -and $script:bodyOk -and -not $Keep) {
    try {
      Remove-SmokeTemp $tmpRoot
    } catch {
      $cleanupErrors += ("temp cleanup failed: " + $_.Exception.Message)
    }
  } elseif ($cleanupErrors.Count -eq 0 -and -not $script:pgStopped) {
    $cleanupErrors += "postgres cleanup was not confirmed"
  }
  $script:cleanupErrors = $cleanupErrors
  foreach ($cleanupError in $cleanupErrors) {
    Write-Host ("[smoke] CLEANUP-FAIL " + $cleanupError) -ForegroundColor Red
  }
  if ($cleanupErrors.Count -gt 0 -or $script:failed -or $Keep) {
    Write-Host ("[smoke] temp retained: " + $tmpRoot) -ForegroundColor Yellow
  }
}
$finalExitCode = Get-SmokeExitCode $script:bodyOk $script:cleanupErrors
exit $finalExitCode
