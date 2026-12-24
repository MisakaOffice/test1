param(
  [string]$BinaryPath = "$env:ProgramFiles\CloudOS\guestool\guestool-windows.exe",
  [ValidatePattern('^[A-Za-z0-9_.-]+$')]
  [string]$ServiceName = "TCIGuestool",
  [string]$ConfigPath
)

$ErrorActionPreference = 'Stop'
if (Get-Service -Name $ServiceName -ErrorAction SilentlyContinue) {
  throw "Service already registered: $ServiceName. Existing configuration was not changed."
}
if (-not $ConfigPath) {
  $ConfigPath = Join-Path $env:ProgramData 'TCI\Guestool\agent.json'
  if (-not (Test-Path -LiteralPath $ConfigPath)) {
    $directory = Split-Path -Parent $ConfigPath
    $parent = Split-Path -Parent $directory
    foreach ($path in $parent, $directory) {
      if (-not (Test-Path -LiteralPath $path)) {
        New-Item -Path $path -ItemType Directory | Out-Null
      }
      $item = Get-Item -LiteralPath $path -Force
      if (-not $item.PSIsContainer -or $item.Attributes.HasFlag([IO.FileAttributes]::ReparsePoint)) {
        throw "Invalid configuration directory: $path"
      }
      $owner = (Get-Acl -LiteralPath $path).GetOwner([Security.Principal.SecurityIdentifier]).Value
      if ($owner -notin 'S-1-5-18', 'S-1-5-32-544', ([Security.Principal.WindowsIdentity]::GetCurrent().User.Value)) {
        throw "Untrusted configuration directory owner: $path"
      }
    }
    $acl = New-Object System.Security.AccessControl.DirectorySecurity
    $acl.SetSecurityDescriptorSddlForm('D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)')
    Set-Acl -LiteralPath $directory -AclObject $acl
    $initial = [Text.Encoding]::UTF8.GetBytes('{"auto_join":true,"allow_power":false}')
    $stream = [IO.File]::Open($ConfigPath, [IO.FileMode]::CreateNew)
    try { $stream.Write($initial, 0, $initial.Length) } finally { $stream.Dispose() }
    Write-Host 'Guestool will discover the manager. Approve this device in the management console.'
  }
}
foreach ($file in $BinaryPath, $ConfigPath) {
  if (-not (Test-Path -LiteralPath $file -PathType Leaf)) {
    throw "Missing Guestool file: $file"
  }
}
$BinaryPath = (Get-Item -LiteralPath $BinaryPath).FullName
$ConfigPath = (Get-Item -LiteralPath $ConfigPath).FullName
$command = '"{0}" -service "{1}" -config "{2}"' -f $BinaryPath, $ServiceName, $ConfigPath
New-Service -Name $ServiceName -BinaryPathName $command -DisplayName "TCI Guestool" -StartupType Automatic
Start-Service -Name $ServiceName
