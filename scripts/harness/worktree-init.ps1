# RaiseMyFish Worktree Isolation Initializer (ASCII-safe for PowerShell 5.1+)
param(
  [switch]$Quiet
)
$ErrorActionPreference = "Stop"

$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
$tmpRoot = Join-Path $repoRoot ".worktree-tmp"
$goTmp = Join-Path $tmpRoot "go"
$goCache = Join-Path $tmpRoot "gocache"
$pgRoot = Join-Path $tmpRoot "pg17"

New-Item -ItemType Directory -Force -Path $goTmp, $goCache | Out-Null

# Derive deterministic slug and isolated port in 56000..58999 (never collides with 5432/5433/55432)
$sha = [Security.Cryptography.SHA256]::Create()
$hashBytes = $sha.ComputeHash([Text.Encoding]::UTF8.GetBytes($repoRoot.ToLowerInvariant()))
$shortHash = ([BitConverter]::ToString($hashBytes, 0, 4)).Replace("-", "").ToLowerInvariant()
$portOffset = (([int]$hashBytes[0] * 256) + [int]$hashBytes[1]) % 2900
$candidatePort = 56000 + $portOffset

# Probe for a free TCP port on loopback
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
for ($i = 0; $i -lt 50; $i++) {
  if (-not (Test-PortInUse $pgPort)) { break }
  $pgPort++
}
if (Test-PortInUse $pgPort) {
  throw "Could not allocate a free loopback port near $candidatePort"
}

$envInfo = [ordered]@{
  createdAt       = (Get-Date).ToString("o")
  worktreePath    = $repoRoot
  slug            = "wt_$shortHash"
  gotmpdir        = $goTmp
  gocache         = $goCache
  pgRoot          = $pgRoot
  pgPort          = $pgPort
  pgContainerName = "rmf-pg17-$shortHash"
  pgDbPostgres    = "rmf_pg_${shortHash}_test"
  pgDbApp         = "rmf_app_${shortHash}_test"
  pgDbBili        = "rmf_bili_${shortHash}_test"
}

$envFile = Join-Path $tmpRoot "env.json"
[IO.File]::WriteAllText($envFile, ($envInfo | ConvertTo-Json -Depth 3), [Text.UTF8Encoding]::new($false))

if (-not $Quiet) {
  Write-Output ("[worktree-init] Ready: slug={0} pgPort={1} GOTMPDIR={2}" -f $envInfo.slug, $envInfo.pgPort, $envInfo.gotmpdir)
}
exit 0
