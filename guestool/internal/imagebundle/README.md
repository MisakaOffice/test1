# Portable manifest versions

The QCOW2 container and VHDX members are unchanged. RAW version 1 keeps the original strict manifest and 64 KiB header region, with no release identity. Exports with no release history still use version 1; imports of those bundles do not infer ancestry from matching bytes.

RAW version 2 reserves 512 KiB for the header and JSON, preserving 64 KiB member alignment. The header and JSON versions must agree. Version 2 requires a `release` history whose head matches the system ID and both member SHA-256 digests; preview and extraction compare the complete history. The bundle format does not determine whether a newer or conflicting release may be installed.

`DescribeSealed` derives a manifest from caller-owned, bounded immutable readers. It verifies the VHDX and Windows layout metadata and binds the supplied digests and history; it does not hash the whole payload or establish the trust of the supplied digests. The LAN coordinator verifies all source bytes while indexing a new source and verifies each served block.
