# scripts/build.ps1 - one-shot build-and-run script for English-SQL (Windows).
# Usage: .\scripts\build.ps1 [script.esql]
# Defaults to examples\file_ops.esql when no argument is supplied.
#
# Requirements: Go 1.22+ and a C compiler (gcc/clang/MSVC) on PATH.

[CmdletBinding()]
param(
    [string]$Script = "examples\file_ops.esql"
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

$Root = Split-Path -Parent $PSScriptRoot
Push-Location $Root

try {
    # -- 1. Check prerequisites ------------------------------------------
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
        Write-Error "'go' not found. Install Go 1.22+ and retry."
    }

    $cc = @("gcc","clang","cc","cl") | Where-Object { Get-Command $_ -ErrorAction SilentlyContinue } | Select-Object -First 1
    if (-not $cc) {
        Write-Error "No C compiler found (tried gcc, clang, cc, cl). Install one and retry."
    }

    Write-Host "-> Using C compiler: $cc"

    # -- 2. Build the Go compiler driver ---------------------------------
    Write-Host "-> Building English-SQL compiler..."
    & go build -o english-sql.exe .\cmd
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    $size = (Get-Item "english-sql.exe").Length / 1KB
    Write-Host "   Done: $([math]::Round($size,1)) KB binary at $Root\english-sql.exe"

    # -- 3. Run the script -----------------------------------------------
    if (-not (Test-Path $Script)) {
        Write-Error "Script not found: $Script"
    }
    Write-Host "-> Running script: $Script"
    & .\english-sql.exe $Script
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host ""
    Write-Host "OK  Done"
}
finally {
    Pop-Location
}
