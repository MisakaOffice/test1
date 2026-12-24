param([ValidatePattern('^[a-z0-9][a-z0-9-]{0,63}$')][string]$Candidate)

$ErrorActionPreference = "Stop"

$CloudOSRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$RepoRoot = (Resolve-Path (Join-Path $CloudOSRoot "..")).Path
$CoreRoot = Join-Path $CloudOSRoot "core"
$ClientRoot = Join-Path $RepoRoot "cloudos-client"
$OutputRoot = Join-Path $CloudOSRoot "output"
$FleetVersion = (& git -C $RepoRoot describe --always --dirty --tags 2>$null) -join ''
if (-not $FleetVersion) { $FleetVersion = 'dev' }
if ($Candidate) {
  $OutputRoot = Join-Path $OutputRoot $Candidate
  if (Test-Path -LiteralPath $OutputRoot) { throw 'Candidate directory already exists; choose a fresh name.' }
}
$StageRoot = Join-Path $OutputRoot "cloudos-staging-amd64"
$ArchivePath = Join-Path $OutputRoot "cloudos-staging-amd64.tar.gz"

function Copy-Required([string]$Source, [string]$Destination) {
  if (-not (Test-Path -LiteralPath $Source)) { throw "Required artifact missing: $Source" }
  $parent = Split-Path -Parent $Destination
  New-Item -ItemType Directory -Force -Path $parent | Out-Null
  Copy-Item -LiteralPath $Source -Destination $Destination -Force
}

foreach ($entry in 'package.json','out\main\index.js','out\preload\index.js','out\renderer\index.html') {
  if (-not (Test-Path -LiteralPath (Join-Path $ClientRoot $entry) -PathType Leaf)) {
    throw "Missing cloudos-client\$entry. Run npm run build in cloudos-client first."
  }
}
if ((Get-Content -Raw -LiteralPath (Join-Path $CoreRoot 'go.mod')) -cnotmatch '(?m)^module clouddesktop/cloudos/core\s*$') {
  throw 'Expected the clouddesktop/cloudos/core module.'
}

New-Item -ItemType Directory -Force -Path $OutputRoot | Out-Null
if (Test-Path -LiteralPath $StageRoot) {
  $stageEntry = Get-Item -LiteralPath $StageRoot -Force
  $verifiedOutput = (Resolve-Path -LiteralPath $OutputRoot).Path
  if (($stageEntry.Attributes -band [IO.FileAttributes]::ReparsePoint) -or $stageEntry.FullName -ne (Join-Path $verifiedOutput 'cloudos-staging-amd64')) { throw 'Unexpected staging directory; refusing cleanup.' }
  Remove-Item -LiteralPath $stageEntry.FullName -Recurse -Force
}
New-Item -ItemType Directory -Force -Path $StageRoot | Out-Null

$libexec = Join-Path $StageRoot "rootfs\usr\local\libexec"
$etcSystemd = Join-Path $StageRoot "rootfs\etc\systemd\system"
$etcTci = Join-Path $StageRoot "rootfs\etc\tci"
$clientOut = Join-Path $StageRoot "rootfs\opt\tci\cloudos\admin-client\out"
$manifest = Join-Path $StageRoot "manifest"
New-Item -ItemType Directory -Force -Path $libexec, $etcSystemd, $etcTci, $clientOut, $manifest | Out-Null

$factoryHash = & python -B (Join-Path $PSScriptRoot 'gui-native-media\package.py') stage-factory-efi --root (Join-Path $StageRoot 'rootfs')
if ($LASTEXITCODE -ne 0 -or $factoryHash -isnot [string] -or $factoryHash -cnotmatch '^[0-9a-f]{64}$') { throw 'Factory EFI build or validation failed' }
$defaultBootHash = & python -B (Join-Path $PSScriptRoot 'gui-native-media\package.py') stage-defaultboot-efi --root (Join-Path $StageRoot 'rootfs')
if ($LASTEXITCODE -ne 0 -or $defaultBootHash -isnot [string] -or $defaultBootHash -cnotmatch '^[0-9a-f]{64}$') { throw 'Default-boot selector build or validation failed' }
$factoryLink = "-X clouddesktop/cloudos/core/internal/factorynative.factoryEFIHash=$factoryHash"
$factoryLink += " -X clouddesktop/cloudos/core/internal/cloudfleet.Version=$FleetVersion"
if ($env:CLOUDOS_INSTANCE_MANAGER -or $env:CLOUDOS_INSTANCE_BCD -or $env:CLOUDOS_INSTANCE_MANAGER_SHA256) {
  if (!$env:CLOUDOS_INSTANCE_MANAGER -or !$env:CLOUDOS_INSTANCE_BCD -or !$env:CLOUDOS_INSTANCE_MANAGER_SHA256) { throw 'Incomplete Windows instance boot inputs' }
  $signature = Get-AuthenticodeSignature -LiteralPath $env:CLOUDOS_INSTANCE_MANAGER
  if ($signature.Status -ne 'Valid' -or $signature.SignerCertificate.Subject -notmatch '(^|, )O=Microsoft Corporation(,|$)') { throw 'Expected a valid Microsoft signature on bootmgfw.efi' }
  $managerHash = & python -B (Join-Path $PSScriptRoot 'gui-native-media\package.py') stage-instance-boot --root (Join-Path $StageRoot 'rootfs') --manager $env:CLOUDOS_INSTANCE_MANAGER --cold $env:CLOUDOS_INSTANCE_BCD --sha256 $env:CLOUDOS_INSTANCE_MANAGER_SHA256
  if ($LASTEXITCODE -ne 0 -or $managerHash -isnot [string] -or $managerHash -cnotmatch '^[0-9a-f]{64}$') { throw 'Windows instance boot staging failed' }
  $factoryLink += " -X clouddesktop/cloudos/core/internal/factorynative.instanceManagerHash=$managerHash"
}
$savedWork, $savedOS, $savedArch, $savedCGO = $env:GOWORK, $env:GOOS, $env:GOARCH, $env:CGO_ENABLED
Push-Location -LiteralPath $CoreRoot
try {
  $env:GOWORK = 'off'
  $env:GOOS = "linux"
  $env:GOARCH = "amd64"
  $env:CGO_ENABLED = "0"
  foreach ($tool in @('cloudos-runtime', 'cloudos-fleet', 'cloudos-factory-native', 'cloudos-install', 'cloudos-capture', 'cloudos-expand', 'cloudos-systems', 'cloudos-linux-root', 'cloudos-linux-shutdown')) {
    & go build -trimpath -ldflags $factoryLink -o (Join-Path $libexec $tool) "./cmd/$tool"
    if ($LASTEXITCODE -ne 0) { throw "$tool Linux build failed" }
  }
  $adminTools = Join-Path $StageRoot 'rootfs\usr\local\sbin'
  New-Item -ItemType Directory -Force -Path $adminTools | Out-Null
  foreach ($adminTool in @('cloudos-lan-provision')) {
    & go build -trimpath -o (Join-Path $adminTools $adminTool) "./cmd/$adminTool"
    if ($LASTEXITCODE -ne 0) { throw "$adminTool Linux build failed" }
  }
  $env:GOOS = 'windows'
  $windowsToolDir = Join-Path $StageRoot 'rootfs\usr\local\share\cloudos\windows'
  New-Item -ItemType Directory -Force -Path $windowsToolDir | Out-Null
  & go build -trimpath -o (Join-Path $windowsToolDir 'cloudos-vhdxprep.exe') './cmd/cloudos-vhdxprep'
  if ($LASTEXITCODE -ne 0) { throw 'cloudos-vhdxprep Windows build failed' }
}
finally {
  $env:GOWORK, $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = $savedWork, $savedOS, $savedArch, $savedCGO
  Pop-Location
}

foreach ($service in @(
  "cloudos-boot-menu.service",
  "cloudos-fleet.service",
  "cloudos-gui.service",
  "cloudos-gui-session.service"
)) {
  Copy-Required (Join-Path $CloudOSRoot "systemd\$service") (Join-Path $etcSystemd $service)
}
Copy-Required (Join-Path $CloudOSRoot 'boot\native-vhdx.example.json') (Join-Path $StageRoot 'rootfs\usr\local\share\cloudos\native-vhdx.example.json')
$nativeDocs=Join-Path $StageRoot 'rootfs\usr\local\share\doc\cloudos'
function Resolve-DocSource([string]$RelativePath) {
  $docsRoot = if ($env:CLOUDOS_DOCS_DIR) { $env:CLOUDOS_DOCS_DIR } else { 'E:\CloudOS-docs' }
  foreach ($candidate in @((Join-Path $docsRoot $RelativePath), (Join-Path $RepoRoot $RelativePath))) {
    if (Test-Path -LiteralPath $candidate) { return $candidate }
  }
  return $null
}
foreach ($docTarget in @(
  @{ Rel = 'cloudos-single-ssd-pilot.md'; Target = 'single-ssd-pilot.md' },
  @{ Rel = 'cloudos-lan-guide.zh-CN.md'; Target = 'cloudos-lan-guide.zh-CN.md' },
  @{ Rel = 'cloudos/core/internal/disklayout/README.md'; Target = 'installer.md' },
  @{ Rel = 'cloudos/core/cmd/cloudos-vhdxprep/README.md'; Target = 'winpe.md' }
)) {
  $docSource = Resolve-DocSource $docTarget.Rel
  if ($docSource) {
    Copy-Required $docSource (Join-Path $nativeDocs $docTarget.Target)
  } else {
    Write-Host "Skip optional document $($docTarget.Rel); set CLOUDOS_DOCS_DIR to include it"
  }
}
& go run (Join-Path $PSScriptRoot 'stage-datamount.go') $RepoRoot (Join-Path $StageRoot 'rootfs')
if ($LASTEXITCODE -ne 0) { throw 'Failed to stage cloudos-datamount from source or CLOUDOS_WINDOWS_HELPERS' }
Copy-Required (Join-Path $ClientRoot "package.json") (Join-Path $StageRoot "rootfs\opt\tci\cloudos\admin-client\package.json")
Get-ChildItem -LiteralPath (Join-Path $ClientRoot "out") -Force | Copy-Item -Destination $clientOut -Recurse -Force

foreach ($directory in @("cache", "logs", "systems", "snapshots", "materialization")) {
  New-Item -ItemType Directory -Force -Path (Join-Path $StageRoot "rootfs\tci\$directory") | Out-Null
}

$hashes = Get-ChildItem -LiteralPath $StageRoot -Recurse -File | ForEach-Object {
  $relative = $_.FullName.Substring($StageRoot.Length + 1).Replace("\", "/")
  $hash = (Get-FileHash -LiteralPath $_.FullName -Algorithm SHA256).Hash.ToLowerInvariant()
  "$hash  $relative"
}
$hashes | Set-Content -Encoding ASCII (Join-Path $manifest "SHA256SUMS")
@{
  format = "cloudos-staging"
  architecture = "amd64"
  created_at = (Get-Date).ToUniversalTime().ToString("o")
  runtime = "go"
  iso_build_required = $true
  source = $RepoRoot
} | ConvertTo-Json | Set-Content -Encoding UTF8 (Join-Path $manifest "build.json")

if (Test-Path $ArchivePath) { Remove-Item -LiteralPath $ArchivePath -Force }
tar.exe -czf $ArchivePath -C $OutputRoot "cloudos-staging-amd64"
if ($LASTEXITCODE -ne 0) { throw "staging archive creation failed" }

$archiveHash = (Get-FileHash -LiteralPath $ArchivePath -Algorithm SHA256).Hash.ToLowerInvariant()
"$archiveHash  $(Split-Path -Leaf $ArchivePath)" | Set-Content -Encoding ASCII (Join-Path $OutputRoot "cloudos-staging-amd64.tar.gz.sha256")
Write-Output $ArchivePath
