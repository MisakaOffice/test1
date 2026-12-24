$ErrorActionPreference = "Stop"

$root = Resolve-Path (Join-Path $PSScriptRoot "..\..")

function Read-Text($relativePath) {
  Get-Content -Encoding UTF8 -Raw (Join-Path $root $relativePath)
}

function Assert-Contains($text, $needle, $message) {
  if (-not $text.Contains($needle)) { throw $message }
}

function Assert-NotContains($text, $needle, $message) {
  if ($text.Contains($needle)) { throw $message }
}

function Assert-PathExists($relativePath) {
  if (-not (Test-Path (Join-Path $root $relativePath))) { throw "Expected $relativePath to exist" }
}

$builder = Read-Text "cloudos\builder\build-live-iso.sh"
$staging = Read-Text "cloudos\builder\build-cloudos-staging.ps1"
function Assert-OfflinePayload([string]$content, [string]$source) {
  if ($content -match 'guestool|cloudos-agent|terminal[_-]?token|agent_mode|server_url') {
    throw "Managed agent, service or credential in CloudOS release: $source"
  }
}

foreach ($entry in 'usr/local/bin/guestool-linux', 'usr/local/share/cloudos/windows/guestool-windows.exe',
    'usr/local/bin/guestool-sim', 'usr/local/libexec/cloudos-agent', 'etc/tci/cloudos-agent.json',
    'systemctl enable cloudos-agent.service', 'etc/systemd/system/multi-user.target.wants/guestool-linux.service',
    '{"terminal_token":"fixture"}') {
  try { Assert-OfflinePayload $entry 'negative fixture' }
  catch { continue }
  throw "Forbidden release entry was accepted: $entry"
}

$releaseFiles = Get-ChildItem -File -Recurse -Path (Join-Path $root 'cloudos\builder\config'), (Join-Path $root 'cloudos\systemd'), (Join-Path $root 'cloudos\boot\native-vhdx.example.json')
foreach ($file in $releaseFiles) {
  Assert-OfflinePayload $file.Name $file.FullName
  Assert-OfflinePayload (Get-Content -LiteralPath $file.FullName -Raw) $file.FullName
}
foreach ($script in $builder, $staging) {
  Assert-OfflinePayload $script 'Live/staging builder'
  Assert-Contains $script 'CLOUDOS_WINDOWS_HELPERS' 'Support an independent prebuilt Windows helper bundle'
  Assert-NotContains $script 'cloudos-guest-repair' 'Repair is distributed separately from the Live payload'
  Assert-NotContains $script 'guestool-windows' 'Do not build the management agent into Live media'
  Assert-Contains ($script.Replace('\','/')) 'opt/tci/cloudos/admin-client' 'Keep the installed GUI path'
}
Assert-Contains $builder 'CLIENT_DIR="$CLOUDOS_ROOT/../cloudos-client"' 'Live must use cloudos-client'
Assert-Contains $staging '$ClientRoot = Join-Path $RepoRoot "cloudos-client"' 'Staging must use cloudos-client'
Assert-Contains $builder 'GOWORK=off' 'Build Live outside any parent Go workspace'
Assert-Contains $staging "`$env:GOWORK = 'off'" 'Build staging outside any parent Go workspace'
Assert-Contains $builder 'CORE_DIR="$CLOUDOS_ROOT/core"' 'Live must build from cloudos/core'
Assert-Contains $staging '$CoreRoot = Join-Path $CloudOSRoot "core"' 'Staging must build from cloudos/core'
Assert-Contains $builder 'install -d -m 0755 "$INCLUDES_DIR/etc/tci"' 'Provision the empty configuration directory without an agent'

$module = Read-Text 'cloudos\core\go.mod'
if ($module -notmatch '(?m)^module clouddesktop/cloudos/core\s*$' -or $module -match 'guestool') {
  throw 'CloudOS must be an independent Go module'
}
foreach ($file in Get-ChildItem (Join-Path $root 'cloudos\core\internal\disklayout') -Filter '*.go' -File | Where-Object Name -NotLike '*_test.go') {
  Assert-NotContains (Get-Content -LiteralPath $file.FullName -Raw) 'usr/local/libexec/cloudos-agent' 'Installer must accept agent-free media'
}
$runtime = Read-Text "cloudos\core\cmd\cloudos-runtime\main.go"
$waitX = Read-Text "cloudos\core\cmd\cloudos-runtime\wait_x.go"
$runtimeCore = Read-Text "cloudos\core\internal\runtime\cloudos.go"
$commands = Read-Text "cloudos\core\internal\runtime\commands.go"
$bootService = Read-Text "cloudos\systemd\cloudos-boot-menu.service"
$guiService = Read-Text "cloudos\systemd\cloudos-gui.service"
$guiPackages = (Read-Text "cloudos\builder\config\package-lists\tci-cloudos.list.chroot") -split '\r?\n'
$imageHook = Read-Text "cloudos\builder\config\hooks\live\0100-install-tci-files.hook.chroot"
$sessionUnit = Read-Text "cloudos\systemd\cloudos-gui-session.service"

$paths = @(
  "cloudos\core\internal\runtime\native_boot.go",
  "cloudos\core\cmd\cloudos-install\main.go",
  "guestool\cmd\cloudos-guest-repair\main_windows_amd64.go",
  "guestool\cmd\cloudos-guest-repair\install.ps1",
  "cloudos\manuals\single-ssd-pilot.md",
  "cloudos\manuals\cloudos-lan-guide.zh-CN.md",
  "cloudos\manuals\installer.md",
  "cloudos\manuals\winpe.md",
  "cloudos\systemd\cloudos-boot-menu.service",
  "cloudos\systemd\cloudos-gui.service"
)
foreach ($path in $paths) {
  Assert-PathExists $path
}
foreach ($text in $builder, $staging) {
  Assert-Contains $text 'installer.md' 'Builder must stage the installer manual'
  Assert-Contains $text 'winpe.md' 'Builder must stage the WinPE manual'
}

foreach ($component in 'cmd/cloudos-guest-repair','cmd/cloudos-datamount','internal/guestrepair','internal/datamount') {
  Assert-PathExists "guestool/$component"
  if (Get-ChildItem -LiteralPath (Join-Path $root "cloudos/core/$component") -Filter '*.go' -ErrorAction SilentlyContinue) {
    throw "Windows helper still owned by core: $component"
  }
}
$repairInstaller = Read-Text 'guestool\cmd\cloudos-guest-repair\install.ps1'
Assert-Contains $repairInstaller '$directorySddl = ''O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)''' 'Repair installation must create a directory compatible with the protected DataMount configuration'
Assert-Contains $repairInstaller '$fileSddl = ''O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)''' 'Use the same protected principals for the helper executable'
foreach ($script in $builder, $staging) {
  Assert-Contains $script 'stage-datamount.go' 'Use the verified Windows personal-disk helper staging path'
}
$savedWork, $savedOS, $savedArch, $savedCGO = $env:GOWORK, $env:GOOS, $env:GOARCH, $env:CGO_ENABLED
try {
  $env:GOWORK = 'off'; $env:GOOS = 'windows'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'
  $entryPoints = @{'cloudos-guest-repair'='guestrepair'; 'cloudos-datamount'='datamount'; 'guestool-windows'='agent'}
  foreach ($entryPoint in $entryPoints.Keys) {
    $deps = go -C (Join-Path $root 'guestool') list -deps "./cmd/$entryPoint"
    $expected = 'clouddesktop/guestool/internal/' + $entryPoints[$entryPoint]
    if ($LASTEXITCODE -or $expected -notin $deps -or ($deps -match '^clouddesktop/cloudos/')) { throw "Invalid helper dependencies: $entryPoint" }
    foreach ($other in $entryPoints.Values) {
      if ($other -ne $entryPoints[$entryPoint] -and "clouddesktop/guestool/internal/$other" -in $deps) { throw "$entryPoint must not link $other" }
    }
  }
} finally {
  $env:GOWORK, $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = $savedWork, $savedOS, $savedArch, $savedCGO
}

foreach ($command in @("discover", "diagnostics", "download-image", "import-system", "list-import-media", "browse-import-media", "import-media-image", "list-systems", "boot-select", "materialize", "inspect-qcow2", "convert-qcow2-to-vhdx", "create-child", "verify-child", "restore-child")) {
  Assert-Contains $runtime ('"' + $command + '"') "Go runtime must expose $command"
}
foreach ($function in @("DownloadImage", "ImportQCOW2System", "ListSystems", "BootMenu", "MaterializeQCOW2")) {
  Assert-Contains $runtimeCore "func $function" "Go runtime must implement $function"
}
Assert-Contains $commands "exec.CommandContext" "system tools must be invoked from Go"
Assert-NotContains $commands "sh -c" "runtime must not invoke a shell"
Assert-NotContains $commands "bash -c" "runtime must not invoke bash"
Assert-Contains $runtime '"/opt/tci/cloudos/admin-client"' 'Runtime must launch the installed GUI'
Assert-Contains $guiService 'ConditionPathExists=/opt/tci/cloudos/admin-client/package.json' 'Check the installed GUI package'
Assert-Contains $guiService 'Environment=CLOUDOS_UI_MODE=boot-selector' 'Keep boot-selector mode'
Assert-Contains $bootService "ExecStart=/usr/local/libexec/cloudos-runtime boot-select" "boot menu must start Go runtime"
Assert-Contains $guiService "ExecStart=/usr/local/libexec/cloudos-runtime gui" "GUI service must start Go runtime"
Assert-Contains $builder 'go -C "$CORE_DIR" build' 'ISO builder must compile Go binaries from core'
Assert-Contains $builder 'install -d -m 0755 "$INCLUDES_DIR/usr/bin"' "Clean builds must create the bundled Electron launcher directory"
foreach ($package in @("busybox", "libnss3", "libasound2", "x11-xserver-utils")) {
  if ($package -notin $guiPackages) { throw "Missing kiosk runtime package in the ISO: $package" }
}
Assert-Contains $imageHook "ELECTRON_RUN_AS_NODE=1 /usr/bin/electron" "The image build must run the bundled Electron loader inside the live root"
foreach ($setting in @("User=tci", "PAMName=login", "TTYPath=/dev/tty2", "StandardInput=tty-force")) {
  Assert-Contains $sessionUnit $setting "Xorg needs a logind-managed local VT for keyboard and pointer input: $setting"
}
$startLine = ($sessionUnit -split '\r?\n') | Where-Object { $_ -like 'ExecStart=*' }
Assert-Contains $startLine "-s 0" "The fullscreen menu must not blank when idle"
Assert-Contains $startLine "-dpms" "The fullscreen menu must not power off the display when idle"
Assert-Contains $sessionUnit 'ExecStartPre=+/usr/bin/timeout 10s /usr/bin/busybox chvt 2' 'Activate the fixed VT before unprivileged Xorg takes DRM'
if ($startLine -like 'ExecStart=+*') { throw 'Xorg must still run as the kiosk user' }
Assert-Contains $guiService 'ExecStartPre=/usr/local/libexec/cloudos-runtime wait-x' 'Electron must wait for the Go X11 readiness check'
Assert-Contains $waitX 'exec.CommandContext(probeCtx, "/usr/bin/xset", "q")' 'The kiosk user must authenticate to the actual X server using a fixed probe'
Assert-Contains $guiService 'XAUTHORITY=/home/tci/.Xauthority' 'The readiness probe and Electron must share the X authority'
if ($guiService -match '(?m)^Exec(?:Start|StartPre)=\+') {
  throw 'Neither the X11 readiness check nor Electron may run as root'
}
$grubTheme = "cloudos\builder\config\bootloaders\grub-pc\theme.cfg"
Assert-PathExists $grubTheme
if ((Read-Text $grubTheme) -notmatch '(?m)^set timeout=[1-9][0-9]*\s*$') {
  throw "UEFI live boot must select CloudOS automatically after a visible countdown"
}

$ejectPolicy = "cloudos\builder\config\includes.chroot\etc\live\tools\cloudos-reboot.conf"
Assert-PathExists $ejectPolicy
Assert-Contains (Read-Text $ejectPolicy) "LIVE_MEDIUM_EJECT_VERBOSE=false" "A verified BootNext reboot must not wait for an invisible Enter prompt"

Write-Host "cloudos Go runtime contract checks passed"
