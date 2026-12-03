# BuddyPool Windows x64 Build and Packaging Script
$ErrorActionPreference = "Stop"

# Refresh environment path
$env:Path = [System.Environment]::GetEnvironmentVariable("Path","Machine") + ";" + [System.Environment]::GetEnvironmentVariable("Path","User")

$ProjectRoot = Resolve-Path (Join-Path $PSScriptRoot "..")
Set-Location $ProjectRoot

Write-Host "==========================================" -ForegroundColor Cyan
Write-Host " Building BuddyPool (Windows x64 Single EXE)" -ForegroundColor Cyan
Write-Host "==========================================" -ForegroundColor Cyan

# 1. Check Go compiler
$GoVersion = go version
Write-Host "Compiler: $GoVersion" -ForegroundColor Green

# 2. Run test suites
Write-Host "`nRunning Unit & Integration Tests..." -ForegroundColor Yellow
go test ./tests/unit ./tests/integration ./tests/e2e
if ($LASTEXITCODE -ne 0) {
    Write-Error "Test suites failed. Aborting build."
    exit 1
}
Write-Host "All test suites passed!" -ForegroundColor Green

# 3. Compile standalone binary with embedded assets
$OutputDir = Join-Path $ProjectRoot "dist"
if (!(Test-Path $OutputDir)) {
    New-Item -ItemType Directory -Path $OutputDir -Force | Out-Null
} else {
    # Only remove prior build artifacts, NEVER delete user data / databases
    Get-ChildItem -Path $OutputDir -File -Filter "buddypool*" | Remove-Item -Force
    if (Test-Path (Join-Path $OutputDir "staging")) {
        Remove-Item -Recurse -Force (Join-Path $OutputDir "staging")
    }
}

$ExePath = Join-Path $OutputDir "buddypool.exe"
Write-Host "`nCompiling buddypool.exe..." -ForegroundColor Yellow
$env:CGO_ENABLED = "0"
$env:GOOS = "windows"
$env:GOARCH = "amd64"

go build -ldflags="-s -w -X 'github.com/nicegui/buddypool/internal/monitor.CurrentAppVersion=v1.6.1'" -o $ExePath ./cmd/buddypool
if ($LASTEXITCODE -ne 0) {
    Write-Error "Go build failed."
    exit 1
}

$ExeSize = (Get-Item $ExePath).Length / 1MB
Write-Host ("Compiled binary size: {0:N2} MB" -f $ExeSize) -ForegroundColor Green

# 4. Assemble Portable Release ZIP
$StagingDir = Join-Path $OutputDir "staging"
New-Item -ItemType Directory -Path $StagingDir -Force | Out-Null

Copy-Item $ExePath -Destination $StagingDir
Copy-Item (Join-Path $ProjectRoot "README.md") -Destination $StagingDir
Copy-Item (Join-Path $ProjectRoot "REVIEW_HANDOFF.md") -Destination $StagingDir -ErrorAction SilentlyContinue
Copy-Item (Join-Path $ProjectRoot "config.example.yaml") -Destination $StagingDir
Copy-Item (Join-Path $ProjectRoot "THIRD_PARTY_LICENSES.md") -Destination $StagingDir

$StagingDocs = Join-Path $StagingDir "docs"
New-Item -ItemType Directory -Path $StagingDocs -Force | Out-Null
Copy-Item (Join-Path $ProjectRoot "docs\upstream-capabilities.md") -Destination $StagingDocs
Copy-Item (Join-Path $ProjectRoot "docs\openapi.yaml") -Destination $StagingDocs

$ZipPath = Join-Path $OutputDir "buddypool-windows-amd64.zip"
Write-Host "`nCreating release zip package..." -ForegroundColor Yellow
Compress-Archive -Path "$StagingDir\*" -DestinationPath $ZipPath -Force
Remove-Item -Recurse -Force $StagingDir

# 5. Compute SHA-256
$Hash = (Get-FileHash -Path $ZipPath -Algorithm SHA256).Hash
$HashFile = Join-Path $OutputDir "buddypool-windows-amd64.zip.sha256"
"$Hash  buddypool-windows-amd64.zip" | Out-File -FilePath $HashFile -Encoding utf8

Write-Host "==========================================" -ForegroundColor Cyan
Write-Host " Build Complete!" -ForegroundColor Green
Write-Host " Package: $ZipPath" -ForegroundColor White
Write-Host " SHA-256: $Hash" -ForegroundColor Yellow
Write-Host "==========================================" -ForegroundColor Cyan
