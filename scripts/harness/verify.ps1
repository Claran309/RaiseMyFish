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

# Lossless raw-bytes Git invocation helper (never mangles UTF-8 paths in PowerShell 5.1)
function Invoke-GitRaw([string[]]$GitArgs, [byte[]]$StdinBytes = $null) {
  $psi = [Diagnostics.ProcessStartInfo]::new()
  $psi.FileName = (Get-Command git -ErrorAction Stop).Source
  $escaped = foreach ($a in $GitArgs) {
    if ($a -match '[\s"]') { '"' + ($a -replace '"', '\"') + '"' } else { $a }
  }
  $psi.Arguments = ($escaped -join ' ')
  $psi.WorkingDirectory = $repoRoot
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

  $res = [PSCustomObject]@{
    ExitCode    = $proc.ExitCode
    StdoutBytes = $stdoutMs.ToArray()
    Stderr      = [Text.Encoding]::UTF8.GetString($stderrMs.ToArray())
  }
  $stdoutMs.Dispose()
  $stderrMs.Dispose()
  $proc.Dispose()
  return $res
}

function Split-NullUtf8([byte[]]$bytes) {
  $list = [Collections.Generic.List[string]]::new()
  if ($null -eq $bytes -or $bytes.Length -eq 0) { return $list }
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
  return $list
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

# 0. Initialize worktree temp workspace & acquire exclusive per-worktree lock
$initScript = Join-Path $PSScriptRoot "worktree-init.ps1"
& $initScript -Quiet
if ($LASTEXITCODE -ne 0) { Fail-Gate "worktree-init.ps1 failed" }

$tmpRoot = Assert-SafeContainedPath $repoRoot (Join-Path $repoRoot ".worktree-tmp")
$runsDir = Assert-SafeContainedPath $tmpRoot (Join-Path $tmpRoot "active-runs")
$envInfo = Get-Content -Raw -Encoding UTF8 -LiteralPath (Join-Path $tmpRoot "env.json") | ConvertFrom-Json

# Derive canonical 256-bit ownership hash solely from current repoRoot
$sha = [Security.Cryptography.SHA256]::Create()
$hashBytes = $sha.ComputeHash([Text.Encoding]::UTF8.GetBytes($repoRoot.ToLowerInvariant()))
$worktreeSha256 = ([BitConverter]::ToString($hashBytes)).Replace("-", "").ToLowerInvariant()
$shortHash = $worktreeSha256.Substring(0, 12)

$lockStream = Acquire-WorktreeLock (Join-Path $tmpRoot "harness.lock") 10

$savedTempEnv = @{
  GOTMPDIR = $env:GOTMPDIR
  GOCACHE  = $env:GOCACHE
  TMP      = $env:TMP
  TEMP     = $env:TEMP
}
$env:GOTMPDIR = Assert-SafeContainedPath $tmpRoot (Join-Path $tmpRoot "go")
$env:GOCACHE = Assert-SafeContainedPath $tmpRoot (Join-Path $tmpRoot "gocache")
$env:TMP = $env:GOTMPDIR
$env:TEMP = $env:GOTMPDIR

# Clear host FISH_* variables to prevent accidental production/LIVE leakage
$savedFishEnv = @{}
foreach ($item in (Get-ChildItem env:FISH_* -ErrorAction SilentlyContinue)) {
  $savedFishEnv[$item.Name] = $item.Value
  Remove-Item ("env:" + $item.Name) -ErrorAction SilentlyContinue
}

try {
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

  # 4. V2 Architecture boundaries (exact go list std allowlists) & Go EmbedFiles migration check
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

  # Validate Go's actual //go:embed schema/*.sql file list (catches hidden .sql files too)
  $embedRaw = @(& go list -f '{{range .EmbedFiles}}{{.}} {{end}}' ./internal/adapters/postgres)
  if ($LASTEXITCODE -ne 0) { Fail-Gate "go list EmbedFiles ./internal/adapters/postgres failed (exit=$LASTEXITCODE)" }
  $migNames = @(($embedRaw -join " ").Trim() -split '\s+' | Where-Object { $_ -like 'schema/*.sql' } | Sort-Object)
  if ($migNames.Count -eq 0) {
    Fail-Gate "No embedded schema/*.sql migration files found in ./internal/adapters/postgres"
  }
  $prevNum = 0
  $seenNums = @{}
  foreach ($mn in $migNames) {
    $leaf = [IO.Path]::GetFileName($mn)
    if ($leaf -notmatch '^(\d{4})_') { Fail-Gate ("Invalid embedded migration filename: " + $mn) }
    $num = [int]$Matches[1]
    if ($seenNums.ContainsKey($num)) { Fail-Gate ("Duplicate migration sequence number: {0:D4}" -f $num) }
    if ($num -le $prevNum) { Fail-Gate ("Non-monotonic migration sequence: " + $mn) }
    $seenNums[$num] = $mn
    $prevNum = $num
  }
  Step-Log ("   arch boundaries OK; migrations monotonic 0001..{0:D4} ({1} embedded files)" -f $prevNum, $migNames.Count)

  # 5. Lossless UTF-8 Privacy & Index Hygiene Gate
  Step-Log ("5/8 UTF-8 privacy & index hygiene gate (mode={0})..." -f $ScanMode)
  $igRes = Invoke-GitRaw @("-c", "core.quotepath=false", "ls-files", "-z", "-ci", "--exclude-standard")
  if ($igRes.ExitCode -ne 0) {
    Fail-Gate ("git ls-files -z -ci failed (exit={0}): {1}" -f $igRes.ExitCode, $igRes.Stderr)
  }
  $igTracked = Split-NullUtf8 $igRes.StdoutBytes

  if ($BaseRef -ne "") {
    $verifyBase = Invoke-GitRaw @("rev-parse", "--verify", "--quiet", ($BaseRef + "^{commit}"))
    if ($verifyBase.ExitCode -ne 0) {
      Fail-Gate ("Invalid -BaseRef commit: {0}" -f $BaseRef)
    }
    $baseTreeRes = Invoke-GitRaw @("-c", "core.quotepath=false", "ls-tree", "-r", "-z", "--name-only", $BaseRef)
    if ($baseTreeRes.ExitCode -ne 0) {
      Fail-Gate ("git ls-tree {0} failed (exit={1}): {2}" -f $BaseRef, $baseTreeRes.ExitCode, $baseTreeRes.Stderr)
    }
    $baseSet = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)
    if ($baseTreeRes.StdoutBytes.Length -gt 0) {
      $ciRes = Invoke-GitRaw @("-c", "core.quotepath=false", "check-ignore", "-z", "--stdin", "--no-index") $baseTreeRes.StdoutBytes
      if ($ciRes.ExitCode -ne 0 -and $ciRes.ExitCode -ne 1) {
        Fail-Gate ("git check-ignore failed (exit={0}): {1}" -f $ciRes.ExitCode, $ciRes.Stderr)
      }
      foreach ($bp in (Split-NullUtf8 $ciRes.StdoutBytes)) {
        $null = $baseSet.Add($bp)
      }
    }
    $addedIg = [Collections.Generic.List[string]]::new()
    foreach ($p in $igTracked) {
      if (-not $baseSet.Contains($p)) { $addedIg.Add($p) }
    }
    if ($addedIg.Count -gt 0) {
      foreach ($p in $addedIg) { Write-Output ("  [NEW-IGNORED-TRACKED] " + $p) }
      Fail-Gate ("Detected {0} newly tracked ignored path(s) relative to {1}" -f $addedIg.Count, $BaseRef)
    }
  } elseif ($igTracked.Count -gt 0) {
    foreach ($p in $igTracked) { Write-Output ("  [IGNORED-TRACKED] " + $p) }
    Fail-Gate ("Detected {0} tracked file(s) matching .gitignore" -f $igTracked.Count)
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

  # Read all target Git blobs via a single cat-file --batch call (cannot be masked by clean working tree)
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
      $pos += $sz + 1  # skip trailing LF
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

  # In auto mode, also scan unstaged working-tree modifications so neither staged nor unstaged leaks slip past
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
    & go test -timeout 20m -race -count=1 ./internal/core/... ./internal/runtime/... ./internal/trace/...
    if ($LASTEXITCODE -ne 0) { Fail-Gate "go test -race failed" }
  }

  & go build ./...
  if ($LASTEXITCODE -ne 0) { Fail-Gate "go build ./... failed" }

  # 8. Optional isolated PG17 integration suite (4 isolated _test DBs + run-scoped resources + bind retry)
  if ($WithPG) {
    $selectedBackend = $PgBackend
    if ($selectedBackend -eq "auto") {
      $dockerOK = $false
      $dockerCmd = Get-Command docker -ErrorAction SilentlyContinue
      if ($dockerCmd) {
        $oldPref = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        $null = & docker info 2>$null
        if ($LASTEXITCODE -eq 0) { $dockerOK = $true }
        $ErrorActionPreference = $oldPref
      }
      if ($dockerOK) { $selectedBackend = "docker" } else { $selectedBackend = "local" }
    }

    $runId = "{0}_{1}" -f (Get-Date -Format "yyyyMMddHHmmss"), ([Guid]::NewGuid().ToString("N").Substring(0, 6))
    $runStateFile = Assert-SafeContainedPath $runsDir (Join-Path $runsDir ("$runId.json"))
    $runPgRoot = Assert-SafeContainedPath $tmpRoot (Join-Path $tmpRoot ("pg17-$runId"))
    $pgDataDir = Join-Path $runPgRoot "pgdata"
    $pgLogFile = Join-Path $runPgRoot "pg.log"
    $runContainerName = "rmf-pg17-$shortHash-$runId"

    $dbPostgres = "rmf_pg_${shortHash}_test"
    $dbApp = "rmf_app_${shortHash}_test"
    $dbContinuity = "rmf_cont_${shortHash}_test"
    $dbBili = "rmf_bili_${shortHash}_test"

    $portRangeStart = 56000
    $portRangeEnd = 58999
    $portRangeSpan = $portRangeEnd - $portRangeStart + 1
    $baseOffset = (([int]$hashBytes[0] * 256) + [int]$hashBytes[1]) % $portRangeSpan

    $localPgBin = Find-LocalPgBin
    $nativeDirCreated = $false
    $localPgProc = $null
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
          $oldPref = $ErrorActionPreference
          $ErrorActionPreference = "Continue"
          $cidOut = & docker create --name $runContainerName `
            --label "rmf.managed=true" `
            --label ("rmf.worktree.sha256=" + $worktreeSha256) `
            --label ("rmf.run.id=" + $runId) `
            -e POSTGRES_USER=fish -e POSTGRES_PASSWORD=fish -e POSTGRES_DB=postgres `
            -p ("127.0.0.1:{0}:5432" -f $tryPort) `
            pgvector/pgvector:pg17 2>&1
          $createCode = $LASTEXITCODE
          $ErrorActionPreference = $oldPref
          if ($createCode -ne 0) {
            throw ("docker create failed (exit={0}): {1}" -f $createCode, ($cidOut -join " "))
          }
          $containerId = ($cidOut | Select-Object -Last 1).ToString().Trim()
          $stateObj = [ordered]@{
            runId          = $runId
            backend        = "docker"
            worktreeSha256 = $worktreeSha256
            containerId    = $containerId
            port           = $tryPort
            createdAt      = (Get-Date).ToString("o")
          }
          [IO.File]::WriteAllText($runStateFile, ($stateObj | ConvertTo-Json -Depth 3), [Text.UTF8Encoding]::new($false))

          $oldPref = $ErrorActionPreference
          $ErrorActionPreference = "Continue"
          $startOut = & docker start $containerId 2>&1
          $startCode = $LASTEXITCODE
          $ErrorActionPreference = $oldPref
          if ($startCode -ne 0) {
            $startMsg = ($startOut -join " ")
            $oldPref = $ErrorActionPreference
            $ErrorActionPreference = "Continue"
            $null = & docker rm -fv $containerId 2>$null
            $rmCode = $LASTEXITCODE
            $ErrorActionPreference = $oldPref
            if ($rmCode -ne 0) {
              throw ("docker start failed ($startMsg) AND cleanup docker rm -fv $containerId failed (exit=$rmCode)")
            }
            $containerId = ""
            Remove-Item -LiteralPath $runStateFile -Force -ErrorAction SilentlyContinue
            if ($startMsg -match 'port is already allocated|address already in use|bind:') {
              Step-Log ("   port {0} bind conflict on Docker start, retrying next port..." -f $tryPort)
              continue
            }
            throw ("docker start failed (exit={0}): {1}" -f $startCode, $startMsg)
          }

          $ready = $false
          for ($r = 0; $r -lt 30; $r++) {
            $oldPref = $ErrorActionPreference
            $ErrorActionPreference = "Continue"
            & docker exec $containerId pg_isready -h 127.0.0.1 -U fish -d postgres 2>$null | Out-Null
            $ok = ($LASTEXITCODE -eq 0)
            $ErrorActionPreference = $oldPref
            if ($ok) { $ready = $true; break }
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
          $stateObj = [ordered]@{
            runId          = $runId
            backend        = "local"
            worktreeSha256 = $worktreeSha256
            port           = $tryPort
            createdAt      = (Get-Date).ToString("o")
          }
          [IO.File]::WriteAllText($runStateFile, ($stateObj | ConvertTo-Json -Depth 3), [Text.UTF8Encoding]::new($false))

          & (Join-Path $localPgBin "initdb.exe") -D $pgDataDir -U postgres -A trust -E UTF8 --no-locale | Out-Null
          if ($LASTEXITCODE -ne 0) { throw "initdb failed (exit=$LASTEXITCODE)" }

          $pgStdOut = Join-Path $runPgRoot "pg.out.log"
          $pgStdErr = Join-Path $runPgRoot "pg.err.log"
          $pgArgs = ('-D "{0}" -h 127.0.0.1 -p {1}' -f $pgDataDir, $tryPort)
          $localPgProc = Start-Process -FilePath (Join-Path $localPgBin "postgres.exe") -ArgumentList $pgArgs -RedirectStandardOutput $pgStdOut -RedirectStandardError $pgStdErr -WindowStyle Hidden -PassThru
          $ready = $false
          $exitedEarly = $false
          for ($r = 0; $r -lt 60; $r++) {
            if ($localPgProc.HasExited) {
              $exitedEarly = $true
              break
            }
            $oldPref = $ErrorActionPreference
            $ErrorActionPreference = "Continue"
            & (Join-Path $localPgBin "pg_isready.exe") -h 127.0.0.1 -p $tryPort -U postgres -d postgres 2>$null | Out-Null
            $ok = ($LASTEXITCODE -eq 0)
            $ErrorActionPreference = $oldPref
            if ($ok) { $ready = $true; break }
            Start-Sleep -Milliseconds 500
          }
          if (-not $ready) {
            $logTail = ""
            if (Test-Path -LiteralPath $pgStdErr) {
              $logTail += Get-Content -Raw -LiteralPath $pgStdErr -ErrorAction SilentlyContinue
            }
            if (Test-Path -LiteralPath $pgStdOut) {
              $logTail += "`n" + (Get-Content -Raw -LiteralPath $pgStdOut -ErrorAction SilentlyContinue)
            }
            if ($exitedEarly -and ($logTail -match 'could not bind|Address already in use|already in use')) {
              Remove-Item -LiteralPath $runPgRoot -Recurse -Force -ErrorAction SilentlyContinue
              $nativeDirCreated = $false
              $localPgProc = $null
              Remove-Item -LiteralPath $runStateFile -Force -ErrorAction SilentlyContinue
              Step-Log ("   port {0} bind conflict on local PG start, retrying next port..." -f $tryPort)
              continue
            }
            throw ("local postgres.exe did not become ready (exitedEarly={0}): {1}" -f $exitedEarly, $logTail)
          }

          $activePort = $tryPort
          $started = $true
          break
        }
      }

      if (-not $started) {
        throw "Failed to start isolated PG17 after $maxPortAttempts port attempts in $portRangeStart..$portRangeEnd"
      }

      Step-Log ("   isolated PG17 ready on 127.0.0.1:{0} (backend={1})" -f $activePort, $selectedBackend)

      # Verify required extensions (vector, pg_trgm) and create 4 isolated _test databases
      if ($selectedBackend -eq "docker") {
        $extCount = (& docker exec $containerId psql -tA -U fish -d postgres -c "SELECT count(*) FROM pg_available_extensions WHERE name IN ('vector','pg_trgm');" | Out-String).Trim()
        if ($LASTEXITCODE -ne 0 -or $extCount -ne "2") {
          throw ("Required extensions vector/pg_trgm missing in Docker PG17 (count={0})" -f $extCount)
        }
        foreach ($dbName in @($dbPostgres, $dbApp, $dbContinuity, $dbBili)) {
          & docker exec $containerId psql -U fish -d postgres -c ("CREATE DATABASE " + $dbName + ";") | Out-Null
          if ($LASTEXITCODE -ne 0) { throw ("Failed creating DB " + $dbName) }
        }
        $dsnUserPass = "fish:fish"
      } else {
        $extCount = (& (Join-Path $localPgBin "psql.exe") -tA -h 127.0.0.1 -p $activePort -U postgres -d postgres -c "SELECT count(*) FROM pg_available_extensions WHERE name IN ('vector','pg_trgm');" | Out-String).Trim()
        if ($LASTEXITCODE -ne 0 -or $extCount -ne "2") {
          throw ("Required extensions vector/pg_trgm missing in local PG17 (count={0})" -f $extCount)
        }
        foreach ($dbName in @($dbPostgres, $dbApp, $dbContinuity, $dbBili)) {
          & (Join-Path $localPgBin "psql.exe") -h 127.0.0.1 -p $activePort -U postgres -d postgres -c ("CREATE DATABASE " + $dbName + ";") | Out-Null
          if ($LASTEXITCODE -ne 0) { throw ("Failed creating DB " + $dbName) }
        }
        $dsnUserPass = "postgres"
      }

      # 8a. internal/adapters/postgres
      $env:FISH_REFACTOR_DSN = ("postgres://{0}@127.0.0.1:{1}/{2}?sslmode=disable" -f $dsnUserPass, $activePort, $dbPostgres)
      Step-Log "   running PG integration: ./internal/adapters/postgres"
      $pgOut1 = & go test -timeout 15m -v -count=1 ./internal/adapters/postgres 2>&1
      $pgCode1 = $LASTEXITCODE
      $pass1 = @($pgOut1 | Where-Object { $_ -match '^--- PASS:' }).Count
      $skip1 = @($pgOut1 | Where-Object { $_ -match '^--- SKIP:' }).Count
      if ($pgCode1 -ne 0 -or $pass1 -eq 0) {
        $pgOut1 | Select-Object -Last 40 | ForEach-Object { Write-Output $_ }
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
        $pgOut2 | Select-Object -Last 40 | ForEach-Object { Write-Output $_ }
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
        $pgOut3 | Select-Object -Last 40 | ForEach-Object { Write-Output $_ }
        throw ("PG integration failed: internal/adapters/bilibili (exit={0}, pass={1}, skip={2})" -f $pgCode3, $pass3, $skip3)
      }
      Step-Log ("     adapters/bilibili OK (pass={0}, skip={1})" -f $pass3, $skip3)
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
        $safePgDataDir = Assert-SafeContainedPath $safeRunPgRoot $pgDataDir
        $pidFile = Join-Path $safePgDataDir "postmaster.pid"
        if (Test-Path -LiteralPath $pidFile) {
          if (-not $localPgBin) {
            $stoppedOK = $false
            $cleanupErrors.Add("pg_ctl.exe not found during cleanup for $safePgDataDir")
          } else {
            $pgCtl = Join-Path $localPgBin "pg_ctl.exe"
            $oldPref = $ErrorActionPreference
            $ErrorActionPreference = "Continue"
            & $pgCtl -D $safePgDataDir -m fast stop 2>&1 | Out-Null
            $stopCode = $LASTEXITCODE
            if ($stopCode -ne 0) {
              & $pgCtl -D $safePgDataDir status 2>&1 | Out-Null
              if ($LASTEXITCODE -eq 3) {
                $stopCode = 0
              } else {
                & $pgCtl -D $safePgDataDir -m immediate stop 2>&1 | Out-Null
                $stopCode = $LASTEXITCODE
              }
            }
            $ErrorActionPreference = $oldPref
            if ($stopCode -ne 0) {
              $stoppedOK = $false
              $cleanupErrors.Add("pg_ctl stop failed for $safePgDataDir (exit=$stopCode)")
            }
          }
        }
        if ($stoppedOK) {
          if ($localPgProc -and -not $localPgProc.HasExited) {
            $null = $localPgProc.WaitForExit(5000)
          }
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
        $oldPref = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        $ownerLabel = (& docker inspect -f '{{index .Config.Labels "rmf.worktree.sha256"}}' $containerId 2>$null)
        $inspCode = $LASTEXITCODE
        $ErrorActionPreference = $oldPref
        if ($inspCode -eq 0) {
          $ownerVal = ($ownerLabel -join "").Trim()
          if ($ownerVal -ne $worktreeSha256) {
            $cleanupErrors.Add("Refusing to remove container $containerId : ownership label mismatch")
          } else {
            $oldPref = $ErrorActionPreference
            $ErrorActionPreference = "Continue"
            $null = & docker rm -fv $containerId 2>$null
            $rmCode = $LASTEXITCODE
            $ErrorActionPreference = $oldPref
            if ($rmCode -ne 0) {
              $cleanupErrors.Add("docker rm -fv $containerId failed (exit=$rmCode)")
            } elseif (Test-Path -LiteralPath $runStateFile) {
              Remove-Item -LiteralPath $runStateFile -Force -ErrorAction SilentlyContinue
            }
          }
        } elseif (Test-Path -LiteralPath $runStateFile) {
          Remove-Item -LiteralPath $runStateFile -Force -ErrorAction SilentlyContinue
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
  if ($lockStream) {
    $lockStream.Dispose()
    $lockStream = $null
  }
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
}
