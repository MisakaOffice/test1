$ErrorActionPreference = "Stop"

$CloudOSRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..\cloudos")).Path
$RepoRoot = (Resolve-Path (Join-Path $CloudOSRoot "..")).Path
$GuestoolRoot = Join-Path $RepoRoot "guestool"
$AdminRoot = Join-Path $RepoRoot "admin-client"
$OutputRoot = Join-Path $CloudOSRoot "output"
$StageRoot = Join-Path $OutputRoot "cloudos-staging-amd64"
$ArchivePath = Join-Path $OutputRoot "cloudos-staging-amd64.tar.gz"

function Copy-Required([string]$Source, [string]$Destination) {
  if (-not (Test-Path -LiteralPath $Source)) { throw "Required artifact missing: $Source" }
  $parent = Split-Path -Parent $Destination
  New-Item -ItemType Directory -Force -Path $parent | Out-Null
  Copy-Item -LiteralPath $Source -Destination $Destination -Force
}

if (-not (Test-Path (Join-Path $AdminRoot "out\main\index.js"))) {
  throw "admin-client build output is missing. Run npm run build in admin-client first."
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
$adminOut = Join-Path $StageRoot "rootfs\opt\tci\cloudos\admin-client\out"
$manifest = Join-Path $StageRoot "manifest"
New-Item -ItemType Directory -Force -Path $libexec, $etcSystemd, $etcTci, $adminOut, $manifest | Out-Null

Push-Location $GuestoolRoot
try {
  $env:GOOS = "linux"
  $env:GOARCH = "amd64"
  $env:CGO_ENABLED = "0"
  & go build -o (Join-Path $libexec "cloudos-agent") ./cmd/guestool-linux
  if ($LASTEXITCODE -ne 0) { throw "cloudos-agent Linux build failed" }
  & go build -trimpath -o (Join-Path $libexec "cloudos-runtime") ./cmd/cloudos-runtime
  if ($LASTEXITCODE -ne 0) { throw "cloudos-runtime Linux build failed" }
  & go build -trimpath -o (Join-Path $libexec 'cloudos-factory-native') ./cmd/cloudos-factory-native
  if ($LASTEXITCODE -ne 0) { throw 'cloudos-factory-native Linux build failed' }
  & go build -trimpath -o (Join-Path $libexec 'cloudos-install') ./cmd/cloudos-install
  if ($LASTEXITCODE -ne 0) { throw 'cloudos-install Linux build failed' }
  foreach ($tool in @('cloudos-capture', 'cloudos-expand', 'cloudos-systems')) {
    & go build -trimpath -o (Join-Path $libexec $tool) "./cmd/$tool"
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
  foreach ($nativeTool in 'cloudos-vhdxprep','cloudos-datamount') {
    & go build -trimpath -o (Join-Path $windowsToolDir "$nativeTool.exe") "./cmd/$nativeTool"
    if ($LASTEXITCODE -ne 0) { throw "$nativeTool Windows build failed" }
  }
}
finally {
  Remove-Item Env:GOOS,Env:GOARCH,Env:CGO_ENABLED -ErrorAction SilentlyContinue
  Pop-Location
}

foreach ($service in @(
  "cloudos-agent.service",
  "cloudos-boot-menu.service",
  "cloudos-gui.service",
  "cloudos-gui-session.service"
)) {
  Copy-Required (Join-Path $CloudOSRoot "systemd\$service") (Join-Path $etcSystemd $service)
}
Copy-Required (Join-Path $CloudOSRoot "agent\cloudos-agent.example.json") (Join-Path $etcTci "cloudos-agent.json")
Copy-Required (Join-Path $CloudOSRoot 'boot\native-vhdx.example.json') (Join-Path $StageRoot 'rootfs\usr\local\share\cloudos\native-vhdx.example.json')
$nativeDocs=Join-Path $StageRoot 'rootfs\usr\local\share\doc\cloudos'
Copy-Required (Join-Path $RepoRoot 'docs\cloudos-single-ssd-pilot.md') (Join-Path $nativeDocs 'single-ssd-pilot.md')
Copy-Required (Join-Path $RepoRoot 'docs\cloudos-lan-guide.zh-CN.md') (Join-Path $nativeDocs 'cloudos-lan-guide.zh-CN.md')
Copy-Required (Join-Path $GuestoolRoot 'internal\disklayout\README.md') (Join-Path $nativeDocs 'installer.md')
Copy-Required (Join-Path $GuestoolRoot 'cmd\cloudos-vhdxprep\README.md') (Join-Path $nativeDocs 'winpe.md')
Copy-Required (Join-Path $GuestoolRoot 'cmd\cloudos-datamount\README.md') (Join-Path $nativeDocs 'datamount.md')
Copy-Required (Join-Path $AdminRoot "package.json") (Join-Path $StageRoot "rootfs\opt\tci\cloudos\admin-client\package.json")
Get-ChildItem -LiteralPath (Join-Path $AdminRoot "out") -Force | Copy-Item -Destination $adminOut -Recurse -Force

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
  source = "D:\CloudDesktop"
} | ConvertTo-Json | Set-Content -Encoding UTF8 (Join-Path $manifest "build.json")

if (Test-Path $ArchivePath) { Remove-Item -LiteralPath $ArchivePath -Force }
tar.exe -czf $ArchivePath -C $OutputRoot "cloudos-staging-amd64"
if ($LASTEXITCODE -ne 0) { throw "staging archive creation failed" }

$archiveHash = (Get-FileHash -LiteralPath $ArchivePath -Algorithm SHA256).Hash.ToLowerInvariant()
"$archiveHash  $(Split-Path -Leaf $ArchivePath)" | Set-Content -Encoding ASCII (Join-Path $OutputRoot "cloudos-staging-amd64.tar.gz.sha256")
Write-Output $ArchivePath
