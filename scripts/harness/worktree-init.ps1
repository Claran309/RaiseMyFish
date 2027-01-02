# RaiseMyFish Worktree Isolation Initializer (ASCII-safe for PowerShell 5.1+)
param(
  [switch]$Quiet,
  [switch]$SkipLock
)
$ErrorActionPreference = "Stop"

function Test-SegmentReparsePoint([string]$path) {
  if (-not (Test-Path -LiteralPath $path)) { return $false }
  $attrs = [IO.File]::GetAttributes($path)
  return (($attrs -band [IO.FileAttributes]::ReparsePoint) -ne 0)
}

function Assert-NoReparseChain([string]$baseDir, [string]$targetPath) {
  $fullBase = [IO.Path]::GetFullPath($baseDir).TrimEnd('\')
  $fullTarget = [IO.Path]::GetFullPath($targetPath).TrimEnd('\')
  if (Test-SegmentReparsePoint $fullBase) {
    throw "Refusing to operate on reparse point base directory: $fullBase"
  }
  $prefix = $fullBase + [IO.Path]::DirectorySeparatorChar
  if (-not $fullTarget.Equals($fullBase, [StringComparison]::OrdinalIgnoreCase) -and
      -not $fullTarget.StartsWith($prefix, [StringComparison]::OrdinalIgnoreCase)) {
    throw "Path escapes worktree root: $fullTarget (root=$fullBase)"
  }
  $rel = ""
  if ($fullTarget.Length -gt $fullBase.Length) {
    $rel = $fullTarget.Substring($fullBase.Length).TrimStart('\')
  }
  if ($rel -ne "") {
    $cur = $fullBase
    foreach ($seg in ($rel -split '\\')) {
      $cur = Join-Path $cur $seg
      if (Test-SegmentReparsePoint $cur) {
        throw "Refusing to traverse reparse point inside worktree: $cur"
      }
    }
  }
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

$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
$lockStream = $null
if (-not $SkipLock) {
  $lockStream = Acquire-WorktreeLock (Get-WorktreeLockPath $repoRoot) 10
}

try {
  $tmpRoot = Join-Path $repoRoot ".worktree-tmp"
  $goTmp = Join-Path $tmpRoot "go"
  $goCache = Join-Path $tmpRoot "gocache"
  $runsDir = Join-Path $tmpRoot "active-runs"

  Assert-NoReparseChain $repoRoot $tmpRoot
  New-Item -ItemType Directory -Force -Path $goTmp, $goCache, $runsDir | Out-Null
  Assert-NoReparseChain $repoRoot $goTmp
  Assert-NoReparseChain $repoRoot $goCache
  Assert-NoReparseChain $repoRoot $runsDir

  # Derive canonical 256-bit ownership hash, 48-bit short hash, and deterministic preferred port in 56000..58999
  $sha = [Security.Cryptography.SHA256]::Create()
  $hashBytes = $sha.ComputeHash([Text.Encoding]::UTF8.GetBytes($repoRoot.ToLowerInvariant()))
  $worktreeSha256 = ([BitConverter]::ToString($hashBytes)).Replace("-", "").ToLowerInvariant()
  $shortHash = $worktreeSha256.Substring(0, 12)

  $portRangeStart = 56000
  $portRangeEnd = 58999
  $portRangeSpan = $portRangeEnd - $portRangeStart + 1
  $portOffset = (([int]$hashBytes[0] * 256) + [int]$hashBytes[1]) % $portRangeSpan
  $candidatePort = $portRangeStart + $portOffset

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

  $pgPort = $candidatePort
  $foundFree = $false
  for ($i = 0; $i -lt 100; $i++) {
    # Spread bounded probes across the range to avoid contiguous Windows port exclusions.
    $tryPort = $portRangeStart + (($portOffset + 137 * $i) % $portRangeSpan)
    if (-not (Test-PortInUse $tryPort)) {
      $pgPort = $tryPort
      $foundFree = $true
      break
    }
  }
  if (-not $foundFree) {
    throw "Could not allocate a free loopback port in $portRangeStart..$portRangeEnd"
  }

  $envInfo = [ordered]@{
    schemaVersion  = 3
    createdAt      = (Get-Date).ToString("o")
    worktreePath   = $repoRoot
    worktreeSha256 = $worktreeSha256
    shortHash      = $shortHash
    slug           = "wt_$shortHash"
    gotmpdir       = $goTmp
    gocache        = $goCache
    portRangeStart = $portRangeStart
    portRangeEnd   = $portRangeEnd
    preferredPort  = $pgPort
    pgDbPostgres   = "rmf_pg_${shortHash}_test"
    pgDbApp        = "rmf_app_${shortHash}_test"
    pgDbContinuity = "rmf_cont_${shortHash}_test"
    pgDbBili       = "rmf_bili_${shortHash}_test"
  }

  $envFile = Join-Path $tmpRoot "env.json"
  [IO.File]::WriteAllText($envFile, ($envInfo | ConvertTo-Json -Depth 3), [Text.UTF8Encoding]::new($false))

  if (-not $Quiet) {
    Write-Output ("[worktree-init] Ready: slug={0} preferredPort={1} GOTMPDIR={2}" -f $envInfo.slug, $envInfo.preferredPort, $envInfo.gotmpdir)
  }
  exit 0
} finally {
  if ($lockStream) {
    $lockStream.Dispose()
    $lockStream = $null
  }
}
