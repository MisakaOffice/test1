# Read-only sender for native LAN QA

Build this **test-only** executable from `cloudos/core` with `go build -o sealed-sender ./integration/landist/sealed-sender`. Do not install it in the product or add it to sudoers. On an isolated LAN, run it as an operator who has been authorized to read and send the specific sealed images. It does not authorize the receiver: the receiver uses the production runtime, its local one-use `import` grant and its own explicit acceptance.

Prepare a local JSON descriptor **from the authorized source catalog**:

```json
{
  "systemID": "win10-ltsc",
  "v0": {"path": "/mnt/qa-source/base.vhdx", "offset": 0, "size": 4194304, "sha256": "<actual sealed V0 SHA-256>"}
}
```

The size above is illustrative. For a V1 transfer, also provide `v1` in the same format and `release` with the original authenticated `imagerelease.History` JSON object. An old published V1 that has no lineage must first be registered on an authorized source with the normal workflow; this tool never mints or renumbers a release. The system ID must match the receiver's native policy. Do not give this process source keys or a whole-disk manifest.

`path` must name a regular file. Offsets and sizes are sector-aligned **file bytes**, not virtual disk LBAs. Standalone sealed files are easiest; two regions of an already-existing immutable flat file also work without extracting or copying their bytes. A sparse VMware VMDK or a fragmented NTFS artifact is **not** a contiguous VHDX region. Use an authorized read-only file view that exposes the original logical VHDX bytes (for example, a clean read-only filesystem mount). Hold the source read-only for the whole run; do not point at the running or suspended machine's disk. There is no image copy, scratch candidate, or persistent index on the sender. The initial verified indexing pass reads all specified bytes before sending the invitation.

The explicit Linux-only `-readonly-block-v0` option is for a QA guest whose entire kernel-read-only device represents the approved standalone V0 bytes, not a disk containing partitions. It requires offset zero, an exact device size, and a full digest match before the sender opens a network listener. `-verify-timeout` bounds this verification (default 15 minutes, still within `-timeout`). Look for `guest-hash`, `guest-hash-verified`, `receiver-pin-verified`, and `guest-index` JSON events during the verification and index passes. `-verify-source-only` accepts no network arguments and prints the checked descriptor without binding an interface.

1. Put both guests on the **same dedicated isolated network** and identify the explicit IPv4 interface and recipient IP. Start the production receiver with `desktop-lan enter`; get its full fingerprint from local `desktop-lan status`.
2. On the sender, run `./sealed-sender -source /absolute/source.json -interface eth1 -receiver 192.0.2.2 -receiver-pin <full-receiver-fingerprint>`. It prints its fingerprint and progress as JSON lines, looks up only that IP, and sends one invitation only if the returned recipient fingerprint matches the locally confirmed one.
3. On the receiver, confirm the displayed sender fingerprint locally and consume the normal grant when accepting. The sender serves only authorized session chunks via the production TLS coordinator. It has no receive, install, or release-registration implementation. A `done` result requires the normal receiver's matching authenticated commit receipt; verify the receiver's native catalog and offline Windows boot separately.

For minimum storage, prefer a read-only source view plus one disposable writable receiver. The previous old-backup sample proves just one legacy V1; it is not an authorized `r1/r3` pair. Neither fixture results nor this sender substitute for a native disk and Windows boot test.
