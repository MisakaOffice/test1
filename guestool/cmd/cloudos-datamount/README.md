# CloudOS personal-disk service

`cloudos-datamount.exe` is an optional Guestool Windows x64 service. Its SCM name is `CloudOSDataMount`. It accepts no arguments and has no installer, diagnostic attach mode, driver, or dependency on the management agent or network. This directory does not provision or start the service. A configured instance must run as LocalSystem with `SeTcbPrivilege` and `SeManageVolumePrivilege` available.

## Provisioning contract

- On the **offline Windows image**, put `datamount.json` under `Windows\System32\CloudOS`. The service resolves the running image's real System32 directory through Windows; it does not take a host path, drive letter, or secret on the command line. If the configuration is absent, it does not inspect P4 or open a VHDX.
- The JSON object has exactly two keys: `cache_partuuid` (the nonzero lowercase GPT PARTUUID of deployed P4, without braces) and `key_hex` (64 hex digits for the same nonzero terminal-local 32-byte key used by `vhdhandoff.Encode` on CloudOS). Do not log this key or put it on P4. The example below is a schema illustration, not a valid key:

  ```json
  {"cache_partuuid":"7da5c943-777c-4d8e-bcf8-f2a570e4f912","key_hex":"<64 hex digits>"}
  ```

- Protect the config directory/file, P4 root, and P4 `\CloudOS`, `\CloudOS\Control`, `\CloudOS\UserData`, `\CloudOS\UserData\<owner-id>` directories, `pending.json`, and the VHDX file **with real NTFS ACLs**. Owner must be SYSTEM or Builtin Administrators; use a DACL with only ordinary allow ACEs for those two principals (for example, directory SDDL `O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)`). Linux Unix mode bits alone are not proof of the Windows ACL. Verify inheritance and ownership on every newly published file, especially when produced by Linux. The service never rewrites ACLs.
- The NTFS root *inside* the personal VHDX must have SYSTEM/Administrators ownership and ordinary allow ACEs for SYSTEM, Administrators and the exact claim SID only. Grant the claim SID read/write/execute (minimum mask `0x1201bf`) on the root without allowing it to change ownership or the root ACL. Provision and validate compatible ACLs throughout the descendant tree; the service checks the root, not every descendant. Do not grant `Everyone`, `Users`, `Authenticated Users`, or another owner access. A normal unprovisioned `mkntfs` image is not positive ACL evidence.
- P4 must resolve uniquely to the basic NTFS data partition of the four-partition CloudOS layout on fixed local hardware, separate from the attached VHDX device. The only handoff is `\CloudOS\Control\pending.json`; the only possible data image is `\CloudOS\UserData\<owner-id>\<disk-id>.vhdx` on that same volume GUID path. Do not mark the file compressed, encrypted, offline, a link/reparse point, or downloaded. CloudOS must clear old pending records before a normal C-only boot and publish a fresh signed record only for the selected owner and boot, with synchronized clocks and the protocol's short expiry. The service opens the record exclusively, verifies it, and deletes that exact file by handle before opening a selected VHDX. It never retains or recreates a handoff. Waiting at sign-in or rejecting an ineligible session does not decide the run. Once an eligible login finds no handoff on verified P4, or the service attempts to consume a verified handoff, it will not accept a later selection in that process.
- The claim's `disk_id` names the file. Its `data_partuuid` must be the unique nonzero GPT partition ID of the image's single basic data partition, on a disk with a unique nonzero GPT disk GUID. The image must be an existing, clean, independent VHDX with one clean NTFS data volume. The service never initializes, formats, repairs, or creates media. Windows may reject hotplug, X64 platform/storage incompatibility, an unavailable volume, or a filesystem it cannot confirm is clean.
- Use a distinct Windows local Standard User account, one unlocked local console logon, and no other signed-in sessions. RDP, fast switching, lock/disconnect, split elevation namespaces, and ambiguous user identity do not qualify. P4 is not `D:`. Do not provision hibernation/Fast Startup for this workflow. No rebind or new handoff is attempted after logout/lock or other invalidation of an attachment. Session notifications plus polling trigger best-effort `D:` removal and detach. A system administrator is trusted and can always override disk or ACL policy. Check the Application Event Log and the `CloudOSDataMount` source for errors.

## SCM registration

Stage the verified executable beside the config in the offline image's `Windows\System32\CloudOS` directory. Protect the directory before writing the secret and verify both files individually. For a new directory use the protected directory SDDL above; for each file use `O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)` or the equivalent SYSTEM/Administrators-only ACL. Do not trust ACLs from a copied or moved file. Keep the key out of the build inputs that are distributed to other terminals.

Run the following in elevated **64-bit PowerShell in the authorized Windows baseline**, not on the provisioning host. Inspect the paths, attributes, and ACLs without displaying the config, and compare the executable hash to the approved manifest:

```powershell
$directory = Join-Path ([Environment]::SystemDirectory) 'CloudOS'
$exe = Join-Path $directory 'cloudos-datamount.exe'
$config = Join-Path $directory 'datamount.json'
Get-Item -LiteralPath $directory,$exe,$config | Format-List FullName,Attributes,LinkType
Get-Acl -LiteralPath $directory,$exe,$config | Format-List Path,Sddl
Get-FileHash -LiteralPath $exe -Algorithm SHA256
```

Only after verifying those checks, register the new service as an automatic own-process service. Omitting `-Credential` selects LocalSystem. Confirm `sc.exe qc` shows `AUTO_START`, `WIN32_OWN_PROCESS`, `LocalSystem`, and the exact quoted executable path with no arguments. This registers the service without starting it; leave recovery restarts disabled and use a fresh CloudOS boot for each new selection.

```powershell
New-Service -Name CloudOSDataMount -BinaryPathName ('"{0}"' -f $exe) -StartupType Automatic
sc.exe qc CloudOSDataMount
```

After an authorized test boot, use `sc.exe queryex CloudOSDataMount` and correlate the current boot's Application events with a successful console logon for the claim SID and the claim expiry in UTC. Capture the event data, not just the rendered message or the service's registry entry. A failed logon, a claim already expired at login, or a permissive `pending.json` ACL is not a positive attachment test. Do not restart the service to make a late handoff eligible.

## Verification

From `guestool`: `go test -count=1 ./internal/datamount clouddesktop/shared/vhdhandoff` uses mocks and synthetic bytes only; `GOOS=windows GOARCH=amd64 go build ./internal/datamount ./cmd/cloudos-datamount` compiles the backend and executable. On PowerShell use `$env:GOOS='windows'; $env:GOARCH='amd64'` before `go build`. These checks do not exercise actual Windows attachment.

The positive acceptance fixture requires separate authorization: use a **new disposable x64 Windows VM and disposable CloudOS-layout disk**, not an existing VM, a host volume, or D15. Prepare P4 and a fresh independent NTFS VHDX with unique GPT IDs and the ACLs above, seed a marker, and provision the protected config into the offline test image. In that test guest only, use SCM to provision the service and validate:

1. Boot C-only with no handoff; sign in and verify that no VHDX is opened/attached and no CloudOS `D:` appears. Confirm an unexpected late handoff is not processed in that service run.
2. Use a fresh signed handoff for the test SID. Confirm its deletion once, the returned device belongs to the fixture's personal VHDX, and `D:` maps to the fixture's exact GPT extent. Read/write the marker under the standard account. Log off, stop, and shut down in separate runs; verify the exact `D:` mapping disappears and the disk detaches. Repeat with a later C: reset to confirm the marker persists.
3. Cover a wrong SID, second/disconnected session, lock or switch during attachment, `D:` assigned physically or with `SUBST`/a remembered network drive, stale/invalid MAC, duplicate cache or inner GPT ID, redirected/hardlinked file, permissive ACL, dirty NTFS, wrong GPT partition, differencing VHDX, and a missing VHDX. Assert C: still boots, unrelated mappings remain unchanged, and there is no unintended attach or format. A valid selection that fails after claim must not be retried.
4. Hold an open data-file handle during logout and test abrupt termination separately. Check whether Windows completes the nonpermanent detach and whether Mount Manager retains an offline record. Any leaked accessible mapping, inability to use the intended account, unsupported native API, or unproven ACL blocks release. Neither case has been exercised by the automated tests.
