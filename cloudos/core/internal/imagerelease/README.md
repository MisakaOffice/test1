# CloudOS V1 release identity

`History.Records` is ordered from `r1` to the latest published V1. A record binds the registered system, the full SHA-256 of the V0 file, the 128-bit lineage ID, the revision, the preceding release ID (empty at `r1`), and the full SHA-256 of the V1 file. IDs and digests are lowercase hexadecimal. This metadata is independent of local file identities, local generations, and the selected boot slot.

The release ID is SHA-256 of `cloudos/image-release/v1` followed by a NUL byte and compact JSON for the record without `id`, in this order: `systemID`, `v0Digest`, `lineageID`, `revision`, `parentID`, `v1Digest`. Validation starts at `r1` and checks each link and ID. A complete history is capped at 1,024 records; it is never truncated silently. Matching IDs establish content identity, not trust in the sender: callers must still authenticate the source and verify the image bytes.

`Compare(local, target)` reports `Behind` or `Ahead` only when one head appears on the other's validated chain. Different chains on the same system and V0 are a `Conflict`. A missing or invalid chain is `Unknown`; callers can separately compare V0 digests and check whether V1 is installed.
