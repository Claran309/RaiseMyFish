# RaiseMyFish Worktree Resource Cleanup (ASCII-safe for PowerShell 5.1+)
param(
  [switch]$Quiet
)
$ErrorActionPreference = "Stop"

$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
$tmpRoot = Join-Path $repoRoot ".worktree-tmp"
$envFile = Join-Path $tmpRoot "env.json"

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

if (Test-Path -LiteralPath $envFile) {
  $info = Get-Content -Raw -Encoding UTF8 -LiteralPath $envFile | ConvertFrom-Json
  # 1. Stop local native PG17 cluster if running inside this worktree's .worktree-tmp
  if ($info.pgRoot) {
    $pgData = Join-Path $info.pgRoot "pgdata"
    $pidFile = Join-Path $pgData "postmaster.pid"
    if (Test-Path -LiteralPath $pidFile) {
      $pgBin = Find-LocalPgBin
      if ($pgBin) {
        $pgCtl = Join-Path $pgBin "pg_ctl.exe"
        & $pgCtl -D $pgData -m fast stop 2>&1 | Out-Null
      }
    }
  }
  # 2. Remove worktree-scoped Docker PG container if it exists
  if ($info.pgContainerName) {
    $dockerCmd = Get-Command docker -ErrorAction SilentlyContinue
    if ($dockerCmd) {
      $oldPref = $ErrorActionPreference
      $ErrorActionPreference = "Continue"
      $null = & docker rm -f $info.pgContainerName 2>$null
      $ErrorActionPreference = $oldPref
    }
  }
}

if (Test-Path -LiteralPath $tmpRoot) {
  Remove-Item -LiteralPath $tmpRoot -Recurse -Force
}

if (-not $Quiet) {
  Write-Output ("[worktree-cleanup] Clean: removed {0}" -f $tmpRoot)
}
exit 0
