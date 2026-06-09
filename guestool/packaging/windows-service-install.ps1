param(
  [string]$BinaryPath = "C:\Program Files\TCI\guestool-windows.exe",
  [string]$ServiceName = "TCIGuestool"
)

New-Service -Name $ServiceName -BinaryPathName $BinaryPath -DisplayName "TCI Guestool" -StartupType Automatic
Start-Service -Name $ServiceName
