#requires -Version 5.1
[CmdletBinding()]
param(
    [string] $OutputPath,
    [switch] $Test,
    [switch] $Core,
    [switch] $Offline,
    [switch] $Zip
)
$ErrorActionPreference = 'Stop'
if (!$OutputPath) { $OutputPath = Join-Path $PSScriptRoot 'dist' }
$target = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutputPath)
$work = Join-Path ([IO.Path]::GetTempPath()) ('smartclash-rust-' + [guid]::NewGuid().ToString('N'))
$backup = @{}
foreach ($key in 'PATH','RUSTUP_HOME','CARGO_HOME','GOOS','GOARCH','CGO_ENABLED','GOWORK','GOPROXY','SMARTCLASH_TEST_CORE','PYTHONIOENCODING') {
    $backup[$key]=[Environment]::GetEnvironmentVariable($key,'Process')
}
function Invoke-SmartClashTool {
    param([string]$Exe, [string[]]$Arguments)
    $ErrorActionPreference='Continue'
    & $Exe @Arguments
    if ($LASTEXITCODE) { throw "Build failed in $Exe with exit code $LASTEXITCODE" }
}
Push-Location -LiteralPath $PSScriptRoot
try {
    if (Test-Path -LiteralPath '.toolchain\cargo\bin\cargo.exe') {
        $env:CARGO_HOME=Join-Path $PSScriptRoot '.toolchain\cargo'
        $env:RUSTUP_HOME=Join-Path $PSScriptRoot '.toolchain\rustup'
        $env:PATH="$env:CARGO_HOME\bin;$env:PATH"
    }
    $env:GOOS='windows'
    $env:GOARCH='amd64'
    $env:GOWORK='off'
    $env:CGO_ENABLED='0'
    $env:PYTHONIOENCODING='utf-8'
    $env:SMARTCLASH_TEST_CORE=if ($Core) {'1'}else{$null}
    $rustFlags=@('--release','--locked','--manifest-path','native\Cargo.toml','--target-dir','native\target')
    if ($Offline) { $env:GOPROXY='off'; $rustFlags+='--offline' }
    $bundle = Join-Path $work 'app'
    $null = New-Item -ItemType Directory -Path $bundle
    if ($Test -or $Core) {
        Invoke-SmartClashTool go @('vet','-mod=readonly','./...')
        Invoke-SmartClashTool go @('test','-mod=readonly','-count=1','./...')
        Invoke-SmartClashTool cargo (@('test')+$rustFlags)
    }
    Invoke-SmartClashTool go @('build','-mod=readonly','-trimpath','-buildvcs=false','-ldflags=-s -w','-o',"$bundle\SmartClash-Web.exe",'.')
    Invoke-SmartClashTool cargo (@('build')+$rustFlags)
    Copy-Item -LiteralPath 'native\target\release\smartclash.exe' -Destination "$bundle\SmartClash.exe"
    if ($Test -or $Core) {
        Invoke-SmartClashTool python @('-B','tests\packaged.py','--dist',$bundle,'--report',"$work\tests-report.json")
    }
    if ($Zip) {
        Add-Type -AssemblyName System.IO.Compression.FileSystem
        $null=New-Item -ItemType Directory -Path "$work\web-only"
        Copy-Item -LiteralPath "$bundle\SmartClash-Web.exe" -Destination "$work\web-only"
        [IO.Compression.ZipFile]::CreateFromDirectory($bundle,"$work\SmartClash-win-x64.zip")
        [IO.Compression.ZipFile]::CreateFromDirectory("$work\web-only","$work\SmartClash-Web-win-x64.zip")
        Copy-Item -LiteralPath "$work\SmartClash-win-x64.zip","$work\SmartClash-Web-win-x64.zip" -Destination $bundle
    }
    $hashes=foreach($file in Get-ChildItem -LiteralPath $bundle -File | Sort-Object Name){
        (Get-FileHash -LiteralPath $file.FullName -Algorithm SHA256).Hash.ToLowerInvariant()+'  '+$file.Name
    }
    Set-Content -LiteralPath "$bundle\SHA256SUMS" -Value $hashes -Encoding ascii
    if ($Test -or $Core) { Copy-Item -LiteralPath "$work\tests-report.json" -Destination $bundle }
    $null=New-Item -ItemType Directory -Force -Path $target
    Get-ChildItem -LiteralPath $bundle -File | Copy-Item -Destination $target -Force
    Write-Host "SmartClash Windows and Web are ready in $target"
} finally {
    Pop-Location
    foreach($key in $backup.Keys){[Environment]::SetEnvironmentVariable($key,$backup[$key],'Process')}
    if (Test-Path -LiteralPath $work -PathType Container) {
        $abs=(Resolve-Path -LiteralPath $work).ProviderPath
        $root=(Resolve-Path -LiteralPath ([IO.Path]::GetTempPath())).ProviderPath.TrimEnd('\')
        if ((Split-Path -Parent $abs) -eq $root -and (Split-Path -Leaf $abs) -match '^smartclash-rust-[a-f0-9]{32}$') {
            Remove-Item -LiteralPath $abs -Recurse -Force
        }
    }
}
