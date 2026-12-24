# Verified image chunks

```go
func BuildManifest(sources ...SectionSource) (Manifest, error)
func BuildManifestContext(ctx context.Context, sources ...SectionSource) (Manifest, error)
func BuildSection(ctx context.Context, source SectionSource) (Section, error)
func NewSource(manifest Manifest, trustedRoot Hash, sources ...SectionSource) (*Source, error)
func PlanReceive(manifest Manifest, trustedRoot Hash, sealed ...SealedSection) (ReceivePlan, error)
func OpenReceiver(dir string, manifest Manifest, trustedRoot Hash, sealed ...SealedSection) (*Receiver, error)
func OpenReceiverContext(ctx context.Context, dir string, manifest Manifest, trustedRoot Hash, sealed ...SealedSection) (*Receiver, error)

type FetchFunc func(context.Context, Hash) (io.ReadCloser, error)
type SectionSource struct { Name SectionName; Size int64; Reader io.ReaderAt }
type SealedSection struct { SectionSource; Digest Hash }
type ReceivePlan struct { CandidateBytes int64; JournalBytes int64; Sections []SectionName /* staged only */ }

func (plan ReceivePlan) Delta(local ...Manifest) (Delta, error)
func (receiver *Receiver) Receive(ctx context.Context, fetch, reuse FetchFunc) error
func (receiver *Receiver) Progress() Progress
func (receiver *Receiver) Missing() []Block
func (receiver *Receiver) Verify(ctx context.Context) error
func (receiver *Receiver) SectionPath(name SectionName) (string, bool)
func (receiver *Receiver) Close() error
```

Both `Source.ReadChunk` and `Receiver.ReadChunk` match `FetchFunc`. Each fetch
returns a finite stream for one global SHA-256 ID and transfers ownership of
the closer to its caller. Network callbacks must honor cancellation, including
when reading the response body. `ParseHash` and `Hash.String` bridge hex wire
digests. The receiver verifies untrusted fetch and local-reuse bytes before
writing them; a failed reuse is treated as a cache miss. Retry `Receive` with
another upstream to fill only remaining placements. `Missing` lists distinct
hashes that still need a source, excluding synthesizable zero blocks and blocks
available in the current receiver; a corrupt sealed read can still require a
network fallback. `Manifest.Delta` estimates unique payload vs. local manifests;
`ReceivePlan.Delta` additionally accounts for sealed sections.

Pass the root authenticated independently of any relay. Match each manifest
section's size and whole-file digest to the authenticated release metadata.
Only pass a `SealedSection` for a locally authenticated, protected, immutable
file. When size and digest match, it contributes no staging bytes or candidate
file; its reader is used only if a block under that hash is requested or reused.
On the normal same-V0 update path no full V0 read is needed. To index an old
V1, call `BuildSection` on just that file. Combine the result with the target's
matching V0 section in a local `Manifest` and use it with `ReceivePlan.Delta`.
`NewSource(localManifest, localManifest.Root(), oldV1)` serves this subset of
the local index as the `reuse` callback. Readers must remain valid for the
lifetime of their source/receiver; they are caller-owned.

`CandidateBytes` is a conservative full logical-length staging budget; add
`JournalBytes` and filesystem allocation/installer reserves before opening.
It excludes sealed files and assumes no savings for sparse allocation. Synthetic
zero chunks save network payload, but are written to staging with `WriteAt`,
including for fresh candidates. The native installer renames these same files
into the boot directory; leaving NTFS sparse holes there is not a safe default
for Windows native VHDX boot. Use a
dedicated, caller-controlled scratch directory for one task, not an active image
directory. Candidates are `base.vhdx` and `version-1.vhdx`; the receiver holds
an exclusive journal lock and uses no second block cache. On resume, hints from
the manifest-bound bitmap are verified against disk, so suspect chunks are not
announced and can be fetched again. `Progress.VerifiedBytes` is logical coverage;
`DownloadBytes` is accepted network payload for the current open, and
`ResumedBytes` accounts for revalidated prior progress. `Verified` is true only
after the final verification pass. `SectionPath` exposes staged candidates only
after that pass. `Receive` serializes writers; callbacks may call `Progress`,
`Missing` and `ReadChunk`, but must not call `Receive`, `Verify` or `Close` on
the same receiver. Call `Close` before handing the scratch slot to the installer.
`Verify` does not validate VHDX ancestry or boot configuration, authorize
installation, or signal that installation is complete.
