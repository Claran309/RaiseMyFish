# RaiseMyFish Unified Harness Verification Gate (ASCII-safe for PowerShell 5.1+)
param(
  [switch]$WithPG,
  [switch]$SkipRace,
  [switch]$SkipNode,
  [switch]$RequireLint,
  [ValidateSet("auto", "local", "docker")]
  [string]$PgBackend = "auto",
  [string]$BaseRef = ""
)
$ErrorActionPreference = "Stop"
[Console]::OutputEncoding = [Text.Encoding]::UTF8

$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
Set-Location $repoRoot

function Step-Log([string]$msg) { Write-Output ("[verify] " + $msg) }
function Fail-Gate([string]$msg) { Write-Error ("[FAIL] " + $msg); exit 1 }

# 0. Ensure isolated worktree tmp directories exist
$initScript = Join-Path $PSScriptRoot "worktree-init.ps1"
& $initScript -Quiet
$envInfo = Get-Content -Raw -Encoding UTF8 -LiteralPath (Join-Path $repoRoot ".worktree-tmp\env.json") | ConvertFrom-Json

$env:GOTMPDIR = $envInfo.gotmpdir
$env:GOCACHE = $envInfo.gocache

# Clear host FISH_* variables to prevent accidental production/LIVE leakage
$savedFishEnv = @{}
foreach ($item in (Get-ChildItem env:FISH_* -ErrorAction SilentlyContinue)) {
  $savedFishEnv[$item.Name] = $item.Value
  Remove-Item ("env:" + $item.Name) -ErrorAction SilentlyContinue
}

try {
  # 1. gofmt check
  Step-Log "1/8 gofmt check..."
  $unfmt = @(gofmt -l cmd internal | Where-Object { $_ -and $_.Trim() -ne "" })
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

  # 4. V2 Architecture boundaries & SQL migration sequence check
  Step-Log "4/8 architecture boundaries & migration sequence check..."
  $coreLines = @(go list -f '{{.ImportPath}}|{{range .Imports}}{{.}} {{end}}' ./internal/core/...)
  if ($LASTEXITCODE -ne 0) { Fail-Gate "go list internal/core failed" }
  $coreViolations = @()
  foreach ($line in $coreLines) {
    $parts = $line -split '\|'
    $pkg = $parts[0].Trim()
    $imps = ($parts[1].Trim() -split '\s+') | Where-Object { $_ -match '(^RaiseMyFish/internal/(adapters|bili|collector|sender)|gorm\.io|pgx|net/http)' }
    if ($imps) { $coreViolations += "$pkg -> $($imps -join ', ')" }
  }
  if ($coreViolations.Count -gt 0) {
    $coreViolations | ForEach-Object { Write-Output ("  [ARCH] " + $_) }
    Fail-Gate "internal/core boundary violation detected"
  }

  $fishdImps = @(go list -f '{{range .Imports}}{{.}} {{end}}' ./cmd/fishd) -join " "
  $badFishd = ($fishdImps -split '\s+') | Where-Object { $_ -like 'RaiseMyFish/internal/*' -and $_ -ne 'RaiseMyFish/internal/app' }
  if ($badFishd) { Fail-Gate ("cmd/fishd direct internal import violation: " + ($badFishd -join ', ')) }

  $intImps = @(go list -f '{{.ImportPath}}|{{range .Imports}}{{.}} {{end}}' ./internal/...)
  foreach ($line in $intImps) {
    $parts = $line -split '\|'
    if ($parts[1] -match 'RaiseMyFish/cmd/') {
      Fail-Gate ("internal imports cmd violation: " + $parts[0])
    }
  }

  $migFiles = @(Get-ChildItem -Path "internal/adapters/postgres/schema" -File -Filter "*.sql" | Sort-Object Name)
  $prevNum = 0
  $seenNums = @{}
  foreach ($mf in $migFiles) {
    if ($mf.Name -notmatch '^(\d{4})_') { Fail-Gate ("Invalid migration filename: " + $mf.Name) }
    $num = [int]$Matches[1]
    if ($seenNums.ContainsKey($num)) { Fail-Gate ("Duplicate migration sequence number: {0:D4}" -f $num) }
    if ($num -le $prevNum) { Fail-Gate ("Non-monotonic migration sequence: " + $mf.Name) }
    $seenNums[$num] = $mf.Name
    $prevNum = $num
  }
  Step-Log ("   arch boundaries OK; migrations monotonic 0001..{0:D4} ({1} files)" -f $prevNum, $migFiles.Count)

  # 5. UTF-8 Privacy & ignored-tracked hygiene gate (non-zero on any violation)
  Step-Log "5/8 UTF-8 privacy & index hygiene gate..."
  $igTracked = @(git -c core.quotepath=false ls-files -ci --exclude-standard)
  if ($LASTEXITCODE -ne 0) { Fail-Gate "git ls-files -ci failed" }
  if ($BaseRef -ne "") {
    # Set difference against BaseRef if explicitly checking a delta branch
    $baseIg = @(git -c core.quotepath=false ls-tree -r --name-only $BaseRef | git -c core.quotepath=false check-ignore --stdin --no-index 2>$null)
    $baseSet = @{}
    foreach ($b in $baseIg) { $baseSet[$b.Trim()] = $true }
    $addedIg = @($igTracked | Where-Object { -not $baseSet.ContainsKey($_.Trim()) })
    if ($addedIg.Count -gt 0) {
      $addedIg | ForEach-Object { Write-Output ("  [NEW-IGNORED-TRACKED] " + $_) }
      Fail-Gate ("Detected {0} newly tracked ignored path(s)" -f $addedIg.Count)
    }
  } elseif ($igTracked.Count -gt 0) {
    $igTracked | ForEach-Object { Write-Output ("  [IGNORED-TRACKED] " + $_) }
    Fail-Gate ("Detected {0} tracked file(s) matching .gitignore" -f $igTracked.Count)
  }

  $secretRx = 'SESSDATA=[A-Za-z0-9%_,.-]{12,}|bili_jct=[A-Za-z0-9]{16,}|DedeUserID=[0-9]{5,}|sk-[A-Za-z0-9]{20,}|ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|BEGIN (RSA |EC |OPENSSH )?PRIVATE KEY'
  $fakeFilter = 'SESSDATA=(test|fake|abc|123|mock|xxx|dummy|val|cookie|file|cred|fixt|explicit)|bili_jct=(test|fake|abc|123|csrf|mock|xxx|file|fixt)|DedeUserID=(12345|10001|99999)|sk-1234'
  $trackedFiles = @(git -c core.quotepath=false ls-files)
  $secretViolations = @()
  foreach ($tf in $trackedFiles) {
    if ($tf -match '\.(png|jpg|jpeg|gif|ico|svg|exe|zip|pdf)$') { continue }
    if (-not (Test-Path -LiteralPath $tf)) { continue }
    $txt = [IO.File]::ReadAllText((Resolve-Path -LiteralPath $tf), [Text.Encoding]::UTF8)
    $ms = [regex]::Matches($txt, $secretRx)
    $realHits = 0
    foreach ($m in $ms) {
      if ($m.Value -match $fakeFilter) { continue }
      $realHits++
    }
    if ($realHits -gt 0) { $secretViolations += "${tf}: ${realHits} hit(s)" }
  }
  if ($secretViolations.Count -gt 0) {
    $secretViolations | ForEach-Object { Write-Output ("  [SECRET] " + $_) }
    Fail-Gate "Secret scan detected potential credential(s)"
  }
  Step-Log "   privacy & hygiene OK (ignored-tracked=0, secret-hits=0)"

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

  # 8. Optional isolated PG17 integration suite
  if ($WithPG) {
    Step-Log ("8/8 isolated PG17 integration tests (port={0}, backend={1})..." -f $envInfo.pgPort, $PgBackend)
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

    $pgStartedLocal = $false
    $pgStartedDocker = $false
    $localPgBin = "C:\Program Files\PostgreSQL\17\bin"
    $pgDataDir = Join-Path $envInfo.pgRoot "pgdata"
    $pgLogFile = Join-Path $envInfo.pgRoot "pg.log"

    try {
      if ($selectedBackend -eq "docker") {
        Step-Log ("   starting Docker PG17 container {0} on 127.0.0.1:{1}..." -f $envInfo.pgContainerName, $envInfo.pgPort)
        $oldPref = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        $null = & docker rm -f $envInfo.pgContainerName 2>$null
        $ErrorActionPreference = $oldPref
        & docker run -d --name $envInfo.pgContainerName `
          -e POSTGRES_USER=fish -e POSTGRES_PASSWORD=fish -e POSTGRES_DB=postgres `
          -p ("127.0.0.1:{0}:5432" -f $envInfo.pgPort) pgvector/pgvector:pg17 | Out-Null
        if ($LASTEXITCODE -ne 0) { Fail-Gate "docker run pgvector/pgvector:pg17 failed" }
        $pgStartedDocker = $true

        $ready = $false
        for ($r = 0; $r -lt 30; $r++) {
          $oldPref = $ErrorActionPreference
          $ErrorActionPreference = "Continue"
          & docker exec $envInfo.pgContainerName pg_isready -U fish 2>$null | Out-Null
          $ok = ($LASTEXITCODE -eq 0)
          $ErrorActionPreference = $oldPref
          if ($ok) { $ready = $true; break }
          Start-Sleep -Seconds 1
        }
        if (-not $ready) { Fail-Gate "Docker PG17 did not become ready in time" }

        foreach ($dbName in @($envInfo.pgDbPostgres, $envInfo.pgDbApp, $envInfo.pgDbBili)) {
          & docker exec $envInfo.pgContainerName psql -U fish -d postgres -c ("CREATE DATABASE " + $dbName + ";") | Out-Null
          if ($LASTEXITCODE -ne 0) { Fail-Gate ("Failed creating DB " + $dbName) }
        }
        $dsnUserPass = "fish:fish"
      } else {
        if (-not (Test-Path (Join-Path $localPgBin "initdb.exe"))) {
          Fail-Gate "Local PostgreSQL 17 binaries not found and Docker daemon is unavailable"
        }
        Step-Log ("   initializing local isolated PG17 cluster at {0} on 127.0.0.1:{1}..." -f $pgDataDir, $envInfo.pgPort)
        if (Test-Path -LiteralPath $envInfo.pgRoot) {
          Remove-Item -LiteralPath $envInfo.pgRoot -Recurse -Force
        }
        New-Item -ItemType Directory -Force -Path $envInfo.pgRoot | Out-Null
        & (Join-Path $localPgBin "initdb.exe") -D $pgDataDir -U postgres -A trust -E UTF8 --no-locale | Out-Null
        if ($LASTEXITCODE -ne 0) { Fail-Gate "initdb failed" }

        & (Join-Path $localPgBin "pg_ctl.exe") -D $pgDataDir -l $pgLogFile -o ("-h 127.0.0.1 -p {0}" -f $envInfo.pgPort) start | Out-Null
        if ($LASTEXITCODE -ne 0) { Fail-Gate "pg_ctl start failed" }
        $pgStartedLocal = $true

        foreach ($dbName in @($envInfo.pgDbPostgres, $envInfo.pgDbApp, $envInfo.pgDbBili)) {
          & (Join-Path $localPgBin "psql.exe") -h 127.0.0.1 -p $envInfo.pgPort -U postgres -d postgres -c ("CREATE DATABASE " + $dbName + ";") | Out-Null
          if ($LASTEXITCODE -ne 0) { Fail-Gate ("Failed creating DB " + $dbName) }
        }
        $dsnUserPass = "postgres"
      }

      # Run each integration suite against its own clean _test DB
      $env:FISH_REFACTOR_DSN = ("postgres://{0}@127.0.0.1:{1}/{2}?sslmode=disable" -f $dsnUserPass, $envInfo.pgPort, $envInfo.pgDbPostgres)
      Step-Log "   running PG integration: ./internal/adapters/postgres"
      & go test -timeout 15m -count=1 ./internal/adapters/postgres
      if ($LASTEXITCODE -ne 0) { Fail-Gate "PG integration failed: internal/adapters/postgres" }

      $env:FISH_REFACTOR_DSN = ("postgres://{0}@127.0.0.1:{1}/{2}?sslmode=disable" -f $dsnUserPass, $envInfo.pgPort, $envInfo.pgDbApp)
      Step-Log "   running PG integration: ./internal/app"
      & go test -timeout 15m -count=1 ./internal/app
      if ($LASTEXITCODE -ne 0) { Fail-Gate "PG integration failed: internal/app" }

      Remove-Item env:FISH_REFACTOR_DSN -ErrorAction SilentlyContinue
      $env:FISH_BILI_REPLAY_TEST_DSN = ("postgres://{0}@127.0.0.1:{1}/{2}?sslmode=disable" -f $dsnUserPass, $envInfo.pgPort, $envInfo.pgDbBili)
      Step-Log "   running PG integration: ./internal/adapters/bilibili"
      & go test -timeout 15m -count=1 ./internal/adapters/bilibili
      if ($LASTEXITCODE -ne 0) { Fail-Gate "PG integration failed: internal/adapters/bilibili" }
      Remove-Item env:FISH_BILI_REPLAY_TEST_DSN -ErrorAction SilentlyContinue
    } finally {
      Remove-Item env:FISH_REFACTOR_DSN -ErrorAction SilentlyContinue
      Remove-Item env:FISH_BILI_REPLAY_TEST_DSN -ErrorAction SilentlyContinue
      if ($pgStartedLocal) {
        & (Join-Path $localPgBin "pg_ctl.exe") -D $pgDataDir -m fast stop 2>&1 | Out-Null
        if (Test-Path -LiteralPath $envInfo.pgRoot) {
          Remove-Item -LiteralPath $envInfo.pgRoot -Recurse -Force -ErrorAction SilentlyContinue
        }
      }
      if ($pgStartedDocker) {
        $oldPref = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        $null = & docker rm -f $envInfo.pgContainerName 2>$null
        $ErrorActionPreference = $oldPref
      }
    }
  } else {
    Step-Log "8/8 isolated PG17 integration [SKIPPED: pass -WithPG to run]"
  }

  Step-Log "ALL VERIFICATION GATES PASSED."
  exit 0
} finally {
  foreach ($k in $savedFishEnv.Keys) {
    Set-Item ("env:" + $k) $savedFishEnv[$k]
  }
}
