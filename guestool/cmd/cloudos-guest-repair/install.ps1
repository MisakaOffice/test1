#Requires -RunAsAdministrator
[CmdletBinding()]
param(
  [string]$Source = (Join-Path $PSScriptRoot 'cloudos-guest-repair.exe'),
  [switch]$StartNow
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$serviceName = 'CloudOSGuestRepair'
$displayName = 'CloudOS Guest Repair'
$description = 'Replays the CloudOS WINCACHE NTFS journal by booting Windows once, clears the CloudOS firmware repair intent and reboots into CloudOS. Also keeps hibernation and Fast Startup disabled.'
$directory = Join-Path $env:SystemRoot 'System32\CloudOS'
$exe = Join-Path $directory 'cloudos-guest-repair.exe'
$directorySddl = 'O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)'
$fileSddl = 'O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)'

if (-not (Test-Path -LiteralPath $Source -PathType Leaf)) {
  throw "Source executable not found: $Source"
}
$Source = (Resolve-Path -LiteralPath $Source).Path

function Set-Sddl([string]$Path, [string]$Sddl) {
  $acl = Get-Acl -LiteralPath $Path
  $acl.SetSecurityDescriptorSddlForm($Sddl)
  Set-Acl -LiteralPath $Path -AclObject $acl
}

function Wait-ServiceGone([string]$Name, [int]$TimeoutSeconds = 60) {
  $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
  while (Get-Service -Name $Name -ErrorAction SilentlyContinue) {
    if ((Get-Date) -gt $deadline) {
      throw "Service $Name still exists after $TimeoutSeconds seconds (marked for deletion?). Reboot and rerun."
    }
    Start-Sleep -Milliseconds 500
  }
}

$existing = Get-Service -Name $serviceName -ErrorAction SilentlyContinue
if ($existing) {
  Write-Host "Removing existing service $serviceName"
  if ($existing.Status -ne 'Stopped') {
    Stop-Service -Name $serviceName -Force -ErrorAction SilentlyContinue
    $existing.WaitForStatus('Stopped', [TimeSpan]::FromSeconds(30))
  }
  & "$env:SystemRoot\System32\sc.exe" delete $serviceName | Out-Null
  Wait-ServiceGone -Name $serviceName
}

if (-not (Test-Path -LiteralPath $directory -PathType Container)) {
  New-Item -ItemType Directory -Path $directory | Out-Null
  Set-Sddl -Path $directory -Sddl $directorySddl
}

Copy-Item -LiteralPath $Source -Destination $exe -Force
Set-Sddl -Path $exe -Sddl $fileSddl

Write-Host "Disabling hibernation and Fast Startup"
& "$env:SystemRoot\System32\powercfg.exe" /h off
$powerKey = 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Power'
New-ItemProperty -Path $powerKey -Name HiberbootEnabled -PropertyType DWord -Value 0 -Force | Out-Null

Write-Host "Registering service $serviceName"
New-Service -Name $serviceName -BinaryPathName "`"$exe`"" -StartupType Automatic -DisplayName $displayName -Description $description | Out-Null
& "$env:SystemRoot\System32\sc.exe" failure $serviceName reset= 0 actions= none | Out-Null

& "$env:SystemRoot\System32\sc.exe" qc $serviceName
Get-FileHash -LiteralPath $exe -Algorithm SHA256 | Format-List Path, Hash
Get-Acl -LiteralPath $directory, $exe | Format-List Path, Sddl

if ($StartNow) {
  Write-Host "Starting $serviceName now (test mode)"
  Start-Service -Name $serviceName
  Get-Service -Name $serviceName
} else {
  Write-Host "Service installed; it runs automatically at the next Windows boot."
}
