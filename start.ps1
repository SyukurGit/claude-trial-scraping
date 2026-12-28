#requires -Version 7.1
[CmdletBinding()]
param(
    [switch]$Check,
    [switch]$Pair,
    [switch]$FreeX,
    [ValidateSet('amd64', 'arm64')][string]$BuildLinux
)

$ErrorActionPreference = 'Stop'
$previous = $env:RADAR_TG_TOKEN
$previousWeir = $env:RADAR_WEIR_KEY
$previousOS, $previousArch, $previousCGO = $env:GOOS, $env:GOARCH, $env:CGO_ENABLED
Push-Location $PSScriptRoot
try {
    if ($BuildLinux) {
        if ($Check -or $Pair -or $FreeX) { throw '-BuildLinux harus dipakai sendiri' }
        $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = 'linux', $BuildLinux, '0'
        $dir = Join-Path $PSScriptRoot "dist/linux-$BuildLinux"
        New-Item -Path $dir -ItemType Directory -Force | Out-Null
        & go build -trimpath -ldflags '-s -w' -o (Join-Path $dir 'claude-radar') .
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
        foreach ($script in 'install-vps.sh', 'install-facebook.sh') {
            $installer = [IO.File]::ReadAllText((Join-Path $PSScriptRoot $script))
            [IO.File]::WriteAllText((Join-Path $dir $script), $installer.Replace("`r`n", "`n"))
        }
        Write-Host "Salin folder $dir ke VPS, lalu jalankan sudo bash install-vps.sh [nama-instance] di dalam folder."
        exit 0
    }
    if ($Check -and $Pair) { throw 'Pilih -Check atau -Pair' }
    $options = @()
    if ($Check) { $options += '--check' }
    if ($Pair) { $options += '--pair' }
    if ($FreeX -and -not $previousWeir) {
        $env:RADAR_WEIR_KEY = Read-Host 'API key Weir Free, scope read:x (tidak disimpan)' -MaskInput
        if ([string]::IsNullOrWhiteSpace($env:RADAR_WEIR_KEY)) { throw 'Key Weir kosong' }
    }
    if (-not $Check -and -not $previous) {
        $env:RADAR_TG_TOKEN = Read-Host 'Token bot khusus dari @BotFather (tidak disimpan)' -MaskInput
    }
    & go run . @options
    exit $LASTEXITCODE
} finally {
    $env:RADAR_TG_TOKEN = $previous
    $env:RADAR_WEIR_KEY = $previousWeir
    $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = $previousOS, $previousArch, $previousCGO
    Pop-Location
}
