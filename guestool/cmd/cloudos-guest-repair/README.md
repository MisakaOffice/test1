# CloudOS guest repair service

`cloudos-guest-repair.exe` is a Windows x64 Service Control Manager executable (SCM name `CloudOSGuestRepair`, LocalSystem, automatic start, no arguments, pure `syscall`). It completes the CloudOS "unclean shutdown" auto-repair handshake described in `superpowers/plans/2026-12-06-cloudos-auto-repair.md` (kept in the external docs directory, `E:\CloudOS-docs` on this workstation): CloudOS writes a UEFI repair intent plus `BootNext=Windows`, Windows mounts P4 (WINCACHE) and replays its NTFS journal, and this service hands control back to CloudOS.

## Behaviour on every boot

1. Reports `START_PENDING` → `RUNNING`; enables `SeSystemEnvironmentPrivilege` and `SeShutdownPrivilege`.
2. Idempotent hardening (failures are logged, not fatal): sets `HKLM\SYSTEM\CurrentControlSet\Control\Session Manager\Power\HiberbootEnabled = 0` and runs `%SystemRoot%\System32\powercfg.exe /h off` (hidden window, 30 s timeout).
3. Reads the UEFI variable `CloudOSBootIntent` in vendor GUID `{7c1f5a2e-3d8b-4e61-9f0a-5b2c8d4e1a37}`.
   - `ERROR_ENVVAR_NOT_FOUND` (203): logs "no repair intent" and stops normally.
   - Any other read error: logs it and stops with an error exit code.
4. The content must be ASCII `repair:<id>\n` where `<id>` matches `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$` (`guestrepair.ParseIntent`). Anything else is logged and left untouched; the service stops.
5. On a valid intent it waits 15 s (honouring SCM stop), deletes the variable with `SetFirmwareEnvironmentVariableW(name, guid, NULL, 0)` and re-reads it to confirm error 203. If deletion fails or the variable is still present it logs the problem and **does not reboot** (avoids a reboot loop).
6. After a confirmed deletion it calls `InitiateSystemShutdownExW(NULL, "CloudOS 自动修复完成，正在重启", 5, TRUE, TRUE, 0x80020004)` (planned OS reconfiguration) and stops.

Events go to the Application log under source `CloudOSGuestRepair`. The source is not pre-registered, so Event Viewer prefixes messages with a "description not found" note; the text is still complete.

## Build

From `guestool` in PowerShell. The repair service does not require the management agent, a server, or the personal-disk service:

```powershell
$env:GOOS='windows'; $env:GOARCH='amd64'; $env:CGO_ENABLED='0'
go build -trimpath -o ..\.tmp\guest-repair\cloudos-guest-repair.exe .\cmd\cloudos-guest-repair
Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED
go vet .\internal\guestrepair\ .\cmd\cloudos-guest-repair\
go test .\internal\guestrepair\
```

`go test .\cmd\cloudos-guest-repair\` runs `TestProbeIntent`, which calls `guestrepair.ProbeIntent()` to read (never write) the intent variable; it skips unless the test process is elevated. No test path reboots the machine or changes power settings.

## Install (inside the Windows baseline, elevated 64-bit PowerShell)

```powershell
.\install.ps1                      # uses cloudos-guest-repair.exe beside the script
.\install.ps1 -Source D:\cloudos-guest-repair.exe
.\install.ps1 -StartNow            # also starts the service immediately (testing only)
```

The script copies the executable to `%SystemRoot%\System32\CloudOS\cloudos-guest-repair.exe` (new directory SDDL `O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)`, file SDDL `O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)`), replaces any existing `CloudOSGuestRepair` service, registers it with `New-Service` as automatic LocalSystem, disables SCM failure actions (`sc.exe failure ... reset= 0 actions= none`), runs `powercfg /h off`, sets `HiberbootEnabled=0`, and prints `sc.exe qc`, the SHA256 hash and the resulting ACLs. Without `-StartNow` it does not start the service; it runs at the next boot.

Existing directories are not repermissioned. Before provisioning `CloudOSDataMount` on an upgraded image, verify the shared directory permits only SYSTEM and Administrators, as described in `datamount.md`. Older repair installations may include Authenticated Users, which the personal-disk service rejects.

Deployment order and acceptance (VMX ISO attach, image-update mode, `vmrun reset hard` scenario) are in the plan document.
