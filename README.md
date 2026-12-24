# CloudOS

CloudOS boots and maintains local Windows and Linux systems without a management server or management agent. [Cluster and Guestool](cluster/README.md) are separately installed management products, not part of the boot environment.

## Modules

- [Cluster](cluster/README.md): standalone or centralized management server, SQLite, CLI and native Windows/Linux desktop. See [release packaging](packaging/README.md).
- `cluster/desktop/` and `guestool/desktop/`: native MyGo applications using `desktop-ui/` and Go 1.27.3. Neither depends on the CloudOS kiosk or Electron.

- [CloudOS](cloudos/README.md): Debian Live media, installed kiosk, firmware, systemd services and external QA. Its [Go core](cloudos/core/README.md) owns installation, native boot, images, storage, recovery, LAN transfer, WinPE preparation and Linux boot/shutdown helpers.
- `cloudos-client/`: Electron + Vue 3 local boot selector and maintenance UI. The installed path remains `/opt/tci/cloudos/admin-client` for compatibility.
- [Guestool](guestool/README.md): two standalone Windows services (`CloudOSGuestRepair` and `CloudOSDataMount`) and a separate, optional Windows/Linux management agent. The services retain their SCM names, protocols and installation paths. `guestool-sim` is for isolated development only.
- `shared/` (`clouddesktop/shared`): read-only VHDX metadata parsing, cache paths, handoff protocols and the isolated `fleet` wire types.

## Independent builds

From the repository root, use Go 1.26 with workspace resolution disabled. Keep `shared/` alongside `cloudos/core/` or `guestool/` in the original repository layout. Both modules use local `replace` directives only for `clouddesktop/shared`, never for each other. These checks compile commands for the host, not release media.

```powershell
$env:GOWORK = 'off'
go -C cloudos/core build ./cmd/...
go -C guestool build ./cmd/...
```

For CloudOS, run `npm ci` and `npm run build` in `cloudos-client/`. Follow the [media build guide](cloudos/builder/README.md) for Debian Live or Windows staging, and the [installed GUI guide](cloudos/builder/gui-native-media/README.md) for P3 bundles. Live and staging include `cloudos-datamount.exe` and `datamount.md` by default. Build them from Guestool source or point `CLOUDOS_WINDOWS_HELPERS` at a trusted prebuilt directory containing both files and `SHA256SUMS`. Never bundle the management agent, credentials or a renamed `cloudos-agent` in CloudOS.

To package both Windows services separately, run `go -C guestool run ./cmd/build-windows-helpers -out <new-directory>` with a fresh output path. This does not install either service. The included `install.ps1` is for repair only.

Detailed documents are kept outside the repository (on this workstation in `E:\CloudOS-docs`). See 产品边界、调用链与发布检查 (`cloudos-client-boundaries.zh-CN.md`) for compatibility contracts and release checks.

## Local Tool Notes

On this workstation, PowerShell may not resolve Git or npm through PATH. Use these commands when needed:

```powershell
$env:Path='C:\Program Files\Git\cmd;C:\Program Files\nodejs;'+$env:Path
& 'C:\Program Files\Git\cmd\git.exe' --version
& 'C:\Program Files\nodejs\npm.cmd' --version
```
