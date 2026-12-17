[CmdletBinding()]
param(
    [string]$GoPath = 'go',
    [string]$OutputDirectory = (Join-Path $PSScriptRoot 'dist'),
    [string]$OutputName = 't3-usage-tray.exe'
)

$ErrorActionPreference = 'Stop'
$dist = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutputDirectory)
New-Item -ItemType Directory -Path $dist -Force | Out-Null

$oldCgo = $env:CGO_ENABLED
$oldGoOS = $env:GOOS
$oldGoArch = $env:GOARCH
try {
    $env:CGO_ENABLED = '0'
    $env:GOOS = 'windows'
    $env:GOARCH = 'amd64'
    Push-Location -LiteralPath $PSScriptRoot
    try {
        $assets = Join-Path $PSScriptRoot 'assets'
        New-Item -ItemType Directory -Path $assets -Force | Out-Null
        & $GoPath run ./cmd/genicon -out (Join-Path $assets 'app.ico')
        if ($LASTEXITCODE -ne 0) { throw 'icon generation failed' }
        $syso = Join-Path $PSScriptRoot 'cmd\t3-usage-tray\rsrc_windows_amd64.syso'
        & $GoPath run github.com/akavel/rsrc@v0.10.2 -ico (Join-Path $assets 'app.ico') -arch amd64 -o $syso
        if ($LASTEXITCODE -ne 0) {
            if (Test-Path -LiteralPath $syso) {
                Write-Warning 'rsrc unavailable; falling back to the existing embedded icon resource'
            } else {
                throw 'resource embedding failed'
            }
        }
        & $GoPath build -buildvcs=false -ldflags="-H windowsgui -s -w" -o (Join-Path $dist $OutputName) ./cmd/t3-usage-tray
        if ($LASTEXITCODE -ne 0) {
            throw "Go build failed (exit $LASTEXITCODE)."
        }
        Write-Host "Build succeeded: $(Join-Path $dist $OutputName)"
    }
    finally {
        Pop-Location
    }
}
finally {
    $env:CGO_ENABLED = $oldCgo
    $env:GOOS = $oldGoOS
    $env:GOARCH = $oldGoArch
}
