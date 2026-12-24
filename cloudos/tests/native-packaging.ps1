$ErrorActionPreference = 'Stop'
$builder = Join-Path $PSScriptRoot '../builder'
$live = Get-Content -Raw -LiteralPath (Join-Path $builder 'build-live-iso.sh')
$stage = Get-Content -Raw -LiteralPath (Join-Path $builder 'build-cloudos-staging.ps1')
$hook = Get-Content -Raw -LiteralPath (Join-Path $builder 'config/hooks/live/0100-install-tci-files.hook.chroot')
$enable = Get-Content -Raw -LiteralPath (Join-Path $builder 'config/hooks/live/0100-enable-tci-services.hook.chroot')
foreach ($service in 'cloudos-boot-menu','cloudos-gui','cloudos-gui-session','cloudos-fleet') {
  if (!$live.Contains($service) -or !$stage.Contains("$service.service") -or !$enable.Contains("systemctl enable $service.service")) {
    throw "Missing kiosk service: $service"
  }
}
foreach ($asset in 'cloudos-runtime','package.json','out/main/index.js','out/preload/index.js','out/renderer/index.html') {
  foreach ($text in $live,$stage) {
    if (!$text.Replace('\','/').Contains($asset)) {throw "Missing runtime or GUI input: $asset"}
  }
}
if (!$hook.Contains('/usr/local/libexec/cloudos-install check-source --source-root /')) {throw 'Live builds must verify the installation source with the installer itself.'}
foreach ($text in $live,$stage,$hook) {
  if (!$text.Contains('cloudos-fleet') -or $text.Contains('enrollment_token')) {throw 'Missing fleet agent or shared enrollment credential'}
}
$fleetUnit = Get-Content -Raw -LiteralPath (Join-Path $builder '../systemd/cloudos-fleet.service')
if (!$fleetUnit.Contains('ConditionPathExists=') -or !$fleetUnit.Contains('ExecStart=/usr/local/libexec/cloudos-fleet')) {throw 'Fleet agent must be opt-in'}
foreach ($asset in 'CloudOSLayer.efi','cloudos-driverprep','cloudos-runtime.service','boot-manifest.example.json') {
  foreach ($text in $live,$stage,$hook,$enable) {if ($text.Contains($asset)) {throw "Retired or experimental component in standard build: $asset"}}
}
if (!$live.Contains('INCLUDES_DIR="$BUILD_DIR/config/includes.chroot"') -or !$live.Contains("--exclude='/includes.chroot/'") -or !$live.Contains('--delete-excluded')) {
  throw 'Live builds must create a clean payload outside the source template; cached files must not enter the image.'
}
foreach ($asset in 'etc/sudoers.d/tci-cloudos-runtime','etc/live/tools/cloudos-reboot.conf') {
  if (!(Test-Path -LiteralPath (Join-Path $builder "config/includes.chroot/$asset")) -or !$live.Contains($asset)) {throw "Missing kiosk policy: $asset"}
}
foreach ($asset in 'cloudos-datamount','cloudos-vhdxprep','cloudos-install','cloudos-factory-native','cloudos-expand','cloudos-capture','cloudos-systems','cloudos-linux-root','cloudos-linux-shutdown','cloudos-lan-provision') {
  foreach ($text in $live,$stage,$hook) { if (!$text.Contains($asset)) {throw "Missing native tool: $asset"} }
}
foreach ($text in $live,$stage) {if (!$text.Contains('cloudos-lan-guide.zh-CN.md')) {throw 'Missing LAN operator runbook'}}
foreach ($text in $live,$stage,$hook) {
  if ($text.Contains('cloudos-gui-acceptance')) {throw 'The acceptance pointer must never be installed in standard media'}
}
foreach ($text in $live,$stage) {if (!$text.Contains('native-vhdx.example.json')) {throw 'Missing unconfigured deployment example'}}
foreach ($text in $live,$stage) {if (!$text.Contains('single-ssd-pilot.md')) {throw 'Missing operator runbook'}}
if ($live.Contains('/etc/tci/native-vhdx.json') -or $stage.Contains('"native-vhdx.json"')) {throw 'Live media must not register a fictitious disk or install a shared identity'}
$accountHookPath = Join-Path $builder 'config/hooks/live/0110-provision-kiosk.hook.chroot'
if (!(Test-Path -LiteralPath $accountHookPath)) {throw 'Persistent disks cannot start the GUI without a preprovisioned kiosk account'}
$accountHook = Get-Content -Raw -LiteralPath $accountHookPath
foreach ($required in 'useradd','--uid 1000','--gid 1000','--password','/home/tci','/etc/tci','chmod 0755','getent shadow','id -G') {
  if (!$accountHook.Contains($required)) {throw "Missing persistent kiosk provisioning check: $required"}
}
if (!$accountHook.Contains('sudo -l -U tci /usr/local/libexec/cloudos-runtime maintenance "pool-$verb"') -or
    !$accountHook.Contains('in inventory list devices files preview add')) {
  throw 'The Live root must verify kiosk authorization for the standalone USB import workflow.'
}
if (!$live.Contains('chmod 0755 "$BUILD_DIR"/config/hooks/live/*.hook.chroot')) {throw 'All packaged Live hooks must be executable'}
$bootAppend = [regex]::Match($live, '(?m)^\s*--bootappend-live\s+"(?<arguments>[^"\r\n]+)"\s*$')
if (!$bootAppend.Success) {throw 'Missing the default live-build kernel parameters'}
$arguments = $bootAppend.Groups['arguments'].Value -split '\s+'
foreach ($required in 'username=tci','live-config.noroot','live-config.nottyautologin') {
  if ($arguments -cnotcontains $required) {throw "Missing kiosk console protection in default boot options: $required"}
}
Write-Output 'Native desktop packaging contract passed.'
