# Microsoft x64 Boot Manager: cold BCD lookup

This is a guest-screen test, not a Windows desktop test. The GPT/FAT32 image contains no Windows installation, `winload.efi`, or hibernation file. Each BCD is created offline with `bcdedit /createstore`; all subsequent edits specify `/store`. The two stores use the same loader GUID and settings, except for the visible entry description. The test copies the exact same stores when swapping their locations.

## Reproduce on this Windows host

From the repository root, in PowerShell:

```powershell
$env:PYTHONPATH = (Resolve-Path .tmp/ltsc-fresh-1600/menu/scratch/python).Path
python -B cloudos/tests/bcd_lookup_qa.py
```

Requires local `pyfatfs` (tested with 1.1.0), PowerShell 7, working offline BCDEdit, English boot resources, the signed Windows EFI, and the local QEMU/OVMF bundle under `.tmp/layerboot-tools`. No downloads, host mounts, physical disks, networking, or host firmware commands. To select cases, repeat `--case NAME`. Evidence goes to a newly created OS temp directory printed on stdout. Disks, working VARS, and BCD fixtures are discarded. Firmware setup has a 40 s deadline; observations are at 12 and 25 s from each QEMU launch, followed by a bounded quit/kill. Exit zero means capture completed, **not** that the pictured labels passed: inspect the frames against `stores.json`.

## Observed matrix (2026-12-08)

Microsoft Windows `bootmgfw.efi` 10.0.19041.7417, verified Microsoft signature, PE AMD64 EFI application, SHA-256 `abbd2b5c9efe5e384632fb5931ac88efb33b34a602357a32307ace604472942d`. QEMU 10.2.0, q35/TCG, Debian OVMF. Instance = `\EFI\CloudOS\Instances\QA01`; fixed = `\EFI\Microsoft\Boot`. The only Microsoft EFI executable on the test disk was in the instance directory for these five cases. Short names in the table stand for the displayed `QA-BCD-` labels.

| Case | Instance BCD | Fixed BCD | Guest screen |
| --- | --- | --- | --- |
| `both-ab` | ALPHA | BRAVO | ALPHA |
| `both-ba` | BRAVO | ALPHA | BRAVO |
| `instance-only` | ALPHA | absent | ALPHA |
| `fixed-only` | absent | BRAVO | BRAVO |
| `neither` | absent | absent | Recovery: `\EFI\Microsoft\Boot\BCD`, `0xc000000f` |

For this binary and launch arrangement the adjacent store wins; if it is absent, the fixed path works. The error path by itself would not establish precedence. The matrix does not test a present but corrupt adjacent store, other Windows builds, or a successful OS boot.

## Independent firmware dispatch

Observed: with QA02 first in BootOrder, BootNext QA01 started `QA01\bootmgfw.efi` and showed `QA-BCD-ALPHA`. With QA01 first, BootNext QA02 started `QA02\bootmgfw.efi` and showed `QA-BCD-BRAVO`. Both captures were from new QEMU processes after the setup guest had powered off.

`bootnext-qa01` and `bootnext-qa02` each place both EFI copies and both adjacent stores on the same disk (QA01=ALPHA, QA02=BRAVO; no fixed BCD). In each case the shell registers both paths with `bcfg boot add`, leaves the **other** instance first in BootOrder, sets nonvolatile BootNext to the target, dumps it, and powers off. A new QEMU process cold-starts the same disposable disk/VARS. `setup/serial.txt` records registration/order and BootNext; `serial.txt` must independently show the target's BDS dispatch. Inspect `frame-25.png` for the actual store label. The Boot0003 check deliberately fails closed for a different VARS template; do not infer success from a menu reached via BootOrder instead.
