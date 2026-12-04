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

$runtime = Read-Text "guestool\cmd\cloudos-runtime\main.go"
$waitX = Read-Text "guestool\cmd\cloudos-runtime\wait_x.go"
$runtimeCore = Read-Text "guestool\internal\runtime\cloudos.go"
$commands = Read-Text "guestool\internal\runtime\commands.go"
$agent = Read-Text "guestool\internal\agent\service.go"
$linuxMain = Read-Text "guestool\cmd\guestool-linux\main.go"
$builder = Read-Text "cloudos\builder\build-live-iso.sh"
$agentService = Read-Text "cloudos\systemd\cloudos-agent.service"
$bootService = Read-Text "cloudos\systemd\cloudos-boot-menu.service"
$guiService = Read-Text "cloudos\systemd\cloudos-gui.service"
$guiPackages = (Read-Text "cloudos\builder\config\package-lists\tci-cloudos.list.chroot") -split '\r?\n'
$imageHook = Read-Text "cloudos\builder\config\hooks\live\0100-install-tci-files.hook.chroot"
$sessionUnit = Read-Text "cloudos\systemd\cloudos-gui-session.service"

$paths = @(
  "guestool\cmd\cloudos-runtime\main.go",
  "guestool\internal\runtime\cloudos.go",
  "guestool\internal\runtime\commands.go",
  "guestool\internal\runtime\native_boot.go",
  "guestool\internal\agent\service.go",
  "guestool\cmd\guestool-linux\main.go",
  "guestool\cmd\guestool-windows\main.go",
  "guestool\cmd\cloudos-install\main.go",
  "cloudos\systemd\cloudos-agent.service",
  "cloudos\systemd\cloudos-boot-menu.service",
  "cloudos\systemd\cloudos-gui.service"
)
foreach ($path in $paths) {
  Assert-PathExists $path
}

foreach ($command in @("discover", "diagnostics", "download-image", "import-system", "list-import-media", "browse-import-media", "import-media-image", "list-systems", "boot-select", "materialize", "inspect-qcow2", "convert-qcow2-to-vhdx", "create-child", "verify-child", "restore-child")) {
  Assert-Contains $runtime ('"' + $command + '"') "Go runtime must expose $command"
}
foreach ($function in @("DownloadImage", "ImportQCOW2System", "ListSystems", "BootMenu", "MaterializeQCOW2")) {
  Assert-Contains $runtimeCore "func $function" "Go runtime must implement $function"
}
foreach ($function in @("Run", "LoadConfig", "executeRuntimeOperation")) {
  Assert-Contains $agent $function "Go agent must implement $function"
}

Assert-Contains $commands "exec.CommandContext" "system tools must be invoked from Go"
Assert-NotContains $commands "sh -c" "runtime must not invoke a shell"
Assert-NotContains $commands "bash -c" "runtime must not invoke bash"
Assert-Contains $linuxMain "agent.RunFromConfig" "Linux agent must start the Go service"
Assert-Contains $agentService "ExecStart=/usr/local/libexec/cloudos-agent" "agent service must start Go binary"
Assert-Contains $bootService "ExecStart=/usr/local/libexec/cloudos-runtime boot-select" "boot menu must start Go runtime"
Assert-Contains $guiService "ExecStart=/usr/local/libexec/cloudos-runtime gui" "GUI service must start Go runtime"
Assert-Contains $builder "go build" "ISO builder must compile Go binaries"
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
