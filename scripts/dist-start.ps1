# RaiseMyFish stable package launcher (ASCII-safe for PowerShell 5.1+).
# Loads .env explicitly, resolves the versioned app pointer, validates the
# persona/config/environment, starts fishd, waits for readiness and opens the
# panel. The program itself never reads .env.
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
    $value = $line.Substring($idx + 1).Trim()
    if ($key -notmatch '^[A-Za-z_][A-Za-z0-9_]*$') { continue }
    if ($value.Length -ge 2) {
      if (($value.StartsWith('"') -and $value.EndsWith('"')) -or
          ($value.StartsWith("'") -and $value.EndsWith("'"))) {
        $value = $value.Substring(1, $value.Length - 2)
      }
    }
    if ([Environment]::GetEnvironmentVariable($key, "Process") -ne $null) {
      continue
    }
    Set-Item -Path ("Env:" + $key) -Value $value
    $loaded++
  }
  return $loaded
}

function Read-TomlScalars([string]$Path) {
  $values = @{}
  $section = ""
  foreach ($raw in [IO.File]::ReadAllLines($Path, [Text.Encoding]::UTF8)) {
    $line = $raw.Trim()
    if ($line -eq "" -or $line.StartsWith("#")) { continue }
    if ($line -match '^\[([^\]]+)\]$') {
      $section = $Matches[1].Trim()
      continue
    }
    if ($line -match '^([A-Za-z0-9_]+)\s*=\s*"([^"]*)"') {
      $values[($section + "." + $Matches[1])] = $Matches[2]
      continue
    }
    if ($line -match '^([A-Za-z0-9_]+)\s*=\s*(true|false)') {
      $values[($section + "." + $Matches[1])] = $Matches[2]
      continue
    }
  }
  return $values
}

function Resolve-RootPath([string]$Value) {
  if ([IO.Path]::IsPathRooted($Value)) {
    return $Value
  }
  return (Join-Path $Root $Value)
}

if ($SetVersion -ne "") {
  if ($SetVersion -notmatch '^[A-Za-z0-9._-]+$') {
    Fail "Invalid version pointer: $SetVersion"
  }
  $candidate = Join-Path $Root ("app\" + $SetVersion + "\fishd.exe")
  if (-not (Test-Path -LiteralPath $candidate -PathType Leaf)) {
    Fail ("Version is not installed: " + $SetVersion + " (missing " + $candidate + ")")
  }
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
  $fishd = Join-Path $Root ("app\" + $versionLabel + "\fishd.exe")
} else {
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
if ($webHost -eq "0.0.0.0" -or $webHost -eq "::" -or $webHost -eq "[::]") {
  $webHost = "127.0.0.1"
}

$versionText = ((& $fishd version 2>$null | Out-String).Trim())
if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($versionText)) {
  Fail "fishd version check failed."
}

if ($CheckOnly) {
  Write-Output ("[check] version: " + $versionText + " (" + $versionLabel + ")")
  Write-Output ("[check] binary:  " + $fishd)
  Write-Output ("[check] config:  " + $configPath)
  Write-Output ("[check] persona: " + $personaDir)
  Write-Output ("[check] web:     " + $webAddr)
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
    $response = Invoke-WebRequest -UseBasicParsing -Uri ("http://" + $webHost + ":" + $webPort + "/readyz") -TimeoutSec 2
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
  Start-Process ("http://" + $webHost + ":" + $webPort + "/") | Out-Null
}

Write-Host ("[OK] fishd is ready: http://" + $webHost + ":" + $webPort + "/")
Write-Host "[info] stop it with the panel's shutdown button (verified graceful path) or close the fishd console window."
exit 0
