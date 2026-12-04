[CmdletBinding()]
param(
    [string]$Zig,
    [string]$QemuTools,
    [string]$ToolsRoot
)

$ErrorActionPreference = 'Stop'
$repo = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot '../../..'))
if (!$ToolsRoot) { $ToolsRoot = Join-Path $repo '.tmp/layerdriver-tools' }
if (!$Zig) { $Zig = Join-Path $repo '.tmp/layerboot-tools/zig-x86_64-windows-0.15.2/zig.exe' }
if (!$QemuTools) { $QemuTools = Join-Path $repo '.tmp/layerboot-tools/qemu-2025' }
$Zig = (Get-Command $Zig).Source
$qemuImg = (Resolve-Path -LiteralPath (Join-Path $QemuTools 'qemu-img.exe')).Path
$qemuIo = (Resolve-Path -LiteralPath (Join-Path $QemuTools 'qemu-io.exe')).Path
$ToolsRoot = [IO.Path]::GetFullPath($ToolsRoot)
$env:ZIG_GLOBAL_CACHE_DIR = Join-Path $ToolsRoot 'zig-global'
$env:ZIG_LOCAL_CACHE_DIR = Join-Path $ToolsRoot 'zig-local'
$scratch = Join-Path $ToolsRoot ('test-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $scratch -Force | Out-Null

function Invoke-Checked([string]$Program, [string[]]$Arguments) {
    & $Program @Arguments
    if ($LASTEXITCODE -ne 0) { throw "$Program failed with exit code $LASTEXITCODE" }
}

$scsiTest = Join-Path $scratch 'scsi-test.exe'
$backendTest = Join-Path $scratch 'backend-test.exe'
$recordTest = Join-Path $scratch 'record-test.exe'
$readerTest = Join-Path $scratch 'reader-test.exe'
$efiConfigTest = Join-Path $scratch 'efi-config-test.exe'
$flags = @('cc', '-std=c11', '-O2', '-UNDEBUG', '-Wall', '-Wextra', '-Werror', '-I', $PSScriptRoot)
Push-Location $repo
try {
    Invoke-Checked $Zig ($flags + @('cloudos/windows/layerdisk/scsi.c', 'cloudos/windows/layerdisk/tests/scsi_test.c', '-o', $scsiTest))
    Invoke-Checked $Zig ($flags + @('cloudos/windows/layerdisk/scsi.c', 'cloudos/windows/layerdisk/backend.c',
                                   'cloudos/firmware/qcow2/qcow2.c', 'cloudos/storage/qcow2rw/qcow2rw.c',
                                   'cloudos/windows/layerdisk/tests/backend_test.c', '-o', $backendTest))
    Invoke-Checked $Zig ($flags + @('cloudos/firmware/handoffnode/test_record.c', '-o', $recordTest))
    Invoke-Checked $Zig ($flags + @('-I', 'cloudos/firmware/qcow2', 'cloudos/firmware/qcow2/qcow2.c',
                                   'cloudos/firmware/qcow2/tests/test_qcow2.c', '-o', $readerTest))
    Invoke-Checked $Zig ($flags + @('cloudos/firmware/uefi/layerboot.c', 'cloudos/firmware/uefi/test_layerboot.c', '-o', $efiConfigTest))
    Invoke-Checked $scsiTest @()
    Invoke-Checked $recordTest @()
    'CLHB record comparisons passed'
    Invoke-Checked $readerTest @()
    Invoke-Checked $efiConfigTest @()
} finally {
    Pop-Location
}

Push-Location $scratch
try {
    $options = 'compat=1.1,cluster_size=65536,lazy_refcounts=off'
    Invoke-Checked $qemuImg @('create', '-f', 'qcow2', '-o', $options, 'base.qcow2', '256K')
    Invoke-Checked $qemuIo @('-f', 'qcow2', '-c', 'write -P 0x41 0 256k', 'base.qcow2')
    Invoke-Checked $qemuImg @('create', '-f', 'qcow2', '-F', 'qcow2', '-b', 'base.qcow2', '-o', $options, 'middle.qcow2')
    Invoke-Checked $qemuImg @('create', '-f', 'qcow2', '-F', 'qcow2', '-b', 'middle.qcow2', '-o', $options, 'active.qcow2')
    $before = (Get-FileHash -LiteralPath 'base.qcow2','middle.qcow2').Hash
    Invoke-Checked $backendTest @('base.qcow2', 'middle.qcow2', 'active.qcow2')
    $after = (Get-FileHash -LiteralPath 'base.qcow2','middle.qcow2').Hash
    if (($before -join ':') -ne ($after -join ':')) { throw 'A parent image was modified.' }
    Invoke-Checked $qemuImg @('check', '-f', 'qcow2', 'active.qcow2')
    'Parent SHA-256 hashes unchanged'
    "Host tests passed; disposable files: $scratch"
} finally {
    Pop-Location
}
