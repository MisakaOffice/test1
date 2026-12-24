# CloudOS amd64 packaging

From the repository root (PowerShell or a shell with `python` on PATH):

```text
python -B packaging/test_build.py -v
python -B packaging/build.py --version 1.1.0
```

Use Python 3.12 (standard library), Go with the `go1.27.3` toolchain and NSIS 3.
Set `MAKENSIS` to the compiler's full path, put it on PATH, or use the existing
Windows electron-builder NSIS 3.0.4.1 cache. Go may fetch pinned modules and the
toolchain. `--target linux` skips NSIS; `--target windows` skips Debian packages.
No WSL, root, service manager, or installer execution is required to build or test.

Outputs go to `.tmp/cluster-dist/` with `SHA256SUMS` (or `SHA256SUMS.linux` /
`SHA256SUMS.windows` for a partial build). Rebuild the same version from unchanged
sources with the same Go, NSIS, Python and zlib versions and compare manifests.
Use the manifest from that invocation, not a glob over older releases. The build
uses isolated module files, disables VCS metadata and CGO, trims paths and omits
source timestamps. Both nested desktop modules build with `-tags mygo_nowebview`
on Windows and Linux for native UI without a browser runtime. Binaries are unsigned;
authenticate the manifest before distribution.

## Cluster Desktop iPXE

For automatic onboarding use matching 1.4 or later management, installer and
agent builds. See `automatic-enrollment.md` in the external docs directory (`E:\CloudOS-docs` on this workstation).

The normal build fetches the [Debian trixie iPXE package](https://packages.debian.org/trixie/all/ipxe/download)
`ipxe_1.21.1+git20250501.dad20602+dfsg-1_all.deb` and its three corresponding
[source files](https://deb.debian.org/debian/pool/main/i/ipxe/) into `.tmp/ipxe/`.
`python -B packaging/ipxe.py` populates or checks only this cache and prints the two
boot hashes without building a release. Copy the four verified inputs into that
directory to use iPXE offline. Downloads and cache hits must match the fixed SHA256
values in `packaging/ipxe.py`; if one fails, remove just that cached file and retry.
The real-input test uses this cache when present. No binaries belong in Git.

| Installed file | Debian input under `/usr/lib/ipxe/` | SHA256 |
| --- | --- | --- |
| `ipxe.efi` | `ipxe-amd64.efi` (UEFI x86-64) | `6095eb23f4173674a3dc124a2a6d3cdeed514172793306a10d525f57b97cdc6a` |
| `undionly.kpxe` | `undionly.kpxe` (legacy BIOS) | `391bfe580ec9f823d046ee390765d6c389f482b9a8b9fae0f90871cd8ff57828` |

Windows installs the files in `netboot\` beside `cluster-desktop.exe` and the
notices and sources in the adjacent `ipxe\` directory. On Debian, only
`cloudos-cluster-desktop` installs them, under `/usr/share/cloudos-cluster/netboot/`
and `/usr/share/doc/cloudos-cluster-desktop/ipxe/`, respectively. No boot assets
are included in the headless server or Guestool packages. Packaging does not
execute iPXE, start network services or change network configuration.

The source directory contains Debian `copyright`, upstream `COPYING`,
`COPYING.GPLv2`, `COPYING.UBDL`, `SOURCE.txt` with exact download URLs and hashes,
and the original `.dsc`, `.orig.tar.xz` and `.debian.tar.xz`. To unpack the matching
source and Debian build instructions, from that directory on a writable copy run
`dpkg-source -x ipxe_1.21.1+git20250501.dad20602+dfsg-1.dsc`.

## Debian target machines only

Install selected local packages with `sudo apt install ./<filename>.deb` on a
merged-/usr Debian or Ubuntu system. No Debian package starts or enables a service.

| Package | Contents |
| --- | --- |
| `cloudos-cluster-server` | `cluster-server`, `clusterctl`, `cloudos-cluster-server.service` |
| `cloudos-cluster-desktop` | `cluster-desktop`, application menu entry; standalone or remote |
| `cloudos-guestool-service` | `guestool-linux`, `guestoolctl`, `guestool-linux.service` |
| `cloudos-guestool-desktop` | `guestool-desktop`, application menu entry; requires matching service package |

Install both Guestool `.deb` files in the same apt command for a desktop target.
Headless packages do not require GTK. Both application launchers run as the logged-in user. Guestool Desktop also installs a visible XDG login entry using `-tray` (if no tray is available, the window opens normally).

### Cluster

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now cloudos-cluster-server.service
sudo systemctl status cloudos-cluster-server.service
```

The dynamic service user creates `/var/lib/cloudos-cluster/cluster.json` with
distinct random credentials and a loopback management listener (`127.0.0.1:9843`).
Automatic enrollment uses separate private LAN discovery and agent-only HTTPS
on UDP 45837 and TCP 9845. Keep the directory and `agent-tls.pem` private.
For remote administration, retain the generated credentials, set
`listen` (e.g. `10.0.0.5:9843`), `public_url` (e.g. `https://cluster.example.org:9843`),
`cert_file` and `key_file` to a valid, service-readable TLS configuration and
restart the unit. Use `clusterctl status -token-file /private/viewer-token` with
a private file containing only the viewer token. Set `CLUSTER_URL` for remote use.

Cluster Desktop normally starts its own per-user server. When a service already
owns the port, use `cluster-desktop -server http://127.0.0.1:9843` and enter the
credential in connection settings instead. Do not share the service data directory.

### Guestool

On a **new** host, enabling the service creates a protected automatic enrollment
configuration at `/etc/guestool/agent.json` if absent. Approve the request in
Cluster Desktop. Do not overwrite an enrolled machine's identity. For manual
mode only, before first startup create `/etc/guestool` as root (0700) and
`agent.json` inside it as root (0600). Example:

```json
{
  "server_url": "https://cluster.example.org:9843",
  "enrollment_token": "",
  "name": "workstation-01",
  "allow_power": false
}
```

In manual mode supply the real enrollment token in the private file before starting. Use HTTPS
with a trusted certificate or HTTP only on loopback. For non-root desktop access,
create the system group `guestool` if absent (`sudo groupadd --system guestool`)
and add only trusted operators (`sudo usermod -aG guestool alice`, replacing
`alice`); log out and back in. Do this before starting, or restart the unit afterward.

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now guestool-linux.service
sudo systemctl status guestool-linux.service
guestoolctl status
```

systemd creates `/run/guestool`
(0750); the agent sets group ownership and creates `agent.sock` (0660) and
root-only `settings.sock` (0600). Without the group, access defaults to root.
To reconfigure, run `guestoolctl configure < /private/settings.json` from a
root shell with a protected file using the four fields above. A new enrollment
token resets identity; leave it empty to retain the current identity on the same server.

Before removal, `sudo systemctl disable --now <unit>`; after upgrading, reload
systemd and restart enabled services explicitly. Preserve configuration and state.

## Windows targets only

Run the relevant `cloudos-*-windows-amd64-setup.exe` on the target. Each NSIS
installer puts the desktop, CLI and console/server binary under 64-bit Program
Files (`CloudOS\cluster` or `CloudOS\guestool`), adds a Start menu shortcut to
the desktop only and registers an uninstaller. Guestool optionally starts in the tray on sign-in. Interactive setup can enable the Guestool service with explicit consent. Silent installs do not register services. No firewall changes or privileged desktop launch.

For Cluster use the shortcut or run `cluster-server.exe -dir <private-directory>`
from a console. It is not an SCM service. If you did not enable Guestool during setup, use administrator PowerShell to run the installed helper below. It creates the protected automatic enrollment preset only if missing. Approve the new machine in Cluster Desktop. Existing configuration is retained.

```powershell
& "$env:ProgramFiles\CloudOS\guestool\windows-service-install.ps1"
& "$env:ProgramFiles\CloudOS\guestool\guestoolctl.exe" status
```

Do not register a duplicate service. Stop running programs and any manually
registered service before upgrades; remove that service separately before uninstalling.
The uninstaller removes only the product files and shortcut, not machine identity or data.
