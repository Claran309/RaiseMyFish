# RaiseMyFish Worktree Resource Cleanup (ASCII-safe for PowerShell 5.1+)
param(
  [switch]$Quiet
)
$ErrorActionPreference = "Stop"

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

# Parse Windows command line into arguments and extract the exact -D / --pgdata path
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

function Invoke-NativeRaw([string]$ExePath, [string[]]$ArgList, [string]$WorkDir) {
  $psi = [Diagnostics.ProcessStartInfo]::new()
  $psi.FileName = $ExePath
  $escaped = foreach ($a in $ArgList) {
    if ($a -match '[\s"]') { '"' + ($a -replace '"', '\"') + '"' } else { $a }
  }
  $psi.Arguments = ($escaped -join ' ')
  $psi.WorkingDirectory = $WorkDir
  $psi.UseShellExecute = $false
  $psi.RedirectStandardOutput = $true
  $psi.RedirectStandardError = $true
  $psi.CreateNoWindow = $true

  $proc = [Diagnostics.Process]::new()
  $proc.StartInfo = $psi
  $null = $proc.Start()
  $stdoutMs = [IO.MemoryStream]::new()
  $stderrMs = [IO.MemoryStream]::new()
  $outTask = $proc.StandardOutput.BaseStream.CopyToAsync($stdoutMs)
  $errTask = $proc.StandardError.BaseStream.CopyToAsync($stderrMs)
  $proc.WaitForExit()
  [Threading.Tasks.Task]::WaitAll(@($outTask, $errTask))

  $res = [PSCustomObject]@{
    ExitCode = $proc.ExitCode
    Stdout   = [Text.Encoding]::UTF8.GetString($stdoutMs.ToArray())
    Stderr   = [Text.Encoding]::UTF8.GetString($stderrMs.ToArray())
  }
  $stdoutMs.Dispose()
  $stderrMs.Dispose()
  $proc.Dispose()
  return $res
}

function Find-LocalPgBin {
  $candidates = @(
    "C:\Program Files\PostgreSQL\17\bin",
    "C:\Program Files\PostgreSQL\18\bin"
  )
  foreach ($c in $candidates) {
    if (Test-Path (Join-Path $c "pg_ctl.exe")) { return $c }
  }
  $cmd = Get-Command pg_ctl -ErrorAction SilentlyContinue
  if ($cmd) { return (Split-Path -Parent $cmd.Source) }
  return $null
}

# Verify a native PG postmaster process truly belongs to this worktree before sending any stop signal
function Verify-NativePgOwnership([string]$safePgData, [object]$runRecord, [string]$expectedWorktreeSha) {
  $pidFile = Join-Path $safePgData "postmaster.pid"
  $hasPidFile = Test-Path -LiteralPath $pidFile
  $pidNum = 0

  if ($hasPidFile) {
    $lines = @(Get-Content -LiteralPath $pidFile -ErrorAction Stop)
    if ($lines.Count -lt 2) {
      return [PSCustomObject]@{ State = "unverified"; Reason = "postmaster.pid malformed (<2 lines)" }
    }
    if (-not [int]::TryParse($lines[0].Trim(), [ref]$pidNum) -or $pidNum -le 0) {
      return [PSCustomObject]@{ State = "unverified"; Reason = "postmaster.pid invalid PID" }
    }
    $pidDataDir = Normalize-CanonicalPath $lines[1].Trim()
    if (-not $pidDataDir.Equals($safePgData, [StringComparison]::OrdinalIgnoreCase)) {
      return [PSCustomObject]@{ State = "unverified"; Reason = "postmaster.pid data dir mismatch ($pidDataDir != $safePgData)" }
    }
  } else {
    if ($null -eq $runRecord) {
      return [PSCustomObject]@{ State = "not_running"; Reason = "no postmaster.pid and no active-run record" }
    }
    if ($runRecord.worktreeSha256 -ne $expectedWorktreeSha) {
      return [PSCustomObject]@{ State = "unverified"; Reason = "no postmaster.pid and run record worktreeSha256 mismatch" }
    }
    if (-not [int]::TryParse(([string]$runRecord.pid).Trim(), [ref]$pidNum) -or $pidNum -le 0) {
      return [PSCustomObject]@{ State = "unverified"; Reason = "no postmaster.pid and run record PID invalid" }
    }
  }

  $proc = $null
  try {
    $proc = [Diagnostics.Process]::GetProcessById($pidNum)
  } catch [ArgumentException] {
    return [PSCustomObject]@{ State = "not_running"; Reason = "PID $pidNum not running" }
  } catch {
    return [PSCustomObject]@{ State = "unverified"; Reason = ("Failed opening process handle for PID {0}: {1}" -f $pidNum, $_.Exception.Message) }
  }

  $keepHandle = $false
  try {
    # Pin the native OS process handle BEFORE reading StartTime / HasExited / CIM so Kill() & WaitForExit() reuse the exact handle
    $safeHandle = $null
    try {
      $safeHandle = $proc.SafeHandle
    } catch {
      return [PSCustomObject]@{ State = "unverified"; Reason = ("Failed pinning native SafeHandle for PID {0}: {1}" -f $pidNum, $_.Exception.Message) }
    }
    if ($null -eq $safeHandle -or $safeHandle.IsInvalid -or $safeHandle.IsClosed) {
      return [PSCustomObject]@{ State = "unverified"; Reason = ("Invalid or closed SafeHandle for PID {0}" -f $pidNum) }
    }

    if ($proc.HasExited) {
      return [PSCustomObject]@{ State = "not_running"; Reason = "PID $pidNum already exited" }
    }

    if ($null -eq $runRecord) {
      return [PSCustomObject]@{ State = "unverified"; Reason = "missing active-run ownership record for live PID $pidNum at $safePgData" }
    }
    if ($runRecord.worktreeSha256 -ne $expectedWorktreeSha) {
      return [PSCustomObject]@{ State = "unverified"; Reason = "run record worktreeSha256 mismatch" }
    }
    if ([int]$runRecord.pid -ne $pidNum) {
      return [PSCustomObject]@{ State = "unverified"; Reason = "run record PID ($($runRecord.pid)) != postmaster.pid ($pidNum)" }
    }
    $recDataDir = Normalize-CanonicalPath ([string]$runRecord.pgDataDir)
    if (-not $recDataDir.Equals($safePgData, [StringComparison]::OrdinalIgnoreCase)) {
      return [PSCustomObject]@{ State = "unverified"; Reason = "run record pgDataDir mismatch ($recDataDir != $safePgData)" }
    }

    $handleTicks = [int64]0
    try {
      $handleTicks = $proc.StartTime.ToUniversalTime().Ticks
    } catch {
      return [PSCustomObject]@{ State = "unverified"; Reason = ("Failed reading StartTime from handle PID {0}: {1}" -f $pidNum, $_.Exception.Message) }
    }
    $recTicks = [int64]$runRecord.processStartUtcTicks
    $handleDeltaSec = [Math]::Abs(($handleTicks - $recTicks) / [double][TimeSpan]::TicksPerSecond)
    if ($handleDeltaSec -gt 5.0) {
      return [PSCustomObject]@{ State = "unverified"; Reason = ("handle start time mismatch (delta={0:F2}s); refusing possible PID reuse" -f $handleDeltaSec) }
    }

    $wmi = $null
    try {
      $wmi = Get-CimInstance Win32_Process -Filter ("ProcessId = " + $pidNum) -ErrorAction Stop
    } catch {
      return [PSCustomObject]@{ State = "unverified"; Reason = ("CIM query failed for PID {0}: {1}" -f $pidNum, $_.Exception.Message) }
    }
    if (-not $wmi) {
      if ($proc.HasExited) {
        return [PSCustomObject]@{ State = "not_running"; Reason = "process $pidNum exited during verification" }
      }
      return [PSCustomObject]@{ State = "unverified"; Reason = ("PID {0} is alive but CIM returned no process row" -f $pidNum) }
    }
    $recExe = Normalize-CanonicalPath ([string]$runRecord.exePath)
    $actualExe = Normalize-CanonicalPath ([string]$wmi.ExecutablePath)
    if ($actualExe -eq "" -or -not $actualExe.Equals($recExe, [StringComparison]::OrdinalIgnoreCase)) {
      return [PSCustomObject]@{ State = "unverified"; Reason = "executable mismatch ($actualExe != $recExe)" }
    }

    $actualTicks = $wmi.CreationDate.ToUniversalTime().Ticks
    $wmiRecDeltaSec = [Math]::Abs(($actualTicks - $recTicks) / [double][TimeSpan]::TicksPerSecond)
    $wmiHandleDeltaSec = [Math]::Abs(($actualTicks - $handleTicks) / [double][TimeSpan]::TicksPerSecond)
    if ($wmiRecDeltaSec -gt 5.0 -or $wmiHandleDeltaSec -gt 2.0) {
      return [PSCustomObject]@{ State = "unverified"; Reason = ("CIM/handle start time mismatch (recDelta={0:F2}s, handleDelta={1:F2}s)" -f $wmiRecDeltaSec, $wmiHandleDeltaSec) }
    }

    $extractedDir = Extract-PgDataDirFromCommandLine ([string]$wmi.CommandLine)
    if ($extractedDir -eq "") {
      return [PSCustomObject]@{ State = "unverified"; Reason = "process command line has no parseable -D data directory" }
    }
    $normCmdDir = Normalize-CanonicalPath $extractedDir
    if (-not $normCmdDir.Equals($safePgData, [StringComparison]::OrdinalIgnoreCase)) {
      return [PSCustomObject]@{ State = "unverified"; Reason = "command line -D path mismatch ($normCmdDir != $safePgData)" }
    }

    $keepHandle = $true
    if (-not $hasPidFile) {
      return [PSCustomObject]@{ State = "owned_running_no_pidfile"; Pid = $pidNum; Process = $proc; Reason = "verified pre-pidfile owned process" }
    }
    return [PSCustomObject]@{ State = "owned_running"; Pid = $pidNum; Process = $proc; Reason = "verified" }
  } finally {
    if (-not $keepHandle -and $proc) {
      $proc.Dispose()
    }
  }
}

$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
$tmpRoot = Join-Path $repoRoot ".worktree-tmp"
$runsDir = Join-Path $tmpRoot "active-runs"

# Derive canonical 256-bit ownership hash solely from current repoRoot (never trust env.json)
$sha = [Security.Cryptography.SHA256]::Create()
$hashBytes = $sha.ComputeHash([Text.Encoding]::UTF8.GetBytes($repoRoot.ToLowerInvariant()))
$worktreeSha256 = ([BitConverter]::ToString($hashBytes)).Replace("-", "").ToLowerInvariant()

# Acquire lock outside .worktree-tmp (in git admin dir) so init, verify, and full removal of .worktree-tmp are serialized
$lockStream = Acquire-WorktreeLock (Get-WorktreeLockPath $repoRoot) 10
$errors = [Collections.Generic.List[string]]::new()

try {
  if (Test-Path -LiteralPath $tmpRoot) {
    $null = Assert-SafeContainedPath $repoRoot $tmpRoot
  }

  # 1. Load active-runs ownership records
  $localRunsByDir = @{}
  $trackedDockerIds = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)
  $hasDockerRunState = $false
  if (Test-Path -LiteralPath $runsDir) {
    $stateFiles = @(Get-ChildItem -LiteralPath $runsDir -File -Filter "*.json" -ErrorAction SilentlyContinue)
    foreach ($sf in $stateFiles) {
      try {
        $rec = Get-Content -Raw -Encoding UTF8 -LiteralPath $sf.FullName | ConvertFrom-Json
        if ($rec.backend -eq "docker") {
          $hasDockerRunState = $true
          if ($rec.containerId -and ($rec.worktreeSha256 -eq $worktreeSha256)) {
            $null = $trackedDockerIds.Add([string]$rec.containerId)
          } elseif ($rec.worktreeSha256 -ne $worktreeSha256) {
            $errors.Add("Docker run state $($sf.Name) belongs to another worktree; refusing cleanup.")
          }
        } elseif ($rec.backend -eq "local") {
          if ($rec.worktreeSha256 -ne $worktreeSha256) {
            $errors.Add("Local run state $($sf.Name) belongs to another worktree; refusing cleanup.")
          } elseif ($rec.pgDataDir) {
            $normKey = (Normalize-CanonicalPath ([string]$rec.pgDataDir)).ToLowerInvariant()
            $localRunsByDir[$normKey] = $rec
          } else {
            $errors.Add("Local run state $($sf.Name) missing pgDataDir; refusing cleanup.")
          }
        }
      } catch {
        $errors.Add("Unreadable run state file $($sf.Name): $($_.Exception.Message)")
      }
    }
  }

  # 2. Stop and remove native PG17 clusters strictly under $tmpRoot\pg17* AFTER full process ownership verification
  $handledLocalKeys = [Collections.Generic.HashSet[string]]::new([StringComparer]::OrdinalIgnoreCase)
  if (Test-Path -LiteralPath $tmpRoot) {
    $pgDirs = @(Get-ChildItem -LiteralPath $tmpRoot -Directory -Filter "pg17*" -ErrorAction SilentlyContinue)
    foreach ($dir in $pgDirs) {
      $pgDir = $dir.FullName
      try {
        $safePgDir = Assert-SafeContainedPath $tmpRoot $pgDir
      } catch {
        $errors.Add("Unsafe PG directory skipped: $($_.Exception.Message)")
        continue
      }
      $pgData = Join-Path $safePgDir "pgdata"
      try {
        $safePgData = Assert-SafeContainedPath $safePgDir $pgData
      } catch {
        $errors.Add("Unsafe PG data dir skipped: $($_.Exception.Message)")
        continue
      }
      $recKey = $safePgData.ToLowerInvariant()
      $null = $handledLocalKeys.Add($recKey)
      $runRec = if ($localRunsByDir.ContainsKey($recKey)) { $localRunsByDir[$recKey] } else { $null }
      if ((Test-Path -LiteralPath $safePgData) -or ($null -ne $runRec)) {
        $own = Verify-NativePgOwnership $safePgData $runRec $worktreeSha256
        $ownFailed = $false
        try {
          if ($own.State -eq "unverified") {
            $errors.Add("Refusing to stop unverified native PG at $safePgData : $($own.Reason)")
            $ownFailed = $true
          } elseif ($own.State -eq "owned_running_no_pidfile") {
            try {
              if (-not $own.Process.HasExited) {
                $own.Process.Kill()
              }
              if (-not $own.Process.WaitForExit(5000)) {
                $errors.Add("Pre-pidfile owned native PG PID $($own.Pid) at $safePgData still alive after Kill(); keeping state.")
                $ownFailed = $true
              }
            } catch {
              $errors.Add("Failed stopping pre-pidfile owned PG PID $($own.Pid) at $safePgData : $($_.Exception.Message)")
              $ownFailed = $true
            }
          } elseif ($own.State -eq "owned_running") {
            $pgBin = Find-LocalPgBin
            if (-not $pgBin) {
              $errors.Add("pg_ctl.exe not found; cannot stop owned PG PID $($own.Pid) at $safePgData")
              $ownFailed = $true
            } else {
              $pgCtl = Join-Path $pgBin "pg_ctl.exe"
              $stopRes = Invoke-NativeRaw $pgCtl @("-D", $safePgData, "-m", "fast", "stop") $repoRoot
              $stopCode = $stopRes.ExitCode
              if ($stopCode -ne 0) {
                if ($own.Process.HasExited) {
                  $stopCode = 0
                } else {
                  $immRes = Invoke-NativeRaw $pgCtl @("-D", $safePgData, "-m", "immediate", "stop") $repoRoot
                  $stopCode = $immRes.ExitCode
                }
              }
              if ($stopCode -ne 0) {
                $errors.Add("Failed to stop owned native PG PID $($own.Pid) at $safePgData (exit=$stopCode)")
                $ownFailed = $true
              } elseif (-not $own.Process.WaitForExit(5000)) {
                $errors.Add("Owned native PG PID $($own.Pid) at $safePgData still alive after stop; keeping state.")
                $ownFailed = $true
              }
            }
          }
        } finally {
          if ($own -and ($own.PSObject.Properties.Name -contains "Process") -and $own.Process) {
            $own.Process.Dispose()
          }
        }
        if ($ownFailed) { continue }
      }
      try {
        Remove-Item -LiteralPath $safePgDir -Recurse -Force
      } catch {
        $errors.Add("Failed to remove $safePgDir : $($_.Exception.Message)")
      }
    }
  }
  foreach ($lk in $localRunsByDir.Keys) {
    if (-not $handledLocalKeys.Contains($lk)) {
      $orphanRec = $localRunsByDir[$lk]
      $orphanPid = 0
      if ([int]::TryParse(([string]$orphanRec.pid).Trim(), [ref]$orphanPid) -and $orphanPid -gt 0) {
        if (Get-Process -Id $orphanPid -ErrorAction SilentlyContinue) {
          $errors.Add("Orphan local run record references live PID $orphanPid outside current pg17* dirs; keeping state.")
        }
      }
    }
  }

  # 3. Remove ONLY Docker containers carrying this worktree's exact SHA256 ownership label (JSON inspect, -v removes anonymous volumes)
  $dockerCmd = Get-Command docker -ErrorAction SilentlyContinue
  $dockerReady = $false
  if ($dockerCmd) {
    $infoRes = Invoke-NativeRaw $dockerCmd.Source @("info") $repoRoot
    if ($infoRes.ExitCode -eq 0) { $dockerReady = $true }
  }

  if ($hasDockerRunState -and -not $dockerReady) {
    $errors.Add("Docker run state exists but Docker daemon is unavailable; keeping .worktree-tmp for retry.")
  } elseif ($dockerReady) {
    $psRes = Invoke-NativeRaw $dockerCmd.Source @(
      "ps", "-aq",
      "--filter", "label=rmf.managed=true",
      "--filter", ("label=rmf.worktree.sha256=" + $worktreeSha256)
    ) $repoRoot
    if ($psRes.ExitCode -ne 0) {
      $errors.Add("docker ps failed (exit=$($psRes.ExitCode)): $($psRes.Stderr.Trim())")
    } else {
      $allIds = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)
      foreach ($cid in ($psRes.Stdout -split "`r?`n")) {
        if ($cid -and $cid.Trim() -ne "") { $null = $allIds.Add($cid.Trim()) }
      }
      foreach ($cid in $trackedDockerIds) {
        $null = $allIds.Add($cid)
      }
      foreach ($cid in $allIds) {
        $inspRes = Invoke-NativeRaw $dockerCmd.Source @("inspect", "--type", "container", $cid) $repoRoot
        if ($inspRes.ExitCode -ne 0) {
          if ($inspRes.Stderr -match 'No such (container|object)') {
            continue
          }
          $errors.Add("docker inspect failed for $cid (exit=$($inspRes.ExitCode)): $($inspRes.Stderr.Trim())")
          continue
        }
        try {
          $inspObj = @($inspRes.Stdout | ConvertFrom-Json)
          if ($inspObj.Count -lt 1 -or -not $inspObj[0].Config -or -not $inspObj[0].Config.Labels) {
            $errors.Add("docker inspect returned no labels for $cid; refusing removal.")
            continue
          }
          $labels = $inspObj[0].Config.Labels
          $managed = [string]$labels.'rmf.managed'
          $ownerVal = [string]$labels.'rmf.worktree.sha256'
        } catch {
          $errors.Add("Failed parsing docker inspect JSON for $cid : $($_.Exception.Message)")
          continue
        }
        if ($managed -ne "true" -or $ownerVal -ne $worktreeSha256) {
          $errors.Add("Refusing to remove Docker container $cid : ownership label mismatch (managed=$managed owner=$ownerVal)")
          continue
        }
        $rmRes = Invoke-NativeRaw $dockerCmd.Source @("rm", "-fv", $cid) $repoRoot
        if ($rmRes.ExitCode -ne 0) {
          $errors.Add("docker rm -fv $cid failed (exit=$($rmRes.ExitCode)): $($rmRes.Stderr.Trim())")
        }
      }
    }
  }

  if ($errors.Count -gt 0) {
    foreach ($e in $errors) {
      Write-Error ("[worktree-cleanup] " + $e)
    }
    exit 1
  }

  # Remove .worktree-tmp WHILE STILL HOLDING THE EXTERNAL LOCK
  if (Test-Path -LiteralPath $tmpRoot) {
    Remove-Item -LiteralPath $tmpRoot -Recurse -Force
    if (Test-Path -LiteralPath $tmpRoot) {
      Write-Error ("[worktree-cleanup] Failed to remove " + $tmpRoot)
      exit 1
    }
  }

  if (-not $Quiet) {
    Write-Output ("[worktree-cleanup] Clean: removed {0}" -f $tmpRoot)
  }
  exit 0
} finally {
  if ($lockStream) {
    $lockStream.Dispose()
    $lockStream = $null
  }
}
