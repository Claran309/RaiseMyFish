# RaiseMyFish Unified Harness Verification Gate (ASCII-safe for PowerShell 5.1+)
param(
  [switch]$WithPG,
  [switch]$SkipRace,
  [switch]$SkipNode,
  [switch]$RequireLint,
  [ValidateSet("auto", "local", "docker")]
  [string]$PgBackend = "auto",
  [string]$BaseRef = "",
  [ValidateSet("auto", "index", "head")]
  [string]$ScanMode = "auto"
)
$ErrorActionPreference = "Stop"
[Console]::OutputEncoding = [Text.Encoding]::UTF8

$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
Set-Location $repoRoot

function Step-Log([string]$msg) { Write-Output ("[verify] " + $msg) }
function Show-PgFailure([object[]]$Lines) {
  # Only structural identifiers survive. Arbitrary error text may contain payloads.
  $near = 0
  for ($i = 0; $i -lt $Lines.Count; $i++) {
    $line = [string]$Lines[$i]
    if ($line -cmatch '^\s*--- FAIL: (Test[A-Za-z0-9_]+)') {
      Write-Output ("--- FAIL: " + $Matches[1])
      $near = 2
      continue
    }
    $adjacent = $i + 1 -lt $Lines.Count -and $Lines[$i+1] -match '^\s*--- FAIL:'
    if ($near -gt 0 -or $adjacent -or $i -ge $Lines.Count - 40) {
      if ($line -cmatch '^\s*--- (PASS|SKIP): (Test[A-Za-z0-9_]+)') {
        Write-Output ("--- " + $Matches[1] + ": " + $Matches[2])
      } elseif ($line -match '([a-z0-9_]+\.go:\d+):') {
        $location = $Matches[1]
        $detail = if ($line -cmatch 'SQLSTATE ([A-Z0-9]{5})\b') { " SQLSTATE " + $Matches[1] } else { "" }
        Write-Output ("  " + $location + $detail + " [redacted]")
      } elseif ($line -match '^FAIL\b') { Write-Output "FAIL" }
      elseif ($near -gt 0 -or $adjacent) { Write-Output "  [redacted]" }
    }
    if ($near -gt 0) { $near-- }
  }
}
function Fail-Gate([string]$msg) { Write-Error ("[FAIL] " + $msg); exit 1 }

function Test-SegmentReparsePoint([string]$path) {
  if (-not (Test-Path -LiteralPath $path)) { return $false }
  $attrs = [IO.File]::GetAttributes($path)
  return (($attrs -band [IO.FileAttributes]::ReparsePoint) -ne 0)
}

function Assert-SafeContainedPath([string]$baseDir, [string]$targetPath) {
  $fullBase = [IO.Path]::GetFullPath($baseDir).TrimEnd('\')
  $fullTarget = [IO.Path]::GetFullPath($targetPath).TrimEnd('\')
  if (Test-SegmentReparsePoint $fullBase) {
    throw "Refusing to operate on reparse point base directory: $fullBase"
  }
  $prefix = $fullBase + [IO.Path]::DirectorySeparatorChar
  if (-not $fullTarget.StartsWith($prefix, [StringComparison]::OrdinalIgnoreCase)) {
    throw "Target path escapes allowed directory: $fullTarget (base=$fullBase)"
  }
  $rel = $fullTarget.Substring($fullBase.Length).TrimStart('\')
  $cur = $fullBase
  foreach ($seg in ($rel -split '\\')) {
    $cur = Join-Path $cur $seg
    if (Test-SegmentReparsePoint $cur) {
      throw "Refusing to traverse reparse point: $cur"
    }
  }
  return $fullTarget
}

function Normalize-CanonicalPath([string]$p) {
  if (-not $p) { return "" }
  return [IO.Path]::GetFullPath($p.Replace('/', '\')).TrimEnd('\')
}

function Extract-PgDataDirFromCommandLine([string]$cmdLine) {
  if (-not $cmdLine) { return "" }
  $tokens = [Collections.Generic.List[string]]::new()
  $sb = [Text.StringBuilder]::new()
  $inQuote = $false
  $hasToken = $false
  for ($i = 0; $i -lt $cmdLine.Length; $i++) {
    $ch = $cmdLine[$i]
    if ($ch -eq '"') {
      $inQuote = -not $inQuote
      $hasToken = $true
    } elseif (-not $inQuote -and [char]::IsWhiteSpace($ch)) {
      if ($hasToken) {
        $tokens.Add($sb.ToString())
        $null = $sb.Clear()
        $hasToken = $false
      }
    } else {
      $null = $sb.Append($ch)
      $hasToken = $true
    }
  }
  if ($hasToken) { $tokens.Add($sb.ToString()) }

  $foundDir = ""
  $matchCount = 0
  for ($idx = 1; $idx -lt $tokens.Count; $idx++) {
    $tok = $tokens[$idx]
    if ($tok -eq "-D") {
      if (($idx + 1) -ge $tokens.Count) { return "" }
      $foundDir = $tokens[$idx + 1]
      $matchCount++
      $idx++
    } elseif ($tok.StartsWith("-D") -and $tok.Length -gt 2) {
      $foundDir = $tok.Substring(2)
      $matchCount++
    } elseif ($tok -eq "--pgdata") {
      if (($idx + 1) -ge $tokens.Count) { return "" }
      $foundDir = $tokens[$idx + 1]
      $matchCount++
      $idx++
    } elseif ($tok.StartsWith("--pgdata=")) {
      $foundDir = $tok.Substring("--pgdata=".Length)
      $matchCount++
    }
    if ($matchCount -gt 1) { return "" }
  }
  if ($matchCount -ne 1) { return "" }
  return $foundDir
}

function Get-WorktreeLockPath([string]$rootDir) {
  $gitDirRaw = (& git -C $rootDir rev-parse --git-dir 2>$null | Out-String).Trim()
  if ($LASTEXITCODE -ne 0 -or $gitDirRaw -eq "") {
    throw "Failed to resolve git admin dir for lock file in $rootDir"
  }
  if ([IO.Path]::IsPathRooted($gitDirRaw)) {
    $gitDir = [IO.Path]::GetFullPath($gitDirRaw)
  } else {
    $gitDir = [IO.Path]::GetFullPath((Join-Path $rootDir $gitDirRaw))
  }
  return (Join-Path $gitDir "rmf-harness.lock")
}

function Acquire-WorktreeLock([string]$lockPath, [int]$timeoutSec = 10) {
  $deadline = (Get-Date).AddSeconds($timeoutSec)
  while ($true) {
    try {
      return [IO.FileStream]::new(
        $lockPath,
        [IO.FileMode]::OpenOrCreate,
        [IO.FileAccess]::ReadWrite,
        [IO.FileShare]::None
      )
    } catch [IO.IOException] {
      if ((Get-Date) -ge $deadline) {
        throw "Could not acquire worktree harness lock ($lockPath) within ${timeoutSec}s; another verify/cleanup may be running."
      }
      Start-Sleep -Milliseconds 250
    }
  }
}

function Test-PortInUse([int]$port) {
  $listener = $null
  try {
    $listener = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, $port)
    $listener.Start()
    return $false
  } catch {
    return $true
  } finally {
    if ($listener) { $listener.Stop() }
  }
}

# Lossless raw-bytes native process runner (never mangles UTF-8 or quotes in PowerShell 5.1)
function Invoke-NativeRaw([string]$ExePath, [string[]]$ArgList, [string]$WorkDir, [byte[]]$StdinBytes = $null) {
  $psi = [Diagnostics.ProcessStartInfo]::new()
  $psi.FileName = $ExePath
  $escaped = foreach ($a in $ArgList) {
    if ($a -eq "" -or $a -match '[\s"]') { '"' + ($a -replace '"', '\"') + '"' } else { $a }
  }
  $psi.Arguments = ($escaped -join ' ')
  $psi.WorkingDirectory = $WorkDir
  $psi.UseShellExecute = $false
  $psi.RedirectStandardOutput = $true
  $psi.RedirectStandardError = $true
  $psi.RedirectStandardInput = ($null -ne $StdinBytes)
  $psi.CreateNoWindow = $true

  $proc = [Diagnostics.Process]::new()
  $proc.StartInfo = $psi
  $null = $proc.Start()

  $stdoutMs = [IO.MemoryStream]::new()
  $stderrMs = [IO.MemoryStream]::new()
  $outTask = $proc.StandardOutput.BaseStream.CopyToAsync($stdoutMs)
  $errTask = $proc.StandardError.BaseStream.CopyToAsync($stderrMs)

  if ($null -ne $StdinBytes) {
    if ($StdinBytes.Length -gt 0) {
      $proc.StandardInput.BaseStream.Write($StdinBytes, 0, $StdinBytes.Length)
    }
    $proc.StandardInput.Close()
  }

  $proc.WaitForExit()
  [Threading.Tasks.Task]::WaitAll(@($outTask, $errTask))

  $outBytes = $stdoutMs.ToArray()
  $res = [PSCustomObject]@{
    ExitCode    = $proc.ExitCode
    StdoutBytes = $outBytes
    Stdout      = [Text.Encoding]::UTF8.GetString($outBytes)
    Stderr      = [Text.Encoding]::UTF8.GetString($stderrMs.ToArray())
  }
  $stdoutMs.Dispose()
  $stderrMs.Dispose()
  $proc.Dispose()
  return $res
}

$gitExe = (Get-Command git -ErrorAction Stop).Source

function Invoke-GitRaw([string[]]$GitArgs, [byte[]]$StdinBytes = $null, [string]$WorkDir = $repoRoot) {
  return Invoke-NativeRaw $gitExe $GitArgs $WorkDir $StdinBytes
}

function Split-NullUtf8([byte[]]$bytes) {
  $list = [Collections.Generic.List[string]]::new()
  if ($null -eq $bytes -or $bytes.Length -eq 0) { return ,$list }
  $start = 0
  for ($i = 0; $i -lt $bytes.Length; $i++) {
    if ($bytes[$i] -eq 0) {
      if ($i -gt $start) {
        $list.Add([Text.Encoding]::UTF8.GetString($bytes, $start, $i - $start))
      }
      $start = $i + 1
    }
  }
  if ($start -lt $bytes.Length) {
    $list.Add([Text.Encoding]::UTF8.GetString($bytes, $start, $bytes.Length - $start))
  }
  return ,$list
}

# Evaluate ignored tracked paths strictly using the target snapshot's OWN .gitignore files (never mixed with working tree rules)
function Get-IgnoredPathsForSnapshot([string]$SnapshotKind, [string]$RefName, [string]$EvalParentDir) {
  $evalDir = Assert-SafeContainedPath $EvalParentDir (Join-Path $EvalParentDir ("gi-eval-" + [Guid]::NewGuid().ToString("N").Substring(0, 8)))
  New-Item -ItemType Directory -Force -Path $evalDir | Out-Null
  try {
    $initRes = Invoke-GitRaw @("init", "-q") $null $evalDir
    if ($initRes.ExitCode -ne 0) { throw ("git init for ignore eval failed: " + $initRes.Stderr) }

    $pathsRes = $null
    if ($SnapshotKind -eq "ref") {
      $pathsRes = Invoke-GitRaw @("-c", "core.quotepath=false", "ls-tree", "-r", "-z", "--name-only", $RefName)
    } elseif ($SnapshotKind -eq "index") {
      $pathsRes = Invoke-GitRaw @("-c", "core.quotepath=false", "ls-files", "-z")
    } else {
      throw "Unsupported snapshot kind: $SnapshotKind"
    }
    if ($pathsRes.ExitCode -ne 0) {
      throw ("Failed listing paths for $SnapshotKind $RefName : " + $pathsRes.Stderr)
    }

    $allPaths = Split-NullUtf8 $pathsRes.StdoutBytes
    foreach ($p in $allPaths) {
      if ($p -eq ".gitignore" -or $p.EndsWith("/.gitignore")) {
        $objSpec = if ($SnapshotKind -eq "ref") { "${RefName}:${p}" } else { ":${p}" }
        $blobRes = Invoke-GitRaw @("cat-file", "blob", $objSpec)
        if ($blobRes.ExitCode -ne 0) {
          throw ("Failed reading .gitignore blob $objSpec : " + $blobRes.Stderr)
        }
        $destPath = Assert-SafeContainedPath $evalDir (Join-Path $evalDir ($p.Replace('/', '\')))
        $destDir = Split-Path -Parent $destPath
        if ($destDir -and -not (Test-Path -LiteralPath $destDir)) {
          New-Item -ItemType Directory -Force -Path $destDir | Out-Null
        }
        [IO.File]::WriteAllBytes($destPath, $blobRes.StdoutBytes)
      }
    }

    $set = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)
    if ($pathsRes.StdoutBytes.Length -gt 0) {
      $ciRes = Invoke-GitRaw @("-c", "core.quotepath=false", "-c", "core.excludesFile=", "check-ignore", "-z", "--stdin", "--no-index") $pathsRes.StdoutBytes $evalDir
      if ($ciRes.ExitCode -ne 0 -and $ciRes.ExitCode -ne 1) {
        throw ("git check-ignore failed for $SnapshotKind $RefName (exit=$($ciRes.ExitCode)): " + $ciRes.Stderr)
      }
      foreach ($hit in (Split-NullUtf8 $ciRes.StdoutBytes)) {
        $null = $set.Add($hit)
      }
    }
    return [PSCustomObject]@{ Set = $set }
  } finally {
    if (Test-Path -LiteralPath $evalDir) {
      Remove-Item -LiteralPath $evalDir -Recurse -Force -ErrorAction SilentlyContinue
    }
  }
}

function Find-LocalPgBin {
  $candidates = @(
    "C:\Program Files\PostgreSQL\17\bin",
    "C:\Program Files\PostgreSQL\18\bin"
  )
  foreach ($c in $candidates) {
    if (Test-Path (Join-Path $c "initdb.exe")) { return $c }
  }
  $cmd = Get-Command initdb -ErrorAction SilentlyContinue
  if ($cmd) { return (Split-Path -Parent $cmd.Source) }
  return $null
}

# Verify a native PG postmaster process truly belongs to this run before sending any stop signal
function Verify-NativePgOwnership([string]$safePgData, [int]$expectedPid, [int64]$expectedStartTicks, [string]$expectedExePath) {
  $pidFile = Join-Path $safePgData "postmaster.pid"
  if (-not (Test-Path -LiteralPath $pidFile)) {
    return [PSCustomObject]@{ State = "no_pidfile"; Reason = "no postmaster.pid" }
  }
  $lines = @(Get-Content -LiteralPath $pidFile -ErrorAction Stop)
  if ($lines.Count -lt 2) {
    return [PSCustomObject]@{ State = "unverified"; Reason = "postmaster.pid malformed" }
  }
  $pidNum = 0
  if (-not [int]::TryParse($lines[0].Trim(), [ref]$pidNum) -or $pidNum -le 0) {
    return [PSCustomObject]@{ State = "unverified"; Reason = "postmaster.pid invalid PID" }
  }
  $pidDataDir = Normalize-CanonicalPath $lines[1].Trim()
  if (-not $pidDataDir.Equals($safePgData, [StringComparison]::OrdinalIgnoreCase)) {
    return [PSCustomObject]@{ State = "unverified"; Reason = "postmaster.pid data dir mismatch" }
  }
  $proc = Get-Process -Id $pidNum -ErrorAction SilentlyContinue
  if (-not $proc) {
    return [PSCustomObject]@{ State = "not_running"; Reason = "stale postmaster.pid" }
  }
  if ($expectedPid -le 0 -or $pidNum -ne $expectedPid) {
    return [PSCustomObject]@{ State = "unverified"; Reason = "PID mismatch ($pidNum != $expectedPid)" }
  }
  $wmi = $null
  try {
    $wmi = Get-CimInstance Win32_Process -Filter ("ProcessId = " + $pidNum) -ErrorAction Stop
  } catch {
    return [PSCustomObject]@{ State = "unverified"; Reason = ("CIM query failed for PID {0}: {1}" -f $pidNum, $_.Exception.Message) }
  }
  if (-not $wmi) {
    $stillAlive = Get-Process -Id $pidNum -ErrorAction SilentlyContinue
    if ($stillAlive) {
      return [PSCustomObject]@{ State = "unverified"; Reason = ("PID {0} is alive but CIM returned no process row" -f $pidNum) }
    }
    return [PSCustomObject]@{ State = "not_running"; Reason = "process exited" }
  }
  $actualExe = Normalize-CanonicalPath ([string]$wmi.ExecutablePath)
  $normExpectedExe = Normalize-CanonicalPath $expectedExePath
  if ($actualExe -eq "" -or -not $actualExe.Equals($normExpectedExe, [StringComparison]::OrdinalIgnoreCase)) {
    return [PSCustomObject]@{ State = "unverified"; Reason = "executable mismatch ($actualExe != $normExpectedExe)" }
  }
  $actualTicks = $wmi.CreationDate.ToUniversalTime().Ticks
  $deltaSec = [Math]::Abs(($actualTicks - $expectedStartTicks) / [double][TimeSpan]::TicksPerSecond)
  if ($deltaSec -gt 5.0) {
    return [PSCustomObject]@{ State = "unverified"; Reason = ("start time mismatch (delta={0:F2}s)" -f $deltaSec) }
  }
  $extractedDir = Extract-PgDataDirFromCommandLine ([string]$wmi.CommandLine)
  if ($extractedDir -eq "") {
    return [PSCustomObject]@{ State = "unverified"; Reason = "command line has no parseable -D data directory" }
  }
  $normCmdDir = Normalize-CanonicalPath $extractedDir
  if (-not $normCmdDir.Equals($safePgData, [StringComparison]::OrdinalIgnoreCase)) {
    return [PSCustomObject]@{ State = "unverified"; Reason = "command line -D path mismatch ($normCmdDir != $safePgData)" }
  }
  return [PSCustomObject]@{ State = "owned_running"; Pid = $pidNum; Reason = "verified" }
}

# 0. Acquire external lock FIRST (inside git admin dir) so init, verify, and cleanup are strictly serialized
$lockStream = Acquire-WorktreeLock (Get-WorktreeLockPath $repoRoot) 10

$savedTempEnv = @{
  GOTMPDIR = $env:GOTMPDIR
  GOCACHE  = $env:GOCACHE
  TMP      = $env:TMP
  TEMP     = $env:TEMP
}
$savedFishEnv = @{}
foreach ($item in (Get-ChildItem env:FISH_* -ErrorAction SilentlyContinue)) {
  $savedFishEnv[$item.Name] = $item.Value
  Remove-Item ("env:" + $item.Name) -ErrorAction SilentlyContinue
}

try {
  $initScript = Join-Path $PSScriptRoot "worktree-init.ps1"
  & $initScript -Quiet -SkipLock
  if ($LASTEXITCODE -ne 0) { Fail-Gate "worktree-init.ps1 failed" }

  $tmpRoot = Assert-SafeContainedPath $repoRoot (Join-Path $repoRoot ".worktree-tmp")
  $runsDir = Assert-SafeContainedPath $tmpRoot (Join-Path $tmpRoot "active-runs")

  # Derive canonical 256-bit ownership hash solely from current repoRoot
  $sha = [Security.Cryptography.SHA256]::Create()
  $hashBytes = $sha.ComputeHash([Text.Encoding]::UTF8.GetBytes($repoRoot.ToLowerInvariant()))
  $worktreeSha256 = ([BitConverter]::ToString($hashBytes)).Replace("-", "").ToLowerInvariant()
  $shortHash = $worktreeSha256.Substring(0, 12)

  $env:GOTMPDIR = Assert-SafeContainedPath $tmpRoot (Join-Path $tmpRoot "go")
  $env:GOCACHE = Assert-SafeContainedPath $tmpRoot (Join-Path $tmpRoot "gocache")
  $env:TMP = $env:GOTMPDIR
  $env:TEMP = $env:GOTMPDIR

  # 1. gofmt check
  Step-Log "1/8 gofmt check..."
  $unfmtRaw = & gofmt -l cmd internal
  if ($LASTEXITCODE -ne 0) { Fail-Gate "gofmt command failed (exit=$LASTEXITCODE)" }
  $unfmt = @($unfmtRaw | Where-Object { $_ -and $_.Trim() -ne "" })
  if ($unfmt.Count -gt 0) {
    $unfmt | ForEach-Object { Write-Output ("  unformatted: " + $_) }
    Fail-Gate ("gofmt found {0} unformatted file(s)" -f $unfmt.Count)
  }

  # 2. go vet
  Step-Log "2/8 go vet ./..."
  & go vet ./...
  if ($LASTEXITCODE -ne 0) { Fail-Gate "go vet failed" }

  # 3. Optional / Required golangci-lint
  $lintCmd = Get-Command golangci-lint -ErrorAction SilentlyContinue
  if ($lintCmd) {
    Step-Log "3/8 golangci-lint run ./..."
    & golangci-lint run ./...
    if ($LASTEXITCODE -ne 0) { Fail-Gate "golangci-lint failed" }
  } elseif ($RequireLint) {
    Fail-Gate "golangci-lint not found in PATH (-RequireLint set)"
  } else {
    Step-Log "3/8 golangci-lint [SKIP-TOOL: not installed in PATH]"
  }

  # 4. V2 Architecture boundaries (exact go list std allowlists) & Go EmbedFiles JSON migration check
  Step-Log "4/8 architecture boundaries & migration sequence check..."
  $stdRaw = @(& go list std)
  if ($LASTEXITCODE -ne 0 -or $stdRaw.Count -eq 0) { Fail-Gate "go list std failed (exit=$LASTEXITCODE)" }
  $stdSet = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)
  foreach ($sp in $stdRaw) {
    $t = $sp.Trim()
    if ($t -ne "") { $null = $stdSet.Add($t) }
  }

  $coreLines = @(& go list -f '{{.ImportPath}}|{{range .Imports}}{{.}} {{end}}' ./internal/core/...)
  if ($LASTEXITCODE -ne 0 -or $coreLines.Count -eq 0) { Fail-Gate "go list ./internal/core/... failed (exit=$LASTEXITCODE)" }
  $coreViolations = @()
  foreach ($line in $coreLines) {
    if (-not $line -or $line.Trim() -eq "") { continue }
    $parts = $line -split '\|', 2
    $pkg = $parts[0].Trim()
    $imps = @($parts[1].Trim() -split '\s+' | Where-Object { $_ -ne "" })
    foreach ($imp in $imps) {
      if ($imp -eq "net/http" -or $imp -like "net/http/*") {
        $coreViolations += "$pkg -> $imp"
      } elseif ($stdSet.Contains($imp)) {
        continue
      } elseif ($imp -like "RaiseMyFish/internal/core/*") {
        continue
      } elseif ($imp -eq "go.yaml.in/yaml/v3") {
        continue
      } else {
        $coreViolations += "$pkg -> $imp"
      }
    }
  }
  if ($coreViolations.Count -gt 0) {
    $coreViolations | ForEach-Object { Write-Output ("  [ARCH] " + $_) }
    Fail-Gate "internal/core boundary violation detected"
  }

  $fishdRaw = @(& go list -f '{{range .Imports}}{{.}} {{end}}' ./cmd/fishd)
  if ($LASTEXITCODE -ne 0) { Fail-Gate "go list ./cmd/fishd failed (exit=$LASTEXITCODE)" }
  $fishdImps = @(($fishdRaw -join " ").Trim() -split '\s+' | Where-Object { $_ -ne "" })
  $badFishd = @()
  foreach ($imp in $fishdImps) {
    if ($stdSet.Contains($imp) -or $imp -eq "RaiseMyFish/internal/app") {
      continue
    }
    $badFishd += $imp
  }
  if ($badFishd.Count -gt 0) {
    Fail-Gate ("cmd/fishd direct import boundary violation: " + ($badFishd -join ', '))
  }

  $intImps = @(& go list -f '{{.ImportPath}}|{{range .Imports}}{{.}} {{end}}' ./internal/...)
  if ($LASTEXITCODE -ne 0 -or $intImps.Count -eq 0) { Fail-Gate "go list ./internal/... failed (exit=$LASTEXITCODE)" }
  foreach ($line in $intImps) {
    if (-not $line -or $line.Trim() -eq "") { continue }
    $parts = $line -split '\|', 2
    $imps = @($parts[1].Trim() -split '\s+' | Where-Object { $_ -ne "" })
    foreach ($imp in $imps) {
      if ($imp -eq "RaiseMyFish/cmd" -or $imp -like "RaiseMyFish/cmd/*") {
        Fail-Gate ("internal imports cmd violation: " + $parts[0] + " -> " + $imp)
      }
    }
  }

  # Use go list -json to preserve exact EmbedFiles array elements (handles spaces and hidden .sql files losslessly)
  $pgPkgRaw = (& go list -json ./internal/adapters/postgres | Out-String)
  if ($LASTEXITCODE -ne 0 -or $pgPkgRaw.Trim() -eq "") {
    Fail-Gate "go list -json ./internal/adapters/postgres failed (exit=$LASTEXITCODE)"
  }
  $pgPkgObj = $pgPkgRaw | ConvertFrom-Json
  $migNames = @($pgPkgObj.EmbedFiles | Where-Object { $_ -and $_ -like 'schema/*.sql' } | Sort-Object)
  if ($migNames.Count -eq 0) {
    Fail-Gate "No embedded schema/*.sql migration files found in ./internal/adapters/postgres"
  }
  $prevNum = 0
  $seenNums = @{}
  foreach ($mn in $migNames) {
    $leaf = $mn.Substring("schema/".Length)
    if ($leaf -notmatch '^(\d{4})_') { Fail-Gate ("Invalid embedded migration filename: " + $mn) }
    $num = [int]$Matches[1]
    if ($seenNums.ContainsKey($num)) { Fail-Gate ("Duplicate migration sequence number: {0:D4} ({1} vs {2})" -f $num, $seenNums[$num], $mn) }
    if ($num -le $prevNum) { Fail-Gate ("Non-monotonic migration sequence: " + $mn) }
    $seenNums[$num] = $mn
    $prevNum = $num
  }
  Step-Log ("   arch boundaries OK; migrations monotonic 0001..{0:D4} ({1} embedded files)" -f $prevNum, $migNames.Count)

  # 5. Lossless UTF-8 Privacy & Index Hygiene Gate (snapshot-aligned rules for HEAD, index, and BaseRef)
  Step-Log ("5/8 UTF-8 privacy & index hygiene gate (mode={0})..." -f $ScanMode)
  if ($ScanMode -eq "head") {
    $targetIgSet = (Get-IgnoredPathsForSnapshot "ref" "HEAD" $tmpRoot).Set
  } elseif ($ScanMode -eq "index") {
    $targetIgSet = (Get-IgnoredPathsForSnapshot "index" "" $tmpRoot).Set
  } else {
    # auto mode: check index paths against index's own .gitignore AND current working tree .gitignore (union)
    $targetIgSet = (Get-IgnoredPathsForSnapshot "index" "" $tmpRoot).Set
    $wtIgRes = Invoke-GitRaw @("-c", "core.quotepath=false", "-c", "core.excludesFile=", "ls-files", "-z", "-ci", "--exclude-standard")
    if ($wtIgRes.ExitCode -ne 0) {
      Fail-Gate ("git ls-files -z -ci failed (exit={0}): {1}" -f $wtIgRes.ExitCode, $wtIgRes.Stderr)
    }
    foreach ($p in (Split-NullUtf8 $wtIgRes.StdoutBytes)) { $null = $targetIgSet.Add($p) }
  }

  if ($BaseRef -ne "") {
    $verifyBase = Invoke-GitRaw @("rev-parse", "--verify", "--quiet", ($BaseRef + "^{commit}"))
    if ($verifyBase.ExitCode -ne 0) {
      Fail-Gate ("Invalid -BaseRef commit: {0}" -f $BaseRef)
    }
    $baseIgSet = (Get-IgnoredPathsForSnapshot "ref" $BaseRef $tmpRoot).Set
    $addedIg = [Collections.Generic.List[string]]::new()
    foreach ($p in $targetIgSet) {
      if (-not $baseIgSet.Contains($p)) { $addedIg.Add($p) }
    }
    if ($addedIg.Count -gt 0) {
      foreach ($p in $addedIg) { Write-Output ("  [NEW-IGNORED-TRACKED] " + $p) }
      Fail-Gate ("Detected {0} newly tracked/ignored path(s) relative to {1}" -f $addedIg.Count, $BaseRef)
    }
  } elseif ($targetIgSet.Count -gt 0) {
    foreach ($p in $targetIgSet) { Write-Output ("  [IGNORED-TRACKED] " + $p) }
    Fail-Gate ("Detected {0} tracked file(s) matching .gitignore" -f $targetIgSet.Count)
  }

  $secretRx = [regex]::new('SESSDATA=[A-Za-z0-9%_,.-]{12,}|bili_jct=[A-Za-z0-9]{16,}|DedeUserID=[0-9]{5,}|sk-[A-Za-z0-9]{20,}|ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY')
  $fakeExact = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)
  foreach ($fv in @(
    'SESSDATA=file-session',
    'SESSDATA=credential-canary',
    'SESSDATA=fixture-session',
    'bili_jct=abcdef0123456789abcdef0123456789',
    'sk-1234567890abcdefghijklmnop'
  )) {
    $null = $fakeExact.Add($fv)
  }

  $entries = [Collections.Generic.List[object]]::new()
  if ($ScanMode -eq "head") {
    $treeRes = Invoke-GitRaw @("-c", "core.quotepath=false", "ls-tree", "-r", "-z", "HEAD")
    if ($treeRes.ExitCode -ne 0) { Fail-Gate ("git ls-tree HEAD failed: " + $treeRes.Stderr) }
    foreach ($rec in (Split-NullUtf8 $treeRes.StdoutBytes)) {
      $tabIdx = $rec.IndexOf("`t")
      if ($tabIdx -lt 0) { continue }
      $meta = $rec.Substring(0, $tabIdx) -split '\s+'
      $path = $rec.Substring($tabIdx + 1)
      if ($meta.Length -ge 3 -and $meta[1] -eq "blob") {
        $entries.Add([PSCustomObject]@{ Sha = $meta[2]; Path = $path })
      }
    }
  } else {
    $idxRes = Invoke-GitRaw @("-c", "core.quotepath=false", "ls-files", "-s", "-z")
    if ($idxRes.ExitCode -ne 0) { Fail-Gate ("git ls-files -s -z failed: " + $idxRes.Stderr) }
    foreach ($rec in (Split-NullUtf8 $idxRes.StdoutBytes)) {
      $tabIdx = $rec.IndexOf("`t")
      if ($tabIdx -lt 0) { continue }
      $meta = $rec.Substring(0, $tabIdx) -split '\s+'
      $path = $rec.Substring($tabIdx + 1)
      if ($meta.Length -ge 2 -and $meta[0] -ne "160000") {
        $entries.Add([PSCustomObject]@{ Sha = $meta[1]; Path = $path })
      }
    }
  }

  $scanTargets = [Collections.Generic.List[object]]::new()
  foreach ($e in $entries) {
    if ($e.Path -match '\.(png|jpg|jpeg|gif|ico|svg|exe|zip|pdf)$') { continue }
    $scanTargets.Add($e)
  }

  $secretViolations = [Collections.Generic.List[string]]::new()
  if ($scanTargets.Count -gt 0) {
    $sb = [Text.StringBuilder]::new()
    foreach ($st in $scanTargets) { $null = $sb.Append($st.Sha).Append("`n") }
    $batchIn = [Text.Encoding]::ASCII.GetBytes($sb.ToString())
    $batchRes = Invoke-GitRaw @("cat-file", "--batch") $batchIn
    if ($batchRes.ExitCode -ne 0) {
      Fail-Gate ("git cat-file --batch failed (exit={0}): {1}" -f $batchRes.ExitCode, $batchRes.Stderr)
    }
    $buf = $batchRes.StdoutBytes
    $pos = 0
    for ($ti = 0; $ti -lt $scanTargets.Count; $ti++) {
      $lf = [Array]::IndexOf($buf, [byte]10, $pos)
      if ($lf -lt 0) { Fail-Gate "Unexpected EOF while parsing git cat-file --batch header" }
      $hdr = [Text.Encoding]::ASCII.GetString($buf, $pos, $lf - $pos)
      $pos = $lf + 1
      $hParts = $hdr -split ' '
      if ($hParts.Length -lt 3 -or $hParts[1] -eq "missing") {
        Fail-Gate ("git cat-file --batch missing object for " + $scanTargets[$ti].Path)
      }
      $sz = [int]$hParts[2]
      $txt = [Text.Encoding]::UTF8.GetString($buf, $pos, $sz)
      $pos += $sz + 1
      $realHits = 0
      foreach ($m in $secretRx.Matches($txt)) {
        if (-not $fakeExact.Contains($m.Value)) { $realHits++ }
      }
      if ($realHits -gt 0) {
        $label = if ($ScanMode -eq "head") { "HEAD" } else { "INDEX" }
        $secretViolations.Add(("{0}:{1}: {2} hit(s)" -f $label, $scanTargets[$ti].Path, $realHits))
      }
    }
  }

  if ($ScanMode -eq "auto") {
    $wtDiffRes = Invoke-GitRaw @("-c", "core.quotepath=false", "diff", "--name-only", "-z")
    if ($wtDiffRes.ExitCode -ne 0) { Fail-Gate ("git diff --name-only -z failed: " + $wtDiffRes.Stderr) }
    foreach ($wf in (Split-NullUtf8 $wtDiffRes.StdoutBytes)) {
      if ($wf -match '\.(png|jpg|jpeg|gif|ico|svg|exe|zip|pdf)$') { continue }
      if (-not (Test-Path -LiteralPath $wf)) { continue }
      $txt = [IO.File]::ReadAllText((Resolve-Path -LiteralPath $wf), [Text.Encoding]::UTF8)
      $realHits = 0
      foreach ($m in $secretRx.Matches($txt)) {
        if (-not $fakeExact.Contains($m.Value)) { $realHits++ }
      }
      if ($realHits -gt 0) {
        $secretViolations.Add(("WORKTREE:{0}: {1} hit(s)" -f $wf, $realHits))
      }
    }
  }

  if ($secretViolations.Count -gt 0) {
    foreach ($v in $secretViolations) { Write-Output ("  [SECRET] " + $v) }
    Fail-Gate "Secret scan detected potential credential(s)"
  }
  Step-Log ("   privacy & hygiene OK (ignored-tracked-added=0, scanned={0}, secret-hits=0)" -f $scanTargets.Count)

  # 6. Node bili-whale offline tests
  if (-not $SkipNode) {
    Step-Log "6/8 node --test tools/bili-whale/{protocol,sender,gift}.test.mjs"
    & node --test tools/bili-whale/protocol.test.mjs tools/bili-whale/sender.test.mjs tools/bili-whale/gift.test.mjs
    if ($LASTEXITCODE -ne 0) { Fail-Gate "Node bili-whale offline tests failed" }
  } else {
    Step-Log "6/8 node tests [SKIPPED by flag]"
  }

  # 7. Go full unit tests, race, and build
  Step-Log "7/8 go test -count=1 ./..., race, and go build ./..."
  & go test -timeout 20m -count=1 ./...
  if ($LASTEXITCODE -ne 0) { Fail-Gate "go test ./... failed" }

  if (-not $SkipRace) {
    & go test -timeout 20m -race -count=1 ./internal/core/... ./internal/runtime/... ./internal/trace/... ./internal/world/...
    if ($LASTEXITCODE -ne 0) { Fail-Gate "go test -race failed" }
  }

  & go build ./...
  if ($LASTEXITCODE -ne 0) { Fail-Gate "go build ./... failed" }

  # 8. Optional isolated PG17 integration suite
  if ($WithPG) {
    $dockerCmd = Get-Command docker -ErrorAction SilentlyContinue
    $selectedBackend = $PgBackend
    if ($selectedBackend -eq "auto") {
      $dockerOK = $false
      if ($dockerCmd) {
        $infoRes = Invoke-NativeRaw $dockerCmd.Source @("info") $repoRoot
        if ($infoRes.ExitCode -eq 0) { $dockerOK = $true }
      }
      if ($dockerOK) { $selectedBackend = "docker" } else { $selectedBackend = "local" }
    }

    $runId = "{0}_{1}" -f (Get-Date -Format "yyyyMMddHHmmss"), ([Guid]::NewGuid().ToString("N").Substring(0, 6))
    $runStateFile = Assert-SafeContainedPath $runsDir (Join-Path $runsDir ("$runId.json"))
    $runPgRoot = Assert-SafeContainedPath $tmpRoot (Join-Path $tmpRoot ("pg17-$runId"))
    $pgDataDir = Join-Path $runPgRoot "pgdata"
    $runContainerName = "rmf-pg17-$shortHash-$runId"

    $dbPostgres = "rmf_pg_${shortHash}_test"
    $dbApp = "rmf_app_${shortHash}_test"
    $dbContinuity = "rmf_cont_${shortHash}_test"
    $dbInmem = "rmf_inmem_${shortHash}_test"
    $dbAutonomy = "rmf_autonomy_${shortHash}_test"
    $dbBili = "rmf_bili_${shortHash}_test"

    $portRangeStart = 56000
    $portRangeEnd = 58999
    $portRangeSpan = $portRangeEnd - $portRangeStart + 1
    $baseOffset = (([int]$hashBytes[0] * 256) + [int]$hashBytes[1]) % $portRangeSpan

    $localPgBin = Find-LocalPgBin
    $nativeDirCreated = $false
    $localPgProc = $null
    $localPgPid = 0
    $localPgStartTicks = [int64]0
    $localPgExe = if ($localPgBin) { Normalize-CanonicalPath (Join-Path $localPgBin "postgres.exe") } else { "" }
    $containerId = ""
    $activePort = 0
    $cleanupErrors = [Collections.Generic.List[string]]::new()
    $pgSuiteFailed = $false
    $pgSuiteErrMsg = ""

    Step-Log ("8/8 isolated PG17 integration tests (backend={0}, runId={1})..." -f $selectedBackend, $runId)

    try {
      $started = $false
      $maxPortAttempts = 25
      for ($attempt = 0; $attempt -lt $maxPortAttempts; $attempt++) {
        $tryPort = $portRangeStart + (($baseOffset + $attempt) % $portRangeSpan)
        if (Test-PortInUse $tryPort) { continue }

        if ($selectedBackend -eq "docker") {
          if (-not $dockerCmd) { throw "docker CLI not found" }
          $createRes = Invoke-NativeRaw $dockerCmd.Source @(
            "create",
            "--name", $runContainerName,
            "--label", "rmf.managed=true",
            "--label", ("rmf.worktree.sha256=" + $worktreeSha256),
            "--label", ("rmf.run.id=" + $runId),
            "-e", "POSTGRES_USER=fish",
            "-e", "POSTGRES_PASSWORD=fish",
            "-e", "POSTGRES_DB=postgres",
            "-e", "POSTGRES_INITDB_ARGS=--locale=C.UTF-8 --locale-provider=builtin --builtin-locale=C.UTF-8",
            "-p", ("127.0.0.1:{0}:5432" -f $tryPort),
            "pgvector/pgvector:pg17"
          ) $repoRoot
          if ($createRes.ExitCode -ne 0) {
            throw ("docker create failed (exit={0}): {1}" -f $createRes.ExitCode, $createRes.Stderr.Trim())
          }
          $containerId = ($createRes.Stdout -split "`r?`n" | Where-Object { $_ -and $_.Trim() -ne "" } | Select-Object -Last 1).Trim()
          $stateObj = [ordered]@{
            runId          = $runId
            backend        = "docker"
            worktreeSha256 = $worktreeSha256
            containerId    = $containerId
            port           = $tryPort
            createdAt      = (Get-Date).ToString("o")
          }
          [IO.File]::WriteAllText($runStateFile, ($stateObj | ConvertTo-Json -Depth 3), [Text.UTF8Encoding]::new($false))

          $startRes = Invoke-NativeRaw $dockerCmd.Source @("start", $containerId) $repoRoot
          if ($startRes.ExitCode -ne 0) {
            $startMsg = ($startRes.Stderr + " " + $startRes.Stdout).Trim()
            $rmRes = Invoke-NativeRaw $dockerCmd.Source @("rm", "-fv", $containerId) $repoRoot
            if ($rmRes.ExitCode -ne 0) {
              throw ("docker start failed ($startMsg) AND cleanup docker rm -fv $containerId failed (exit=$($rmRes.ExitCode))")
            }
            $containerId = ""
            Remove-Item -LiteralPath $runStateFile -Force -ErrorAction SilentlyContinue
            if ($startMsg -match 'port is already allocated|address already in use|bind:') {
              Step-Log ("   port {0} bind conflict on Docker start, retrying next port..." -f $tryPort)
              continue
            }
            throw ("docker start failed (exit={0}): {1}" -f $startRes.ExitCode, $startMsg)
          }

          $ready = $false
          for ($r = 0; $r -lt 30; $r++) {
            $rRes = Invoke-NativeRaw $dockerCmd.Source @("exec", $containerId, "pg_isready", "-h", "127.0.0.1", "-U", "fish", "-d", "postgres") $repoRoot
            if ($rRes.ExitCode -eq 0) { $ready = $true; break }
            Start-Sleep -Seconds 1
          }
          if (-not $ready) { throw "Docker PG17 container $containerId did not become ready in time" }

          $activePort = $tryPort
          $started = $true
          break
        } else {
          if (-not $localPgBin) {
            throw "Local PostgreSQL 17 binaries not found and Docker daemon is unavailable"
          }
          New-Item -ItemType Directory -Force -Path $runPgRoot | Out-Null
          $nativeDirCreated = $true
          $safeRunPgRoot = Assert-SafeContainedPath $tmpRoot $runPgRoot
          $safePgDataDir = Normalize-CanonicalPath (Join-Path $safeRunPgRoot "pgdata")

          $initDbRes = Invoke-NativeRaw (Join-Path $localPgBin "initdb.exe") @("-D", $safePgDataDir, "-U", "postgres", "-A", "trust", "-E", "UTF8", "--lc-ctype=zh_CN.UTF-8", "--locale-provider=builtin", "--builtin-locale=C.UTF-8") $repoRoot
          if ($initDbRes.ExitCode -ne 0) { throw ("initdb failed (exit={0}): {1}" -f $initDbRes.ExitCode, $initDbRes.Stderr.Trim()) }

          $pgStdOut = Join-Path $safeRunPgRoot "pg.out.log"
          $pgStdErr = Join-Path $safeRunPgRoot "pg.err.log"
          $pgArgs = ('-D "{0}" -h 127.0.0.1 -p {1}' -f $safePgDataDir, $tryPort)
          $localPgProc = Start-Process -FilePath $localPgExe -ArgumentList $pgArgs -RedirectStandardOutput $pgStdOut -RedirectStandardError $pgStdErr -WindowStyle Hidden -PassThru
          $localPgPid = $localPgProc.Id
          $localPgStartTicks = $localPgProc.StartTime.ToUniversalTime().Ticks

          # Record exact process ownership immediately after spawn
          $stateObj = [ordered]@{
            runId                = $runId
            backend              = "local"
            worktreeSha256       = $worktreeSha256
            pid                  = $localPgPid
            processStartUtcTicks = $localPgStartTicks
            exePath              = $localPgExe
            pgDataDir            = $safePgDataDir
            port                 = $tryPort
            createdAt            = (Get-Date).ToString("o")
          }
          [IO.File]::WriteAllText($runStateFile, ($stateObj | ConvertTo-Json -Depth 3), [Text.UTF8Encoding]::new($false))

          $ready = $false
          $portConflict = $false
          $exitedEarly = $false
          $psqlExe = Join-Path $localPgBin "psql.exe"
          $readyExe = Join-Path $localPgBin "pg_isready.exe"
          for ($r = 0; $r -lt 60; $r++) {
            if ($localPgProc.HasExited) {
              $exitedEarly = $true
              break
            }
            $rRes = Invoke-NativeRaw $readyExe @("-h", "127.0.0.1", "-p", "$tryPort", "-U", "postgres", "-d", "postgres") $repoRoot
            if ($rRes.ExitCode -eq 0) {
              # Verify the responder is THIS exact postmaster (data_directory, port, and postmaster.pid PID match)
              $pidFile = Join-Path $safePgDataDir "postmaster.pid"
              $pidMatches = $false
              if (Test-Path -LiteralPath $pidFile) {
                $pLines = @(Get-Content -LiteralPath $pidFile -ErrorAction SilentlyContinue)
                if ($pLines.Count -ge 2 -and $pLines[0].Trim() -eq "$localPgPid") {
                  $pidMatches = $true
                }
              }
              $idRes = Invoke-NativeRaw $psqlExe @("-tA", "-F", "|", "-h", "127.0.0.1", "-p", "$tryPort", "-U", "postgres", "-d", "postgres", "-c", "SELECT current_setting('data_directory'), current_setting('port');") $repoRoot
              if ($idRes.ExitCode -eq 0) {
                $idLine = ($idRes.Stdout -split "`r?`n" | Where-Object { $_ -and $_.Trim() -ne "" } | Select-Object -First 1)
                if ($idLine -and $idLine.Contains("|")) {
                  $idParts = $idLine.Split("|")
                  $respDir = Normalize-CanonicalPath $idParts[0].Trim()
                  $respPort = $idParts[1].Trim()
                  if ($respDir.Equals($safePgDataDir, [StringComparison]::OrdinalIgnoreCase) -and $respPort -eq "$tryPort" -and $pidMatches -and (-not $localPgProc.HasExited)) {
                    $ready = $true
                    break
                  }
                  if (-not $respDir.Equals($safePgDataDir, [StringComparison]::OrdinalIgnoreCase)) {
                    # Another PostgreSQL instance already owns $tryPort! Never write to it!
                    $portConflict = $true
                    break
                  }
                }
              }
            }
            Start-Sleep -Milliseconds 500
          }

          if (-not $ready) {
            $logTail = ""
            if (Test-Path -LiteralPath $pgStdErr) { $logTail += Get-Content -Raw -LiteralPath $pgStdErr -ErrorAction SilentlyContinue }
            if (Test-Path -LiteralPath $pgStdOut) { $logTail += "`n" + (Get-Content -Raw -LiteralPath $pgStdOut -ErrorAction SilentlyContinue) }
            if ($portConflict -or ($exitedEarly -and ($logTail -match 'could not bind|Address already in use|already in use'))) {
              # Wait briefly for our own failed postgres.exe to exit before cleaning up our temp dir
              if (-not $localPgProc.HasExited) {
                $null = $localPgProc.WaitForExit(3000)
                if (-not $localPgProc.HasExited) {
                  $ownCheck = Verify-NativePgOwnership $safePgDataDir $localPgPid $localPgStartTicks $localPgExe
                  if ($ownCheck.State -eq "owned_running") {
                    $null = Invoke-NativeRaw (Join-Path $localPgBin "pg_ctl.exe") @("-D", $safePgDataDir, "-m", "immediate", "stop") $repoRoot
                    $null = $localPgProc.WaitForExit(5000)
                  }
                }
              }
              if ($localPgProc.HasExited) {
                Remove-Item -LiteralPath $safeRunPgRoot -Recurse -Force -ErrorAction SilentlyContinue
                $nativeDirCreated = $false
                $localPgProc = $null
                $localPgPid = 0
                $localPgStartTicks = [int64]0
                Remove-Item -LiteralPath $runStateFile -Force -ErrorAction SilentlyContinue
                Step-Log ("   port {0} conflict detected before DB setup, retrying next port..." -f $tryPort)
                continue
              }
            }
            throw ("local postgres.exe did not become verified-ready (exitedEarly={0}, portConflict={1}): {2}" -f $exitedEarly, $portConflict, $logTail)
          }

          $activePort = $tryPort
          $started = $true
          break
        }
      }

      if (-not $started) {
        throw "Failed to start isolated PG17 after $maxPortAttempts port attempts in $portRangeStart..$portRangeEnd"
      }

      Step-Log ("   isolated PG17 verified ready on 127.0.0.1:{0} (backend={1})" -f $activePort, $selectedBackend)

      # Verify required extensions (vector, pg_trgm) and create 4 isolated _test databases
      if ($selectedBackend -eq "docker") {
        $extRes = Invoke-NativeRaw $dockerCmd.Source @("exec", $containerId, "psql", "-tA", "-U", "fish", "-d", "postgres", "-c", "SELECT count(*) FROM pg_available_extensions WHERE name IN ('vector','pg_trgm');") $repoRoot
        if ($extRes.ExitCode -ne 0 -or $extRes.Stdout.Trim() -ne "2") {
          throw ("Required extensions vector/pg_trgm missing in Docker PG17 (count={0})" -f $extRes.Stdout.Trim())
        }
        foreach ($dbName in @($dbPostgres, $dbApp, $dbContinuity, $dbBili, $dbInmem, $dbAutonomy)) {
          $cRes = Invoke-NativeRaw $dockerCmd.Source @("exec", $containerId, "psql", "-U", "fish", "-d", "postgres", "-c", ("CREATE DATABASE " + $dbName + ";")) $repoRoot
          if ($cRes.ExitCode -ne 0) { throw ("Failed creating DB " + $dbName + ": " + $cRes.Stderr.Trim()) }
        }
        $dsnUserPass = "fish:fish"
      } else {
        $psqlExe = Join-Path $localPgBin "psql.exe"
        $extRes = Invoke-NativeRaw $psqlExe @("-tA", "-h", "127.0.0.1", "-p", "$activePort", "-U", "postgres", "-d", "postgres", "-c", "SELECT count(*) FROM pg_available_extensions WHERE name IN ('vector','pg_trgm');") $repoRoot
        if ($extRes.ExitCode -ne 0 -or $extRes.Stdout.Trim() -ne "2") {
          throw ("Required extensions vector/pg_trgm missing in local PG17 (count={0})" -f $extRes.Stdout.Trim())
        }
        foreach ($dbName in @($dbPostgres, $dbApp, $dbContinuity, $dbBili, $dbInmem, $dbAutonomy)) {
          $cRes = Invoke-NativeRaw $psqlExe @("-h", "127.0.0.1", "-p", "$activePort", "-U", "postgres", "-d", "postgres", "-c", ("CREATE DATABASE " + $dbName + ";")) $repoRoot
          if ($cRes.ExitCode -ne 0) { throw ("Failed creating DB " + $dbName + ": " + $cRes.Stderr.Trim()) }
        }
        $dsnUserPass = "postgres"
      }

      # Independent database: check RLS and concurrent fencing under the race detector.
      $env:FISH_REFACTOR_DSN = ("postgres://{0}@127.0.0.1:{1}/{2}?sslmode=disable" -f $dsnUserPass, $activePort, $dbAutonomy)
      $raceFlags = @()
      if (-not $SkipRace) { $raceFlags = @("-race") }
      Step-Log "   running PG integration: ./internal/autonomy/store/pg $raceFlags"
      $autonomyOut = & go test @raceFlags -timeout 15m -v -count=1 -tags=integration ./internal/autonomy/store/pg 2>&1
      $autonomyCode = $LASTEXITCODE
      $autonomyPass = @($autonomyOut | Where-Object { $_ -match '^--- PASS:' }).Count
      if ($autonomyCode -ne 0 -or -not ($autonomyOut -match '^--- PASS: TestPG17Autonomy') -or ($autonomyOut -match '^\s*--- SKIP:')) {
        Show-PgFailure $autonomyOut
        throw "PG integration failed or skipped: internal/autonomy/store/pg"
      }
      Step-Log ("     autonomy/store/pg OK (pass={0}, skip=0)" -f $autonomyPass)

      # 8a. internal/adapters/postgres
      $env:FISH_REFACTOR_DSN = ("postgres://{0}@127.0.0.1:{1}/{2}?sslmode=disable" -f $dsnUserPass, $activePort, $dbPostgres)
      Step-Log "   running PG integration: ./internal/adapters/postgres"
      $pgOut1 = & go test -timeout 15m -v -count=1 ./internal/adapters/postgres 2>&1
      $pgCode1 = $LASTEXITCODE
      $pass1 = @($pgOut1 | Where-Object { $_ -match '^--- PASS:' }).Count
      $skip1 = @($pgOut1 | Where-Object { $_ -match '^--- SKIP:' }).Count
      if ($pgCode1 -ne 0 -or $pass1 -eq 0) {
        Show-PgFailure $pgOut1
        throw ("PG integration failed: internal/adapters/postgres (exit={0}, pass={1}, skip={2})" -f $pgCode1, $pass1, $skip1)
      }
      Step-Log ("     adapters/postgres OK (pass={0}, skip={1})" -f $pass1, $skip1)

      # 8b. internal/app (with dedicated FISH_CONTINUITY_TEST_DSN so TestOfflineContinuityPostgresEndToEnd MUST execute)
      $env:FISH_REFACTOR_DSN = ("postgres://{0}@127.0.0.1:{1}/{2}?sslmode=disable" -f $dsnUserPass, $activePort, $dbApp)
      $env:FISH_CONTINUITY_TEST_DSN = ("postgres://{0}@127.0.0.1:{1}/{2}?sslmode=disable" -f $dsnUserPass, $activePort, $dbContinuity)
      Step-Log "   running PG integration: ./internal/app (with FISH_CONTINUITY_TEST_DSN)"
      $pgOut2 = & go test -timeout 15m -v -count=1 ./internal/app 2>&1
      $pgCode2 = $LASTEXITCODE
      $pass2 = @($pgOut2 | Where-Object { $_ -match '^--- PASS:' }).Count
      $skip2 = @($pgOut2 | Where-Object { $_ -match '^--- SKIP:' }).Count
      $contPassed = @($pgOut2 | Where-Object { $_ -match '^--- PASS: TestOfflineContinuityPostgresEndToEnd\b' }).Count
      $contSkipped = @($pgOut2 | Where-Object { $_ -match '^--- SKIP: TestOfflineContinuityPostgresEndToEnd\b' }).Count
      if ($pgCode2 -ne 0 -or $contPassed -lt 1 -or $contSkipped -gt 0) {
        Show-PgFailure $pgOut2
        throw ("PG integration failed: internal/app (exit={0}, pass={1}, skip={2}, continuityPass={3}, continuitySkip={4})" -f $pgCode2, $pass2, $skip2, $contPassed, $contSkipped)
      }
      Step-Log ("     internal/app OK (pass={0}, skip={1}, TestOfflineContinuityPostgresEndToEnd=PASS)" -f $pass2, $skip2)
      Remove-Item env:FISH_REFACTOR_DSN -ErrorAction SilentlyContinue
      Remove-Item env:FISH_CONTINUITY_TEST_DSN -ErrorAction SilentlyContinue

      # 8c. internal/adapters/bilibili
      $env:FISH_BILI_REPLAY_TEST_DSN = ("postgres://{0}@127.0.0.1:{1}/{2}?sslmode=disable" -f $dsnUserPass, $activePort, $dbBili)
      Step-Log "   running PG integration: ./internal/adapters/bilibili"
      $pgOut3 = & go test -timeout 15m -v -count=1 ./internal/adapters/bilibili 2>&1
      $pgCode3 = $LASTEXITCODE
      $pass3 = @($pgOut3 | Where-Object { $_ -match '^--- PASS:' }).Count
      $skip3 = @($pgOut3 | Where-Object { $_ -match '^--- SKIP:' }).Count
      if ($pgCode3 -ne 0 -or $pass3 -eq 0) {
        Show-PgFailure $pgOut3
        throw ("PG integration failed: internal/adapters/bilibili (exit={0}, pass={1}, skip={2})" -f $pgCode3, $pass3, $skip3)
      }
      Step-Log ("     adapters/bilibili OK (pass={0}, skip={1})" -f $pass3, $skip3)
      # 8d. internal/adapters/inmem
      $env:FISH_REFACTOR_DSN = ("postgres://{0}@127.0.0.1:{1}/{2}?sslmode=disable" -f $dsnUserPass, $activePort, $dbInmem)
      $pgOut4 = & go test -timeout 15m -v -count=1 ./internal/adapters/inmem 2>&1
      $pgCode4 = $LASTEXITCODE
      $pass4 = @($pgOut4 | Where-Object { $_ -match '^--- PASS:' }).Count
      if ($pgCode4 -ne 0 -or $pass4 -eq 0 -or ($pgOut4 -match '^\s*--- SKIP:') -or -not ($pgOut4 -match '^--- PASS: TestPostgresShadow ')) {
        Show-PgFailure $pgOut4
        throw "PG integration failed or skipped: internal/adapters/inmem"
      }
      Step-Log ("     adapters/inmem OK (pass={0}, skip=0)" -f $pass4)
      Remove-Item env:FISH_REFACTOR_DSN -ErrorAction SilentlyContinue
      Remove-Item env:FISH_BILI_REPLAY_TEST_DSN -ErrorAction SilentlyContinue
    } catch {
      $pgSuiteFailed = $true
      $pgSuiteErrMsg = $_.Exception.Message
    } finally {
      Remove-Item env:FISH_REFACTOR_DSN -ErrorAction SilentlyContinue
      Remove-Item env:FISH_CONTINUITY_TEST_DSN -ErrorAction SilentlyContinue
      Remove-Item env:FISH_BILI_REPLAY_TEST_DSN -ErrorAction SilentlyContinue

      if ($nativeDirCreated) {
        $stoppedOK = $true
        $safeRunPgRoot = Assert-SafeContainedPath $tmpRoot $runPgRoot
        $safePgDataDir = Normalize-CanonicalPath (Assert-SafeContainedPath $safeRunPgRoot $pgDataDir)
        $own = Verify-NativePgOwnership $safePgDataDir $localPgPid $localPgStartTicks $localPgExe
        if ($own.State -eq "unverified") {
          $stoppedOK = $false
          $cleanupErrors.Add("Refusing to stop unverified native PG at $safePgDataDir : $($own.Reason)")
        } elseif ($own.State -eq "no_pidfile" -and $localPgProc -and -not $localPgProc.HasExited) {
          try {
            $localPgProc.Kill()
            if (-not $localPgProc.WaitForExit(5000)) {
              $stoppedOK = $false
              $cleanupErrors.Add("Pre-pidfile native PG handle did not exit within 5s after Kill()")
            }
          } catch {
            $stoppedOK = $false
            $cleanupErrors.Add("Failed terminating pre-pidfile native PG handle: $($_.Exception.Message)")
          }
        } elseif ($own.State -eq "owned_running") {
          if (-not $localPgBin) {
            $stoppedOK = $false
            $cleanupErrors.Add("pg_ctl.exe not found during cleanup for $safePgDataDir")
          } else {
            $pgCtl = Join-Path $localPgBin "pg_ctl.exe"
            $stopRes = Invoke-NativeRaw $pgCtl @("-D", $safePgDataDir, "-m", "fast", "stop") $repoRoot
            $stopCode = $stopRes.ExitCode
            if ($stopCode -ne 0) {
              $statRes = Invoke-NativeRaw $pgCtl @("-D", $safePgDataDir, "status") $repoRoot
              if ($statRes.ExitCode -eq 3) {
                $stopCode = 0
              } else {
                $immRes = Invoke-NativeRaw $pgCtl @("-D", $safePgDataDir, "-m", "immediate", "stop") $repoRoot
                $stopCode = $immRes.ExitCode
              }
            }
            if ($stopCode -ne 0) {
              $stoppedOK = $false
              $cleanupErrors.Add("pg_ctl stop failed for owned PID $($own.Pid) at $safePgDataDir (exit=$stopCode)")
            }
          }
        }
        if ($stoppedOK -and $localPgProc -and -not $localPgProc.HasExited) {
          if (-not $localPgProc.WaitForExit(5000)) {
            $stoppedOK = $false
            $cleanupErrors.Add("Native PG process PID $localPgPid did not exit within 5s; preserving state and data dir.")
          }
        }
        if ($stoppedOK) {
          try {
            if (Test-Path -LiteralPath $safeRunPgRoot) {
              Remove-Item -LiteralPath $safeRunPgRoot -Recurse -Force
            }
            if (Test-Path -LiteralPath $runStateFile) {
              Remove-Item -LiteralPath $runStateFile -Force
            }
          } catch {
            $cleanupErrors.Add("Failed removing native PG temp dir: $($_.Exception.Message)")
          }
        }
      }

      if ($containerId -ne "") {
        if (-not $dockerCmd) {
          $cleanupErrors.Add("docker CLI missing during cleanup for container $containerId")
        } else {
          $inspRes = Invoke-NativeRaw $dockerCmd.Source @("inspect", "--type", "container", $containerId) $repoRoot
          if ($inspRes.ExitCode -ne 0) {
            if ($inspRes.Stderr -match 'No such (container|object)') {
              if (Test-Path -LiteralPath $runStateFile) {
                Remove-Item -LiteralPath $runStateFile -Force -ErrorAction SilentlyContinue
              }
            } else {
              $cleanupErrors.Add("docker inspect failed for $containerId (exit=$($inspRes.ExitCode)): $($inspRes.Stderr.Trim())")
            }
          } else {
            try {
              $inspObj = @($inspRes.Stdout | ConvertFrom-Json)
              if ($inspObj.Count -lt 1 -or -not $inspObj[0].Config -or -not $inspObj[0].Config.Labels) {
                $cleanupErrors.Add("docker inspect returned no labels for $containerId")
              } else {
                $labels = $inspObj[0].Config.Labels
                $managed = [string]$labels.'rmf.managed'
                $ownerVal = [string]$labels.'rmf.worktree.sha256'
                if ($managed -ne "true" -or $ownerVal -ne $worktreeSha256) {
                  $cleanupErrors.Add("Refusing to remove container $containerId : ownership label mismatch (managed=$managed owner=$ownerVal)")
                } else {
                  $rmRes = Invoke-NativeRaw $dockerCmd.Source @("rm", "-fv", $containerId) $repoRoot
                  if ($rmRes.ExitCode -ne 0) {
                    $cleanupErrors.Add("docker rm -fv $containerId failed (exit=$($rmRes.ExitCode)): $($rmRes.Stderr.Trim())")
                  } elseif (Test-Path -LiteralPath $runStateFile) {
                    Remove-Item -LiteralPath $runStateFile -Force -ErrorAction SilentlyContinue
                  }
                }
              }
            } catch {
              $cleanupErrors.Add("Failed parsing docker inspect JSON for $containerId : $($_.Exception.Message)")
            }
          }
        }
      }
    }

    if ($cleanupErrors.Count -gt 0) {
      foreach ($ce in $cleanupErrors) { Write-Error ("[CLEANUP-FAIL] " + $ce) }
      if ($pgSuiteFailed) { Write-Error ("[PG-FAIL] " + $pgSuiteErrMsg) }
      Fail-Gate "PG resource cleanup failed (state preserved for retry via worktree-cleanup.ps1)"
    }
    if ($pgSuiteFailed) {
      Fail-Gate $pgSuiteErrMsg
    }
  } else {
    Step-Log "8/8 isolated PG17 integration [SKIPPED: pass -WithPG to run]"
  }

  Step-Log "ALL VERIFICATION GATES PASSED."
  exit 0
} finally {
  foreach ($k in $savedTempEnv.Keys) {
    if ($null -eq $savedTempEnv[$k]) {
      Remove-Item ("env:" + $k) -ErrorAction SilentlyContinue
    } else {
      Set-Item ("env:" + $k) $savedTempEnv[$k]
    }
  }
  foreach ($k in $savedFishEnv.Keys) {
    Set-Item ("env:" + $k) $savedFishEnv[$k]
  }
  if ($lockStream) {
    $lockStream.Dispose()
    $lockStream = $null
  }
}
