# RaiseMyFish stable package launcher (ASCII-safe for PowerShell 5.1+).
# Loads .env explicitly, resolves the versioned app pointer, validates the
# runtime manifest/persona/config/environment, starts fishd, waits for
# readiness and opens the panel. The program itself never reads .env.
param(
  [switch]$CheckOnly,
  [switch]$NoBrowser,
  [string]$SetVersion = "",
  [int]$TimeoutSeconds = 90
)
$ErrorActionPreference = "Stop"

$Root = $PSScriptRoot
Set-Location -LiteralPath $Root

function Fail([string]$Message) {
  Write-Host ("[ERROR] " + $Message) -ForegroundColor Red
  exit 1
}

function Warn([string]$Message) {
  Write-Host ("[WARN] " + $Message) -ForegroundColor Yellow
}

function Get-FileSha256([string]$Path) {
  return (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant()
}

function ConvertFrom-TomlBasicString([string]$Raw) {
  $builder = New-Object System.Text.StringBuilder
  for ($i = 1; $i -lt $Raw.Length; $i++) {
    $ch = $Raw[$i]
    if ($ch -eq '"') {
      return $builder.ToString()
    }
    if ($ch -eq '\') {
      if ($i + 1 -ge $Raw.Length) { return $null }
      $i++
      $next = $Raw[$i]
      switch ($next) {
        'n' { [void]$builder.Append("`n") }
        'r' { [void]$builder.Append("`r") }
        't' { [void]$builder.Append("`t") }
        '"' { [void]$builder.Append('"') }
        '\' { [void]$builder.Append('\') }
        default { [void]$builder.Append('\'); [void]$builder.Append($next) }
      }
      continue
    }
    [void]$builder.Append($ch)
  }
  return $null
}

function ConvertFrom-TomlScalar([string]$Raw) {
  $value = $Raw.Trim()
  if ($value.StartsWith('"')) {
    return ConvertFrom-TomlBasicString $value
  }
  if ($value.StartsWith("'")) {
    $end = $value.IndexOf("'", 1)
    if ($end -gt 0) {
      return $value.Substring(1, $end - 1)
    }
    return $null
  }
  if ($value -match '^(true|false)\b') {
    return $Matches[1]
  }
  return $null
}

function Read-TomlScalars([string]$Path) {
  $values = @{}
  $section = ""
  foreach ($raw in [IO.File]::ReadAllLines($Path, [Text.Encoding]::UTF8)) {
    $line = $raw.Trim()
    if ($line -eq "" -or $line.StartsWith("#")) { continue }
    if ($line -match '^\[\[') { continue }
    if ($line -match '^\[([^\]]+)\]$') {
      $section = $Matches[1].Trim()
      continue
    }
    if ($line -match '^([A-Za-z0-9_]+)\s*=\s*(.+)$') {
      $key = $Matches[1]
      $rawValue = $Matches[2]
      $parsed = ConvertFrom-TomlScalar $rawValue
      if ($null -ne $parsed) {
        $values[($section + "." + $key)] = $parsed
      }
    }
  }
  return $values
}

function ConvertFrom-DotEnvValue([string]$Value) {
  if ($Value.Length -ge 2 -and $Value.StartsWith('"') -and $Value.EndsWith('"')) {
    $inner = $Value.Substring(1, $Value.Length - 2)
    $builder = New-Object System.Text.StringBuilder
    for ($i = 0; $i -lt $inner.Length; $i++) {
      $ch = $inner[$i]
      if ($ch -eq '\' -and $i + 1 -lt $inner.Length) {
        $i++
        $next = $inner[$i]
        switch ($next) {
          'n' { [void]$builder.Append("`n") }
          'r' { [void]$builder.Append("`r") }
          't' { [void]$builder.Append("`t") }
          '"' { [void]$builder.Append('"') }
          '\' { [void]$builder.Append('\') }
          default { [void]$builder.Append($next) }
        }
        continue
      }
      [void]$builder.Append($ch)
    }
    return $builder.ToString()
  }
  if ($Value.Length -ge 2 -and $Value.StartsWith("'") -and $Value.EndsWith("'")) {
    return $Value.Substring(1, $Value.Length - 2)
  }
  return $Value
}

function Import-DotEnv([string]$Path) {
  if (-not (Test-Path -LiteralPath $Path)) {
    return 0
  }
  $loaded = 0
  foreach ($raw in [IO.File]::ReadAllLines($Path, [Text.Encoding]::UTF8)) {
    $line = $raw.Trim()
    if ($line -eq "" -or $line.StartsWith("#")) { continue }
    if ($line.StartsWith("export ")) {
      $line = $line.Substring(7).Trim()
    }
    $idx = $line.IndexOf("=")
    if ($idx -lt 1) { continue }
    $key = $line.Substring(0, $idx).Trim()
    $value = ConvertFrom-DotEnvValue $line.Substring($idx + 1).Trim()
    if ($key -notmatch '^[A-Za-z_][A-Za-z0-9_]*$') { continue }
    if ([Environment]::GetEnvironmentVariable($key, "Process") -ne $null) {
      continue
    }
    Set-Item -Path ("Env:" + $key) -Value $value
    $loaded++
  }
  return $loaded
}

function Resolve-RootPath([string]$Value) {
  if ([IO.Path]::IsPathRooted($Value)) {
    return $Value
  }
  return (Join-Path $Root $Value)
}

function Resolve-UnderRoot([string]$Value) {
  $full = [IO.Path]::GetFullPath((Resolve-RootPath $Value))
  $rootFull = [IO.Path]::GetFullPath($Root).TrimEnd('\')
  if (-not $full.Equals($rootFull, [StringComparison]::OrdinalIgnoreCase) -and
      -not $full.StartsWith($rootFull + '\', [StringComparison]::OrdinalIgnoreCase)) {
    Fail ("Path escapes the stable root: " + $full)
  }
  return $full
}

function Get-RelativeToRoot([string]$Path) {
  $rootFull = [IO.Path]::GetFullPath($Root).TrimEnd('\')
  $full = [IO.Path]::GetFullPath($Path)
  if ($full.StartsWith($rootFull + '\', [StringComparison]::OrdinalIgnoreCase)) {
    $full = $full.Substring($rootFull.Length).TrimStart('\')
  }
  return ($full -replace '\\', '/')
}

function Test-RuntimeManifest {
  param(
    [string]$AppDir,
    [string]$ExpectedVersion,
    [switch]$ForSwitch
  )
  $runtimePath = Join-Path $AppDir "RUNTIME.json"
  if (-not (Test-Path -LiteralPath $runtimePath -PathType Leaf)) {
    Fail ("Missing RUNTIME.json in " + $AppDir + "; install the complete package for this version.")
  }
  try {
    $runtime = Get-Content -LiteralPath $runtimePath -Raw | ConvertFrom-Json
  } catch {
    Fail ("Could not parse RUNTIME.json: " + $_.Exception.Message)
  }
  if ([string]$runtime.version -ne $ExpectedVersion) {
    Fail ("RUNTIME.json version " + [string]$runtime.version + " does not match fishd version " + $ExpectedVersion)
  }
  if ([string]$runtime.git_commit -notmatch '^[0-9a-f]{40}$') {
    Fail "RUNTIME.json git_commit is not a 40-char SHA."
  }
  $fishdPath = Join-Path $AppDir "fishd.exe"
  if ((Get-FileSha256 $fishdPath) -ne ([string]$runtime.fishd_sha256).ToLowerInvariant()) {
    Fail "fishd.exe does not match the current version RUNTIME.json."
  }
  $fishctlPath = Join-Path $AppDir "fishctl.exe"
  if (-not (Test-Path -LiteralPath $fishctlPath -PathType Leaf)) {
    Fail ("Missing fishctl.exe in " + $AppDir)
  }
  if ((Get-FileSha256 $fishctlPath) -ne ([string]$runtime.fishctl_sha256).ToLowerInvariant()) {
    Fail "fishctl.exe does not match the current version RUNTIME.json."
  }

  $scriptHashes = @{}
  foreach ($property in $runtime.live_scripts.PSObject.Properties) {
    $scriptHashes[$property.Name] = ([string]$property.Value).ToLowerInvariant()
  }
  if ($scriptHashes.Count -lt 1) {
    Fail "RUNTIME.json contains no live script hashes."
  }
  foreach ($rel in $scriptHashes.Keys) {
    if ($rel -notmatch '^tools/bili-whale/[^/]+\.mjs$') {
      Fail ("RUNTIME.json contains an unsupported live script path: " + $rel)
    }
    $full = Resolve-UnderRoot $rel
    if (-not (Test-Path -LiteralPath $full -PathType Leaf)) {
      Fail ("Version runtime asset is missing: " + $full)
    }
    if ((Get-FileSha256 $full) -ne $scriptHashes[$rel]) {
      Fail ("Live script hash does not match the current version RUNTIME.json: " + $rel)
    }
  }
  $licenseHash = [string]$runtime.live_license_sha256
  if (-not [string]::IsNullOrWhiteSpace($licenseHash)) {
    $licensePath = Resolve-UnderRoot "tools/bili-whale/LICENSE"
    if (-not (Test-Path -LiteralPath $licensePath -PathType Leaf)) {
      Fail "Missing third-party license: tools/bili-whale/LICENSE"
    }
    if ((Get-FileSha256 $licensePath) -ne $licenseHash.ToLowerInvariant()) {
      Fail "Third-party license hash does not match RUNTIME.json."
    }
  }

  if (-not $ForSwitch) {
    $paths = @()
    $collector = [string]$cfg["channels.live.script_path"]
    if ([string]::IsNullOrWhiteSpace($collector)) { $collector = "tools/bili-whale/danmaku-await.mjs" }
    $sender = [string]$cfg["channels.live.send_script_path"]
    if ([string]::IsNullOrWhiteSpace($sender)) { $sender = "tools/bili-whale/danmaku.mjs" }
    $paths += $collector
    $paths += $sender
    foreach ($configured in $paths) {
      $full = Resolve-UnderRoot $configured
      $rel = Get-RelativeToRoot $full
      if (-not $scriptHashes.ContainsKey($rel)) {
        Fail ("Configured live script is not covered by the current version RUNTIME.json: " + $rel)
      }
    }
  }
}

if ($SetVersion -ne "") {
  if ($SetVersion -notmatch '^[A-Za-z0-9._-]+$') {
    Fail "Invalid version pointer: $SetVersion"
  }
  $candidateDir = Join-Path $Root ("app\" + $SetVersion)
  $candidate = Join-Path $candidateDir "fishd.exe"
  if (-not (Test-Path -LiteralPath $candidate -PathType Leaf)) {
    Fail ("Version is not installed: " + $SetVersion + " (missing " + $candidate + ")")
  }
  $candidateVersion = ((& $candidate version 2>$null | Out-String).Trim())
  if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($candidateVersion)) {
    Fail ("Candidate fishd version check failed: " + $candidate)
  }
  Test-RuntimeManifest -AppDir $candidateDir -ExpectedVersion $candidateVersion -ForSwitch
  [IO.File]::WriteAllText((Join-Path $Root "current.txt"), ($SetVersion + "`n"), [Text.UTF8Encoding]::new($false))
  Write-Host ("[OK] current version set to " + $SetVersion)
  exit 0
}

$loadedEnv = Import-DotEnv (Join-Path $Root ".env")
$configPath = Join-Path $Root "config\fishd.toml"
if (-not (Test-Path -LiteralPath $configPath -PathType Leaf)) {
  Fail ("Missing config file: " + $configPath + " (copy config\fishd.example.toml and fill it).")
}
$cfg = Read-TomlScalars $configPath

$versionLabel = "package"
$currentFile = Join-Path $Root "current.txt"
if (Test-Path -LiteralPath $currentFile -PathType Leaf) {
  $versionLabel = ([IO.File]::ReadAllText($currentFile, [Text.Encoding]::UTF8)).Trim()
  if ($versionLabel -notmatch '^[A-Za-z0-9._-]+$') {
    Fail "current.txt contains an invalid version pointer."
  }
  $appDir = Join-Path $Root ("app\" + $versionLabel)
  $fishd = Join-Path $appDir "fishd.exe"
} else {
  $appDir = $Root
  $fishd = Join-Path $Root "fishd.exe"
}
if (-not (Test-Path -LiteralPath $fishd -PathType Leaf)) {
  Fail ("fishd.exe not found: " + $fishd)
}

$personaValue = [string]$cfg["persona.dir"]
if ([string]::IsNullOrWhiteSpace($personaValue)) {
  Fail "config is missing [persona].dir."
}
$personaDir = Resolve-RootPath $personaValue
foreach ($name in @("meta.yaml", "soul.md", "rules.md", "samples.md", "context.md")) {
  $candidate = Join-Path $personaDir $name
  if (-not (Test-Path -LiteralPath $candidate -PathType Leaf)) {
    Fail ("Persona pack is incomplete: missing " + $candidate)
  }
}

$dsnEnv = [string]$cfg["db.dsn_env"]
if ([string]::IsNullOrWhiteSpace($dsnEnv)) {
  $dsnEnv = "FISH_REFACTOR_DSN"
}
if ([string]::IsNullOrWhiteSpace([Environment]::GetEnvironmentVariable($dsnEnv, "Process"))) {
  Fail ("Required environment variable " + $dsnEnv + " is not set. Fill .env and retry.")
}

if ([string]$cfg["llm.enabled"] -eq "true") {
  $llmEnv = [string]$cfg["llm.api_key_env"]
  if ([string]::IsNullOrWhiteSpace($llmEnv)) { $llmEnv = "FISH_LLM_KEY" }
  if ([string]::IsNullOrWhiteSpace([Environment]::GetEnvironmentVariable($llmEnv, "Process"))) {
    Fail ("[llm].enabled=true but " + $llmEnv + " is not set.")
  }
}
if ([string]$cfg["memory.embedding_enabled"] -eq "true") {
  $embedEnv = [string]$cfg["memory.embedding_api_key_env"]
  if ([string]::IsNullOrWhiteSpace($embedEnv)) { $embedEnv = "FISH_EMBED_KEY" }
  if ([string]::IsNullOrWhiteSpace([Environment]::GetEnvironmentVariable($embedEnv, "Process"))) {
    Fail ("[memory].embedding_enabled=true but " + $embedEnv + " is not set.")
  }
}
$operatorEnv = [string]$cfg["operator.token_env"]
if (-not [string]::IsNullOrWhiteSpace($operatorEnv)) {
  if ([string]::IsNullOrWhiteSpace([Environment]::GetEnvironmentVariable($operatorEnv, "Process"))) {
    Fail ("Required environment variable " + $operatorEnv + " is not set.")
  }
}

$webEnabled = ([string]$cfg["web.enabled"] -ne "false")
$webAddr = [string]$cfg["web.addr"]
if ([string]::IsNullOrWhiteSpace($webAddr)) { $webAddr = "127.0.0.1:8090" }
$webHost = "127.0.0.1"
$webPort = 8090
if ($webAddr -match '^(.*):([0-9]+)$') {
  $webHost = $Matches[1]
  $webPort = [int]$Matches[2]
}
if ([string]::IsNullOrWhiteSpace($webHost) -or $webHost -eq "0.0.0.0" -or $webHost -eq "::" -or $webHost -eq "[::]") {
  $webHost = "127.0.0.1"
}
$webDisplay = $webHost + ":" + $webPort

$versionText = ((& $fishd version 2>$null | Out-String).Trim())
if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($versionText)) {
  Fail "fishd version check failed."
}
Test-RuntimeManifest -AppDir $appDir -ExpectedVersion $versionText

if ($CheckOnly) {
  Write-Output ("[check] version: " + $versionText + " (" + $versionLabel + ")")
  Write-Output ("[check] binary:  " + $fishd)
  Write-Output ("[check] config:  " + $configPath)
  Write-Output ("[check] persona: " + $personaDir)
  Write-Output ("[check] web:     " + $webDisplay)
  Write-Output ("[check] runtime: RUNTIME.json verified (live scripts + third-party license)")
  if ($loadedEnv -gt 0) {
    Write-Output ("[check] .env:    loaded " + $loadedEnv + " missing variable(s); existing process env wins")
  } else {
    Write-Output "[check] .env:    no values loaded (absent or already set)"
  }
  Write-Output ("[check] env:     " + $dsnEnv + "=set")
  Write-Output "[OK] package check passed"
  exit 0
}

$asrScript = [Environment]::GetEnvironmentVariable("FISH_ASR_START_SCRIPT", "Process")
if (-not [string]::IsNullOrWhiteSpace($asrScript)) {
  if (Test-Path -LiteralPath $asrScript -PathType Leaf) {
    Start-Process -FilePath "cmd.exe" -ArgumentList @("/c", ('"' + $asrScript + '"')) -WindowStyle Hidden | Out-Null
    Write-Host ("[info] optional ASR helper started: " + $asrScript)
  } else {
    Warn ("FISH_ASR_START_SCRIPT does not exist: " + $asrScript)
  }
}

$arguments = '-config "' + $configPath + '" run'
$process = $null
try {
  $process = Start-Process -FilePath $fishd -ArgumentList $arguments -WorkingDirectory $Root -PassThru
} catch {
  Fail ("Could not start fishd: " + $_.Exception.Message)
}

Write-Host ("[info] fishd " + $versionText + " started, PID " + $process.Id)

if (-not $webEnabled) {
  Write-Host "[OK] web is disabled in config; fishd is running."
  Write-Host "[info] stop it with the panel's shutdown button (when enabled) or close the fishd console window."
  exit 0
}

$deadline = (Get-Date).AddSeconds($TimeoutSeconds)
$ready = $false
while ((Get-Date) -lt $deadline) {
  $process.Refresh()
  if ($process.HasExited) {
    Fail ("fishd exited before readiness with code " + $process.ExitCode + ". Check logs under the configured [log].dir.")
  }
  try {
    $response = Invoke-WebRequest -UseBasicParsing -Uri ("http://" + $webDisplay + "/readyz") -TimeoutSec 2
    if ($response.StatusCode -eq 200) {
      $ready = $true
      break
    }
    Start-Sleep -Milliseconds 500
  } catch {
    Start-Sleep -Milliseconds 500
  }
}

if (-not $ready) {
  Warn ("panel did not become ready within " + $TimeoutSeconds + "s; fishd is still running as PID " + $process.Id)
  Warn "check the fishd console window and the configured log directory."
  exit 1
}

if (-not $NoBrowser) {
  Start-Process ("http://" + $webDisplay + "/") | Out-Null
}

Write-Host ("[OK] fishd is ready: http://" + $webDisplay + "/")
Write-Host "[info] stop it with the panel's shutdown button (verified graceful path) or close the fishd console window."
exit 0
