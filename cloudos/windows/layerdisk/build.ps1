[CmdletBinding()]
param(
    [string]$Zig,
    [string]$Python = 'python',
    [string]$ToolsRoot,
    [string]$OutputName = 'dev-only',
    [switch]$GetKits
)

$ErrorActionPreference = 'Stop'
$repo = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot '../../..'))
if (!$ToolsRoot) { $ToolsRoot = Join-Path $repo '.tmp/layerdriver-tools' }
$ToolsRoot = [IO.Path]::GetFullPath($ToolsRoot)
if (!$Zig) { $Zig = Join-Path $repo '.tmp/layerboot-tools/zig-x86_64-windows-0.15.2/zig.exe' }
$Zig = (Get-Command $Zig).Source
if ($OutputName -notmatch '^[a-zA-Z0-9][a-zA-Z0-9-]{0,47}$') { throw 'OutputName must be a simple directory name.' }
$output = Join-Path $ToolsRoot $OutputName
$env:ZIG_GLOBAL_CACHE_DIR = Join-Path $ToolsRoot 'zig-global'
$env:ZIG_LOCAL_CACHE_DIR = Join-Path $ToolsRoot 'zig-local'

function Invoke-Checked([string]$Program, [string[]]$Arguments) {
    & $Program @Arguments
    if ($LASTEXITCODE -ne 0) { throw "$Program failed with exit code $LASTEXITCODE" }
}

function Get-Kit([string]$Package, [string]$Hash, [string]$RequiredPath) {
    $root = Join-Path $ToolsRoot $Package
    if (!$GetKits) {
        if (!(Test-Path -LiteralPath (Join-Path $root $RequiredPath))) {
            throw "Missing $Package media. Use -GetKits or extract the pinned Microsoft NuGet package into $root."
        }
        return $root
    }
    $version = '10.0.26100.4204'
    $archive = Join-Path $ToolsRoot "$Package.$version.zip"
    if (!(Test-Path -LiteralPath $archive)) {
        $url = "https://api.nuget.org/v3-flatcontainer/$Package/$version/$Package.$version.nupkg"
        $download = "$archive.download"
        Invoke-Checked 'curl.exe' @('-fLsS', '--retry', '2', $url, '-o', $download)
        if ((Get-FileHash -LiteralPath $download -Algorithm SHA256).Hash -ne $Hash) { throw "Bad SHA-256: $download" }
        Move-Item -LiteralPath $download -Destination $archive
    }
    if ((Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash -ne $Hash) { throw "Bad SHA-256: $archive" }
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    $zip = [IO.Compression.ZipFile]::OpenRead($archive)
    try {
        $rootPrefix = [IO.Path]::GetFullPath($root) + [IO.Path]::DirectorySeparatorChar
        foreach ($entry in $zip.Entries) {
            if (!$entry.Name -or $entry.FullName -notmatch '(^c/Include/10\.0\.26100\.0/(km|shared)/|^c/Lib/10\.0\.26100\.0/km/x64/|^c/um/x64/(kernel32|advapi32)\.lib$|/infverif\.exe$)') { continue }
            $target = [IO.Path]::GetFullPath((Join-Path $root $entry.FullName))
            if (!$target.StartsWith($rootPrefix, [StringComparison]::OrdinalIgnoreCase)) { throw "Invalid package path: $target" }
            [void][IO.Directory]::CreateDirectory([IO.Path]::GetDirectoryName($target))
            [IO.Compression.ZipFileExtensions]::ExtractToFile($entry, $target, $true)
        }
    } finally {
        $zip.Dispose()
    }
    if (!(Test-Path -LiteralPath (Join-Path $root $RequiredPath))) { throw "Incomplete $Package extraction." }
    return $root
}

New-Item -ItemType Directory -Path $ToolsRoot,$output -Force | Out-Null
$kitVersion = '10.0.26100.0'
$wdk = Get-Kit 'microsoft.windows.wdk.x64' '829FCD80AFF6850E72193D56EF5D9C59414C8AA32AA4CB366419B146F4B6CF6A' "c/Include/$kitVersion/km/storport.h"
$sdk = Get-Kit 'microsoft.windows.sdk.cpp' '0653AA3DAB7FC269FA8F3DA0493D6BBDDBFD79AB83AB94837C2F209A584596EB' "c/Include/$kitVersion/shared/ntdddisk.h"
$null = Get-Kit 'microsoft.windows.sdk.cpp.x64' 'EA4947D9A8EC715B78BE40FB9BF3DCEE91518098B7D7DD24B293FE7C021576C7' 'c/um/x64/kernel32.lib'
$wdk = Join-Path $wdk 'c'
$sdk = Join-Path $sdk 'c'
$library = Join-Path $wdk "Lib/$kitVersion/km/x64"
$verifier = Join-Path $wdk "tools/$kitVersion/x64/infverif.exe"
$flags = @('cc', '-target', 'x86_64-windows-msvc', '-mcpu=baseline', '-nostdlib', '-ffreestanding', '-fms-extensions', '-fms-compatibility',
           '-Xclang', '-stack-protector', '-Xclang', '2', '-D_AMD64_', '-D_WIN64', '-D_KERNEL_MODE',
           '-DNTDDI_VERSION=0x0A000008', '-D_WIN32_WINNT=0x0A00', '-DWINVER=0x0A00', '-std=c11',
           '-isystem', "$wdk/Include/$kitVersion/km", '-isystem', "$wdk/Include/$kitVersion/km/crt",
           '-isystem', "$sdk/Include/$kitVersion/shared", '-Wall', '-Wextra', '-Werror', '-O2', '-g', '-gcodeview', '-c')
$sources = @('windows/layerdisk/miniport.c', 'windows/layerdisk/volumes.c', 'windows/layerdisk/handoff.c',
             'windows/layerdisk/scsi.c', 'windows/layerdisk/backend.c', 'firmware/uefi/layerboot.c',
             'firmware/qcow2/qcow2.c', 'storage/qcow2rw/qcow2rw.c')
$scratch = Join-Path $ToolsRoot 'build-work'
New-Item -ItemType Directory -Path $scratch -Force | Out-Null
$lock = [IO.File]::Open((Join-Path $scratch 'build.lock'), [IO.FileMode]::OpenOrCreate, [IO.FileAccess]::ReadWrite, [IO.FileShare]::None)
Push-Location $repo
try {
    $objects = foreach ($source in $sources) {
        $object = Join-Path $scratch ([IO.Path]::GetFileNameWithoutExtension($source) + '.obj')
        Invoke-Checked $Zig ($flags + @("cloudos/$source", '-o', $object))
        $object
    }
    Push-Location $scratch
    try {
        $link = @('lld-link', '/driver', '/subsystem:native,10.0', '/machine:x64', '/nodefaultlib', '/entry:GsDriverEntry',
                  '/dynamicbase', '/nxcompat', '/integritycheck', '/debug', '/Brepro', '/release', '/pdbaltpath:%_PDB%',
                  '/out:CloudOSLayerDisk.sys', '/pdb:CloudOSLayerDisk.pdb')
        $libs = @('ntoskrnl.lib', 'storport.lib', 'aux_klib.lib', 'bufferoverflowfastfailk.lib') | ForEach-Object { Join-Path $library $_ }
        Invoke-Checked $Zig ($link + $objects + $libs)
    } finally {
        Pop-Location
    }
    Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'CloudOSLayerDisk.inf') -Destination $scratch
    Invoke-Checked $verifier @('/v', '/w', (Join-Path $scratch 'CloudOSLayerDisk.inf'))
    Invoke-Checked $verifier @('/v', '/h', (Join-Path $scratch 'CloudOSLayerDisk.inf'))
    Invoke-Checked $Python @((Join-Path $PSScriptRoot 'verify_pe.py'), (Join-Path $scratch 'CloudOSLayerDisk.sys'))
    $readmeSource = Join-Path $PSScriptRoot 'README.md'
    if (-not (Test-Path -LiteralPath $readmeSource)) {
        $docsRoot = if ($env:CLOUDOS_DOCS_DIR) { $env:CLOUDOS_DOCS_DIR } else { 'E:\CloudOS-docs' }
        $readmeSource = Join-Path $docsRoot 'cloudos\windows\layerdisk\README.md'
    }
    $files = @('CloudOSLayerDisk.inf', 'CloudOSLayerDisk.sys', 'CloudOSLayerDisk.pdb')
    if (Test-Path -LiteralPath $readmeSource) {
        Copy-Item -LiteralPath $readmeSource -Destination (Join-Path $scratch 'README.md')
        $files += 'README.md'
    }
    foreach ($file in $files) {
        Copy-Item -LiteralPath (Join-Path $scratch $file) -Destination $output
    }
    $checksums = foreach ($file in $files) {
        $hash = (Get-FileHash -LiteralPath (Join-Path $output $file) -Algorithm SHA256).Hash.ToLowerInvariant()
        "$hash  $file"
    }
    $checksums | Set-Content -LiteralPath (Join-Path $output 'SHA256SUMS.txt') -Encoding ascii
    "Unsigned development package: $output"
    $checksums
} finally {
    Pop-Location
    $lock.Dispose()
}
