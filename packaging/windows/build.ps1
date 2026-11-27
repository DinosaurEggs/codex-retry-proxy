param(
    [Parameter(Mandatory = $true)][string]$Version,
    [Parameter(Mandatory = $true)][string]$OutputDir,
    [Parameter(Mandatory = $true)][string]$Compiler
)
$ErrorActionPreference = 'Stop'
$OutputDir = [IO.Path]::GetFullPath($OutputDir)
$icon = (Resolve-Path "$PSScriptRoot\..\..\assets\icon.ico").Path
New-Item -ItemType Directory -Force -Path $OutputDir | Out-Null
$work = Join-Path ([IO.Path]::GetTempPath()) ([Guid]::NewGuid().ToString())
New-Item -ItemType Directory -Path $work | Out-Null
try {
    & "$PSScriptRoot\generate-icon.cmd"
    if ($LASTEXITCODE -ne 0) { throw 'Icon resource generation failed' }
    $env:CGO_ENABLED = '0'
    $env:GOOS = 'windows'
    foreach ($arch in @('amd64', 'arm64')) {
        $env:GOARCH = $arch
        $name = "codex-retry-proxy-windows-$arch"
        $binary = Join-Path $work 'codex-retry-proxy.exe'
        & go build -trimpath -o $binary .
        if ($LASTEXITCODE -ne 0) { throw "Portable build failed: $arch" }
        Compress-Archive -LiteralPath $binary -DestinationPath (Join-Path $OutputDir "$name.zip") -Force

        & go build -trimpath -ldflags '-X main.installMode=installed' -o $binary .
        if ($LASTEXITCODE -ne 0) { throw "Installed build failed: $arch" }
        $architecture = if ($arch -eq 'amd64') { 'x64os' } else { 'arm64' }
        & $Compiler "/DAppVersion=$Version" "/DAppArch=$arch" "/DAppArchitecture=$architecture" "/DBinaryPath=$binary" "/DOutputDir=$OutputDir" "/DIconPath=$icon" "$PSScriptRoot\installer.iss"
        if ($LASTEXITCODE -ne 0) { throw "Installer build failed: $arch" }
    }
}
finally {
    $root = (Resolve-Path "$PSScriptRoot\..\..").Path
    [IO.File]::Delete((Join-Path $root 'rsrc_windows_amd64.syso'))
    [IO.File]::Delete((Join-Path $root 'rsrc_windows_arm64.syso'))
    Remove-Item -LiteralPath $work -Recurse -Force
}
