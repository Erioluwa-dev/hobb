# Builds hobb from this checkout and installs it for the current user.
#   powershell -ExecutionPolicy Bypass -File install.ps1
#   powershell -ExecutionPolicy Bypass -File install.ps1 -Uninstall
param([switch]$Uninstall)

$ErrorActionPreference = 'Stop'
$dest = Join-Path $env:LOCALAPPDATA 'Programs\hobb'
$exe = Join-Path $dest 'hobb.exe'

function Get-UserPathEntries {
    $raw = [Environment]::GetEnvironmentVariable('Path', 'User')
    if ([string]::IsNullOrEmpty($raw)) { return @() }
    return @($raw -split ';' | Where-Object { $_ -ne '' })
}

if ($Uninstall) {
    if (Test-Path $dest) { Remove-Item -Recurse -Force $dest }
    $kept = @(Get-UserPathEntries | Where-Object { $_ -ne $dest })
    [Environment]::SetEnvironmentVariable('Path', ($kept -join ';'), 'User')
    # The kill log under %LOCALAPPDATA%\hobb is a record of what was
    # killed, so it is left in place.
    Write-Host "Removed $dest and its PATH entry."
    return
}

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    throw 'Go is not on PATH. Install it from https://go.dev/dl/ and run this again.'
}

New-Item -ItemType Directory -Force $dest | Out-Null
Push-Location $PSScriptRoot
try {
    go build -o $exe ./cmd/hobb
    if ($LASTEXITCODE -ne 0) { throw "go build failed with exit code $LASTEXITCODE" }
}
finally {
    Pop-Location
}
Write-Host "Installed $exe"

$entries = Get-UserPathEntries
if ($entries -contains $dest) {
    Write-Host 'Already on your PATH.'
}
else {
    [Environment]::SetEnvironmentVariable('Path', (@($entries) + $dest) -join ';', 'User')
    Write-Host 'Added to your user PATH. Open a new terminal, then run: hobb ps'
}
