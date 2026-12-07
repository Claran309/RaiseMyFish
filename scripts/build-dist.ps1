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

$script:nativeSeq = 0
function Invoke-NativeCommand {
  param(
    [string]$Exe,
    [string[]]$Arguments
  )
  $script:nativeSeq++
  $out = Join-Path $tmpRoot ("native-" + $script:nativeSeq + ".out")
  $err = Join-Path $tmpRoot ("native-" + $script:nativeSeq + ".err")
  $old = $ErrorActionPreference
  $ErrorActionPreference = "Continue"
  try {
    & $Exe @Arguments 1> $out 2> $err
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

if ([string]::IsNullOrWhiteSpace($Version)) {
  Fail "Version is required."
}
if ($Version -match '[\\/:*?"<>|]') {
  Fail "Version contains an invalid path character: $Version"
}

$go = Get-Command go -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
if (-not $go) {
  Fail "go was not found on PATH."
}
$git = Get-Command git -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
if (-not $git) {
  Fail "git is required for release provenance; it was not found on PATH."
}

# Keep Go build state inside the worktree so the build does not depend on a
# user-level cache and stays writable under restricted sandboxes.
$tmpRoot = Join-Path $repoRoot ".worktree-tmp"
$goTmp = Join-Path $tmpRoot "go"
$goCache = Join-Path $tmpRoot "gocache"
New-Item -ItemType Directory -Force -Path $goTmp, $goCache | Out-Null
$env:GOTMPDIR = $goTmp
$env:GOCACHE = $goCache

$commitRun = Invoke-NativeCommand $git.Source @("rev-parse", "HEAD")
$commit = $commitRun.Stdout.Trim()
if ($commitRun.ExitCode -ne 0 -or $commit -notmatch '^[0-9a-f]{40}$') {
  Fail ("git rev-parse HEAD failed or returned an invalid SHA: " + $commit + " " + $commitRun.Stderr.Trim())
}

$branch = $Branch
if ([string]::IsNullOrWhiteSpace($branch)) {
  $branchRun = Invoke-NativeCommand $git.Source @("rev-parse", "--abbrev-ref", "HEAD")
  $branch = $branchRun.Stdout.Trim()
  if ($branchRun.ExitCode -ne 0 -or [string]::IsNullOrWhiteSpace($branch) -or $branch -eq "HEAD") {
    Fail ("git rev-parse --abbrev-ref HEAD failed or returned no branch: " + $branchRun.Stderr.Trim())
  }
}
if ($branch -notmatch '^[A-Za-z0-9._/-]+$') {
  Fail ("branch name contains unsupported characters: " + $branch)
}

$statusRun = Invoke-NativeCommand $git.Source @("status", "--porcelain")
if ($statusRun.ExitCode -ne 0) {
  Fail ("git status --porcelain failed: " + $statusRun.Stderr.Trim())
}
$dirty = ($statusRun.Stdout.Trim() -ne "")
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

$ldflags = "-X main.version=" + $Version
$buildFishd = Invoke-NativeCommand $go.Source @("build", "-trimpath", "-buildvcs=false", "-ldflags", $ldflags, "-o", (Join-Path $stage "fishd.exe"), "./cmd/fishd")
if ($buildFishd.ExitCode -ne 0) {
  Fail ("go build ./cmd/fishd failed: " + $buildFishd.Stderr.Trim())
}
$buildFishctl = Invoke-NativeCommand $go.Source @("build", "-trimpath", "-buildvcs=false", "-ldflags", $ldflags, "-o", (Join-Path $stage "fishctl.exe"), "./cmd/fishctl")
if ($buildFishctl.ExitCode -ne 0) {
  Fail ("go build ./cmd/fishctl failed: " + $buildFishctl.Stderr.Trim())
}

Copy-Item -LiteralPath (Join-Path $repoRoot "config\fishd.example.toml") -Destination (Join-Path $stage "config\fishd.example.toml") -Force
Copy-Item -LiteralPath (Join-Path $repoRoot ".env.example") -Destination (Join-Path $stage ".env.example") -Force
Copy-Item -LiteralPath (Join-Path $repoRoot "LICENSE") -Destination (Join-Path $stage "LICENSE") -Force
Copy-Item -LiteralPath (Join-Path $repoRoot "scripts\dist-README.md") -Destination (Join-Path $stage "README.md") -Force
Copy-Item -LiteralPath (Join-Path $repoRoot "scripts\dist-start.bat") -Destination (Join-Path $stage "start.bat") -Force
Copy-Item -LiteralPath (Join-Path $repoRoot "scripts\dist-start.ps1") -Destination (Join-Path $stage "start.ps1") -Force

$toolDir = Join-Path $repoRoot "tools\bili-whale"
$toolFiles = @(Get-ChildItem -LiteralPath $toolDir -Filter "*.mjs" -File | Where-Object { $_.Name -notlike "*.test.mjs" } | Sort-Object Name)
foreach ($tool in $toolFiles) {
  Copy-Item -LiteralPath $tool.FullName -Destination (Join-Path $stage ("tools\bili-whale\" + $tool.Name)) -Force
}
Copy-Item -LiteralPath (Join-Path $toolDir "LICENSE") -Destination (Join-Path $stage "tools\bili-whale\LICENSE") -Force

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

$runtimeScripts = [ordered]@{}
foreach ($tool in $toolFiles) {
  $rel = "tools/bili-whale/" + $tool.Name
  $runtimeScripts[$rel] = Get-FileSha256 (Join-Path $stage ("tools\bili-whale\" + $tool.Name))
}
$runtime = [ordered]@{
  name                = "RaiseMyFish"
  version             = $Version
  git_commit          = $commit
  fishd_sha256        = Get-FileSha256 (Join-Path $stage "fishd.exe")
  fishctl_sha256      = Get-FileSha256 (Join-Path $stage "fishctl.exe")
  live_license_sha256 = Get-FileSha256 (Join-Path $stage "tools\bili-whale\LICENSE")
  live_scripts        = $runtimeScripts
}
Write-Utf8NoBom (Join-Path $stage "RUNTIME.json") (($runtime | ConvertTo-Json -Depth 6) + "`n")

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

$goVersionRun = Invoke-NativeCommand $go.Source @("version")
$goVersion = $goVersionRun.Stdout.Trim()
if ($goVersionRun.ExitCode -ne 0 -or [string]::IsNullOrWhiteSpace($goVersion)) {
  Fail ("go version failed: " + $goVersionRun.Stderr.Trim())
}
$nodeVersion = ""
$node = Get-Command node -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
if ($node) {
  $nodeRun = Invoke-NativeCommand $node.Source @("--version")
  if ($nodeRun.ExitCode -eq 0) { $nodeVersion = $nodeRun.Stdout.Trim() }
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
$fishctl = Join-Path $stage "fishctl.exe"
$fishdVersionRun = Invoke-NativeCommand $fishd @("version")
$fishdVersion = $fishdVersionRun.Stdout.Trim()
if ($fishdVersionRun.ExitCode -ne 0 -or $fishdVersion -ne $Version) {
  Fail ("fishd version mismatch: expected " + $Version + " got " + $fishdVersion + " " + $fishdVersionRun.Stderr.Trim())
}
$fishctlVersionRun = Invoke-NativeCommand $fishctl @("version")
$fishctlVersion = $fishctlVersionRun.Stdout.Trim()
if ($fishctlVersionRun.ExitCode -ne 0 -or $fishctlVersion -ne $Version) {
  Fail ("fishctl version mismatch: expected " + $Version + " got " + $fishctlVersion + " " + $fishctlVersionRun.Stderr.Trim())
}

$expected = @(
  "fishd.exe",
  "fishctl.exe",
  "README.md",
  "LICENSE",
  ".env.example",
  "RUNTIME.json",
  "MANIFEST.json",
  "SHA256SUMS",
  "start.bat",
  "start.ps1",
  "config/fishd.example.toml",
  "personas/README.md",
  "tools/bili-whale/LICENSE"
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
    if (Test-Path -LiteralPath $zipPath) { Remove-Item -LiteralPath $zipPath -Force -ErrorAction SilentlyContinue }
    Fail ("ZIP creation failed; no fallback artifact is produced: " + $_.Exception.Message)
  }

  $zipEntries = @()
  $zipProblem = ""
  $zipCheck = $null
  try {
    $zipCheck = [IO.Compression.ZipFile]::OpenRead($zipPath)
    foreach ($entry in $zipCheck.Entries) {
      if ($entry.FullName -match '\\') {
        $zipProblem = "ZIP entry uses a backslash: " + $entry.FullName
        break
      }
      $zipEntries += $entry.FullName
    }
  } catch {
    $zipProblem = "ZIP verification failed: " + $_.Exception.Message
  } finally {
    if ($zipCheck) { $zipCheck.Dispose() }
  }
  if ($zipProblem -eq "") {
    $diff = @(Compare-Object -ReferenceObject @($actual | Sort-Object) -DifferenceObject @($zipEntries | Sort-Object))
    if ($diff.Count -gt 0) { $zipProblem = "ZIP entry set differs from the package directory" }
  }
  if ($zipProblem -ne "") {
    if (Test-Path -LiteralPath $zipPath) { Remove-Item -LiteralPath $zipPath -Force -ErrorAction SilentlyContinue }
    Fail $zipProblem
  }
}

Write-Output ("[build-dist] package=" + $stage)
if (-not $SkipZip) {
  Write-Output ("[build-dist] zip=" + $zipPath)
}
Write-Output ("[build-dist] files=" + $actual.Count + " fishd=" + $fishdVersion + " fishctl=" + $fishctlVersion + " commit=" + $commit)
exit 0
