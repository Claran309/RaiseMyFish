# RaiseMyFish Windows stable package builder (ASCII-safe for PowerShell 5.1+).
# Builds a versioned package from the current checkout without reading private
# runtime files (.env, config/fishd.toml, personas content, logs, data, state).
param(
  [string]$Version = "dev",
  [string]$OutputDir = "dist",
  [string]$Branch = "",
  [switch]$AllowDirty,
  [switch]$SkipZip
)
$ErrorActionPreference = "Stop"

$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
Set-Location -LiteralPath $repoRoot

function Fail([string]$Message) {
  Write-Host ("[FAIL] [build-dist] " + $Message) -ForegroundColor Red
  exit 1
}

function Write-Utf8NoBom([string]$Path, [string]$Text) {
  [IO.File]::WriteAllText($Path, $Text, [Text.UTF8Encoding]::new($false))
}

function Get-RelativePath([string]$BaseDir, [string]$Path) {
  $base = $BaseDir.TrimEnd('\')
  $full = $Path
  if ($full.StartsWith($base, [StringComparison]::OrdinalIgnoreCase)) {
    $full = $full.Substring($base.Length).TrimStart('\')
  }
  return ($full -replace '\\', '/')
}

function Get-FileSha256([string]$Path) {
  return (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant()
}

if ([string]::IsNullOrWhiteSpace($Version)) {
  Fail "Version is required."
}
if ($Version -match '[\\/:*?"<>|]') {
  Fail "Version contains an invalid path character: $Version"
}

$go = Get-Command go -CommandType Application -ErrorAction SilentlyContinue
if (-not $go) {
  Fail "go was not found on PATH."
}

# Keep Go build state inside the worktree so the build does not depend on a
# user-level cache and stays writable under restricted sandboxes.
$tmpRoot = Join-Path $repoRoot ".worktree-tmp"
$goTmp = Join-Path $tmpRoot "go"
$goCache = Join-Path $tmpRoot "gocache"
New-Item -ItemType Directory -Force -Path $goTmp, $goCache | Out-Null
$env:GOTMPDIR = $goTmp
$env:GOCACHE = $goCache

$git = Get-Command git -CommandType Application -ErrorAction SilentlyContinue
$commit = "unknown"
$branch = $Branch
$dirty = $false
if ($git) {
  $commit = (& git rev-parse HEAD 2>$null | Out-String).Trim()
  if ([string]::IsNullOrWhiteSpace($branch)) {
    $branch = (& git rev-parse --abbrev-ref HEAD 2>$null | Out-String).Trim()
  }
  $porcelain = (& git status --porcelain 2>$null | Out-String).Trim()
  if ($porcelain -ne "") {
    $dirty = $true
  }
}
if ([string]::IsNullOrWhiteSpace($branch)) {
  $branch = "unknown"
}
if ($dirty -and -not $AllowDirty) {
  Fail "Working tree is dirty. Commit first, or pass -AllowDirty for a local candidate build."
}

$outRoot = [IO.Path]::GetFullPath((Join-Path $repoRoot $OutputDir))
$rootFull = $repoRoot.TrimEnd('\')
$outFull = $outRoot.TrimEnd('\')
if ($outFull.Equals($rootFull, [StringComparison]::OrdinalIgnoreCase)) {
  Fail "OutputDir must not be the repository root."
}
if ($outFull -eq [IO.Path]::GetPathRoot($outFull).TrimEnd('\')) {
  Fail "OutputDir must not be a drive root."
}

$stageName = "RaiseMyFish-$Version-windows-amd64"
$stage = Join-Path $outRoot $stageName
$zipPath = Join-Path $outRoot ($stageName + ".zip")

if (Test-Path -LiteralPath $stage) {
  Remove-Item -LiteralPath $stage -Recurse -Force
}
if (Test-Path -LiteralPath $zipPath) {
  Remove-Item -LiteralPath $zipPath -Force
}
New-Item -ItemType Directory -Force -Path $outRoot | Out-Null
New-Item -ItemType Directory -Force -Path (Join-Path $stage "config") | Out-Null
New-Item -ItemType Directory -Force -Path (Join-Path $stage "personas") | Out-Null
New-Item -ItemType Directory -Force -Path (Join-Path $stage "tools\bili-whale") | Out-Null

Write-Output ("[build-dist] version=" + $Version + " commit=" + $commit + " dirty=" + $dirty)

Push-Location -LiteralPath $repoRoot
try {
  $ldflags = "-X main.version=" + $Version
  & go build -trimpath -buildvcs=false -ldflags $ldflags -o (Join-Path $stage "fishd.exe") ./cmd/fishd
  if ($LASTEXITCODE -ne 0) { Fail "go build ./cmd/fishd failed." }
  & go build -trimpath -buildvcs=false -o (Join-Path $stage "fishctl.exe") ./cmd/fishctl
  if ($LASTEXITCODE -ne 0) { Fail "go build ./cmd/fishctl failed." }
} finally {
  Pop-Location
}

Copy-Item -LiteralPath (Join-Path $repoRoot "config\fishd.example.toml") -Destination (Join-Path $stage "config\fishd.example.toml") -Force
Copy-Item -LiteralPath (Join-Path $repoRoot ".env.example") -Destination (Join-Path $stage ".env.example") -Force
Copy-Item -LiteralPath (Join-Path $repoRoot "LICENSE") -Destination (Join-Path $stage "LICENSE") -Force
Copy-Item -LiteralPath (Join-Path $repoRoot "scripts\dist-README.md") -Destination (Join-Path $stage "README.md") -Force
Copy-Item -LiteralPath (Join-Path $repoRoot "scripts\dist-start.bat") -Destination (Join-Path $stage "start.bat") -Force
Copy-Item -LiteralPath (Join-Path $repoRoot "scripts\dist-start.ps1") -Destination (Join-Path $stage "start.ps1") -Force

$toolDir = Join-Path $repoRoot "tools\bili-whale"
Get-ChildItem -LiteralPath $toolDir -Filter "*.mjs" -File | Where-Object { $_.Name -notlike "*.test.mjs" } | ForEach-Object {
  Copy-Item -LiteralPath $_.FullName -Destination (Join-Path $stage ("tools\bili-whale\" + $_.Name)) -Force
}

$personaReadme = @"
This directory is runtime data and is intentionally empty in the release package.

Place a persona pack here before first start, for example:
  personas/dafeiyu/meta.yaml
  personas/dafeiyu/soul.md
  personas/dafeiyu/rules.md
  personas/dafeiyu/samples.md
  personas/dafeiyu/context.md

Set [persona].dir in config/fishd.toml to the pack directory.
Never commit real persona, memory, viewer or credential files.

The Stage 2.5 smoke test uses a minimal synthetic persona pack; it is not
shipped in this archive.
"@
Write-Utf8NoBom (Join-Path $stage "personas\README.md") $personaReadme

$files = @(Get-ChildItem -LiteralPath $stage -Recurse -File | Sort-Object FullName)
$fileEntries = @()
foreach ($file in $files) {
  $rel = Get-RelativePath $stage $file.FullName
  $fileEntries += [ordered]@{
    path   = $rel
    size   = $file.Length
    sha256 = (Get-FileSha256 $file.FullName)
  }
}

$goVersion = ((& go version 2>$null | Out-String).Trim())
$nodeVersion = ""
$node = Get-Command node -CommandType Application -ErrorAction SilentlyContinue
if ($node) {
  $nodeVersion = ((& node --version 2>$null | Out-String).Trim())
}
$manifest = [ordered]@{
  name          = "RaiseMyFish"
  version       = $Version
  platform      = "windows-amd64"
  git_commit    = $commit
  git_branch    = $branch
  git_dirty     = $dirty
  built_at_utc  = (Get-Date).ToUniversalTime().ToString("o")
  go_version    = $goVersion
  node_version  = $nodeVersion
  file_count    = $fileEntries.Count
  manifest_note = "files lists payload files created before MANIFEST.json and SHA256SUMS; SHA256SUMS covers every packaged file including this manifest"
  files         = $fileEntries
}
$manifestJson = $manifest | ConvertTo-Json -Depth 8
Write-Utf8NoBom (Join-Path $stage "MANIFEST.json") ($manifestJson + "`n")

$sumLines = @()
foreach ($file in @(Get-ChildItem -LiteralPath $stage -Recurse -File | Sort-Object FullName)) {
  $rel = Get-RelativePath $stage $file.FullName
  if ($rel -eq "SHA256SUMS") { continue }
  $sumLines += ((Get-FileSha256 $file.FullName) + "  " + $rel)
}
Write-Utf8NoBom (Join-Path $stage "SHA256SUMS") (($sumLines -join "`n") + "`n")

$fishd = Join-Path $stage "fishd.exe"
$printedVersion = ((& $fishd version 2>$null | Out-String).Trim())
if ($printedVersion -ne $Version) {
  Fail ("version stamp mismatch: expected " + $Version + " but fishd printed " + $printedVersion)
}

$expected = @(
  "fishd.exe",
  "fishctl.exe",
  "README.md",
  "LICENSE",
  ".env.example",
  "MANIFEST.json",
  "SHA256SUMS",
  "start.bat",
  "start.ps1",
  "config/fishd.example.toml",
  "personas/README.md"
)
$actual = @()
foreach ($file in @(Get-ChildItem -LiteralPath $stage -Recurse -File)) {
  $actual += (Get-RelativePath $stage $file.FullName)
}
$unexpected = @()
foreach ($rel in $actual) {
  if ($expected -contains $rel) { continue }
  if ($rel -match '^tools/bili-whale/[^/]+\.mjs$') { continue }
  $unexpected += $rel
}
if ($unexpected.Count -gt 0) {
  Fail ("package contains unexpected files: " + ($unexpected -join ", "))
}
foreach ($rel in $expected) {
  if (-not ($actual -contains $rel)) {
    Fail ("package is missing required file: " + $rel)
  }
}

$forbidden = @(
  '(^|/)\.env$',
  '(^|/)config/fishd\.toml$',
  '(^|/)logs/',
  '(^|/)data/',
  '(^|/)state/',
  '(^|/)tmp/',
  '\.cookie$',
  '\.session$',
  '\.pem$',
  '\.key$',
  'dafeiyu',
  'soul-memories',
  'viewers\.md'
)
foreach ($rel in $actual) {
  foreach ($pattern in $forbidden) {
    if ($rel -match $pattern) {
      Fail ("package contains forbidden path: " + $rel)
    }
  }
}

if (-not $SkipZip) {
  try {
    Add-Type -AssemblyName System.IO.Compression | Out-Null
    Add-Type -AssemblyName System.IO.Compression.FileSystem | Out-Null
    if (Test-Path -LiteralPath $zipPath) { Remove-Item -LiteralPath $zipPath -Force }
    $archive = [IO.Compression.ZipFile]::Open($zipPath, [IO.Compression.ZipArchiveMode]::Create)
    try {
      foreach ($file in @(Get-ChildItem -LiteralPath $stage -Recurse -File | Sort-Object FullName)) {
        $rel = Get-RelativePath $stage $file.FullName
        [IO.Compression.ZipFileExtensions]::CreateEntryFromFile($archive, $file.FullName, $rel, [IO.Compression.CompressionLevel]::Optimal) | Out-Null
      }
    } finally {
      $archive.Dispose()
    }
  } catch {
    Write-Host ("[build-dist] WARN zip entry writer failed, falling back to Compress-Archive: " + $_.Exception.Message) -ForegroundColor Yellow
    if (Test-Path -LiteralPath $zipPath) { Remove-Item -LiteralPath $zipPath -Force }
    Compress-Archive -Path (Join-Path $stage "*") -DestinationPath $zipPath -CompressionLevel Optimal
  }
  if (-not (Test-Path -LiteralPath $zipPath)) {
    Fail "ZIP creation failed."
  }
}

Write-Output ("[build-dist] package=" + $stage)
if (-not $SkipZip) {
  Write-Output ("[build-dist] zip=" + $zipPath)
}
Write-Output ("[build-dist] files=" + $actual.Count + " version=" + $printedVersion + " commit=" + $commit)
exit 0
