# Isolated Windows tests for install.ps1's upgrade path.
# Run: powershell -NoProfile -ExecutionPolicy Bypass -File scripts/test-install-ps1.ps1
$ErrorActionPreference = 'Stop'

$repo = Split-Path -Parent $PSScriptRoot
$install = Join-Path $repo 'install.ps1'
$powershell = (Get-Process -Id $PID).Path
$root = Join-Path ([System.IO.Path]::GetTempPath()) ('hobb-install-test-' + [Guid]::NewGuid().ToString('N'))
$fakes = Join-Path $root 'fakes'
$savedLocalAppData = $env:LOCALAPPDATA
$savedPath = $env:PATH
$savedMode = $env:FAKE_GO_MODE
$failures = 0

function Assert-True {
    param([bool]$Condition, [string]$Message)
    if ($Condition) {
        Write-Host "ok: $Message"
    }
    else {
        Write-Host "FAIL: $Message"
        $script:failures++
    }
}

function Invoke-FailedUpgrade {
    param([string]$Name, [string]$Mode, [bool]$Existing)

    $caseLocal = Join-Path $root (Join-Path $Name 'localappdata')
    $caseDest = Join-Path $caseLocal 'Programs\hobb'
    $caseExe = Join-Path $caseDest 'hobb.exe'
    New-Item -ItemType Directory -Force $caseDest | Out-Null
    $oldText = ''
    if ($Existing) {
        $oldText = 'old hobb binary'
        [System.IO.File]::WriteAllText($caseExe, $oldText)
    }

    $pathBefore = [Environment]::GetEnvironmentVariable('Path', 'User')
    $eap = $ErrorActionPreference
    $env:LOCALAPPDATA = $caseLocal
    $env:FAKE_GO_MODE = $Mode
    $env:PATH = $fakes + ';' + $savedPath
    $exit = 0
    $out = ''
    try {
        $ErrorActionPreference = 'Continue'
        $raw = & $powershell -NoProfile -ExecutionPolicy Bypass -File $install 2>&1
        $exit = $LASTEXITCODE
        $out = ($raw | Out-String)
    }
    finally {
        $ErrorActionPreference = $eap
        $env:LOCALAPPDATA = $savedLocalAppData
        $env:PATH = $savedPath
        $env:FAKE_GO_MODE = $savedMode
    }
    $pathAfter = [Environment]::GetEnvironmentVariable('Path', 'User')

    Assert-True ($exit -ne 0) "$Name exits non-zero"
    if ($Existing) {
        $kept = (Test-Path -LiteralPath $caseExe) -and ([System.IO.File]::ReadAllText($caseExe) -eq $oldText)
        Assert-True $kept "$Name keeps the pre-existing hobb.exe"
    }
    else {
        Assert-True (-not (Test-Path -LiteralPath $caseExe)) "$Name leaves no hobb.exe"
    }
    $left = @(Get-ChildItem -LiteralPath $caseDest -Force | ForEach-Object { $_.Name })
    if ($Existing) {
        Assert-True (($left.Count -eq 1) -and ($left[0] -eq 'hobb.exe')) "$Name leaves no staging files (found: $($left -join ', '))"
    }
    else {
        Assert-True ($left.Count -eq 0) "$Name leaves no staging files (found: $($left -join ', '))"
    }
    Assert-True ($pathAfter -eq $pathBefore) "$Name does not change the user PATH"
    if ($exit -eq 0) {
        Write-Host $out
    }
}

try {
    New-Item -ItemType Directory -Force $fakes | Out-Null

    $go = @'
@echo off
if /I not "%FAKE_GO_MODE%"=="smoke" exit /b 1
:loop
if "%~1"=="" exit /b 1
if /I "%~1"=="-o" goto got
shift
goto loop
:got
if "%~2"=="" exit /b 1
echo not a real executable>"%~2"
exit /b 0
'@
    $go = $go -replace "`r?`n", "`r`n"
    [System.IO.File]::WriteAllText((Join-Path $fakes 'go.cmd'), $go, [System.Text.Encoding]::ASCII)

    Invoke-FailedUpgrade -Name 'build-failure-upgrade' -Mode 'fail' -Existing $true
    Invoke-FailedUpgrade -Name 'smoke-failure-upgrade' -Mode 'smoke' -Existing $true
    Invoke-FailedUpgrade -Name 'build-failure-fresh' -Mode 'fail' -Existing $false
}
finally {
    $env:LOCALAPPDATA = $savedLocalAppData
    $env:PATH = $savedPath
    $env:FAKE_GO_MODE = $savedMode
    Remove-Item -LiteralPath $root -Recurse -Force -ErrorAction SilentlyContinue
}

if ($failures -ne 0) {
    throw "$failures check(s) failed"
}
Write-Host 'All install.ps1 upgrade safety tests passed.'
