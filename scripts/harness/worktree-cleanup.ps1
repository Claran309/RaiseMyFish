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

$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
$tmpRoot = Join-Path $repoRoot ".worktree-tmp"
$runsDir = Join-Path $tmpRoot "active-runs"

# Derive canonical 256-bit ownership hash solely from current repoRoot (never trust env.json)
$sha = [Security.Cryptography.SHA256]::Create()
$hashBytes = $sha.ComputeHash([Text.Encoding]::UTF8.GetBytes($repoRoot.ToLowerInvariant()))
$worktreeSha256 = ([BitConverter]::ToString($hashBytes)).Replace("-", "").ToLowerInvariant()

if (Test-Path -LiteralPath $tmpRoot) {
  $null = Assert-SafeContainedPath $repoRoot $tmpRoot
}

$errors = [Collections.Generic.List[string]]::new()
$lockStream = $null

try {
  if (Test-Path -LiteralPath $tmpRoot) {
    $lockPath = Join-Path $tmpRoot "harness.lock"
    $lockStream = Acquire-WorktreeLock $lockPath 10
  }

  # 1. Stop and remove native PG17 clusters strictly under $tmpRoot\pg17*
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
      if (Test-Path -LiteralPath $pgData) {
        try {
          $safePgData = Assert-SafeContainedPath $safePgDir $pgData
        } catch {
          $errors.Add("Unsafe PG data dir skipped: $($_.Exception.Message)")
          continue
        }
        $pidFile = Join-Path $safePgData "postmaster.pid"
        if (Test-Path -LiteralPath $pidFile) {
          $pgBin = Find-LocalPgBin
          if (-not $pgBin) {
            $errors.Add("pg_ctl.exe not found; cannot stop running PG at $safePgData")
            continue
          }
          $pgCtl = Join-Path $pgBin "pg_ctl.exe"
          $oldPref = $ErrorActionPreference
          $ErrorActionPreference = "Continue"
          & $pgCtl -D $safePgData -m fast stop 2>&1 | Out-Null
          $stopCode = $LASTEXITCODE
          if ($stopCode -ne 0) {
            & $pgCtl -D $safePgData status 2>&1 | Out-Null
            $statusCode = $LASTEXITCODE
            if ($statusCode -eq 3) {
              $stopCode = 0
            } else {
              & $pgCtl -D $safePgData -m immediate stop 2>&1 | Out-Null
              $stopCode = $LASTEXITCODE
            }
          }
          $ErrorActionPreference = $oldPref
          if ($stopCode -ne 0) {
            $errors.Add("Failed to stop native PG at $safePgData (exit=$stopCode)")
            continue
          }
        }
      }
      try {
        Remove-Item -LiteralPath $safePgDir -Recurse -Force
      } catch {
        $errors.Add("Failed to remove $safePgDir : $($_.Exception.Message)")
      }
    }
  }

  # 2. Collect any tracked Docker container IDs from active-runs (verify worktreeSha256 match)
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
          }
        }
      } catch {
        $errors.Add("Unreadable run state file $($sf.Name): $($_.Exception.Message)")
      }
    }
  }

  # 3. Remove ONLY Docker containers carrying this worktree's exact SHA256 ownership label (with -v for anonymous volumes)
  $dockerCmd = Get-Command docker -ErrorAction SilentlyContinue
  $dockerReady = $false
  if ($dockerCmd) {
    $oldPref = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    $null = & docker info 2>$null
    if ($LASTEXITCODE -eq 0) { $dockerReady = $true }
    $ErrorActionPreference = $oldPref
  }

  if ($hasDockerRunState -and -not $dockerReady) {
    $errors.Add("Docker run state exists but Docker daemon is unavailable; keeping .worktree-tmp for retry.")
  } elseif ($dockerReady) {
    $oldPref = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    $labelFilter1 = "label=rmf.managed=true"
    $labelFilter2 = "label=rmf.worktree.sha256=$worktreeSha256"
    $labeledIds = @(& docker ps -aq --filter $labelFilter1 --filter $labelFilter2 2>$null)
    $psCode = $LASTEXITCODE
    $ErrorActionPreference = $oldPref
    if ($psCode -ne 0) {
      $errors.Add("docker ps failed with exit code $psCode")
    } else {
      $allIds = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)
      foreach ($cid in $labeledIds) {
        if ($cid -and $cid.Trim() -ne "") { $null = $allIds.Add($cid.Trim()) }
      }
      foreach ($cid in $trackedDockerIds) {
        $null = $allIds.Add($cid)
      }
      foreach ($cid in $allIds) {
        $oldPref = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        $ownerLabel = (& docker inspect -f '{{index .Config.Labels "rmf.worktree.sha256"}}' $cid 2>$null)
        $inspCode = $LASTEXITCODE
        $ErrorActionPreference = $oldPref
        if ($inspCode -ne 0) {
          # Container no longer exists; skip
          continue
        }
        $ownerVal = ($ownerLabel -join "").Trim()
        if ($ownerVal -ne $worktreeSha256) {
          $errors.Add("Refusing to remove Docker container $cid : ownership label mismatch ($ownerVal != $worktreeSha256)")
          continue
        }
        $oldPref = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        $null = & docker rm -fv $cid 2>$null
        $rmCode = $LASTEXITCODE
        $ErrorActionPreference = $oldPref
        if ($rmCode -ne 0) {
          $errors.Add("docker rm -fv $cid failed (exit=$rmCode)")
        }
      }
    }
  }
} finally {
  if ($lockStream) {
    $lockStream.Dispose()
    $lockStream = $null
  }
}

if ($errors.Count -gt 0) {
  foreach ($e in $errors) {
    Write-Error ("[worktree-cleanup] " + $e)
  }
  exit 1
}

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
