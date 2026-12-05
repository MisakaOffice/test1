package distchunk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
)

const (
	ManifestVersion = 1
	MinChunkSize    = 256 << 10
	TargetChunkSize = 1 << 20
	MaxChunkSize    = 4 << 20
)

var (
	ErrInvalidManifest  = errors.New("invalid chunk manifest")
	ErrManifestMismatch = errors.New("untrusted chunk manifest root")
	ErrChunkUnavailable = errors.New("chunk unavailable")
	ErrIntegrity        = errors.New("chunk integrity check failed")
)

type Hash [sha256.Size]byte

func Sum(data []byte) Hash { return sha256.Sum256(data) }

func (hash Hash) String() string { return hex.EncodeToString(hash[:]) }

func (hash Hash) MarshalText() ([]byte, error) { return []byte(hash.String()), nil }

func (hash *Hash) UnmarshalText(text []byte) error {
	parsed, err := ParseHash(string(text))
	if err == nil {
		*hash = parsed
	}
	return err
}

func ParseHash(text string) (Hash, error) {
	var hash Hash
	if len(text) != hex.EncodedLen(len(hash)) {
		return hash, errors.New("SHA-256 digest must have 64 hex digits")
	}
	_, err := hex.Decode(hash[:], []byte(text))
	return hash, err
}

type SectionName string

const (
	V0 SectionName = "V0"
	V1 SectionName = "V1"
)

type SectionSource struct {
	Name   SectionName
	Size   int64
	Reader io.ReaderAt
}

type Block struct {
	Hash   Hash  `json:"hash"`
	Length int64 `json:"length"`
}

type Chunk struct {
	Block
	Offset int64 `json:"offset"`
	Zero   bool  `json:"zero"`
}

type Section struct {
	Name   SectionName `json:"name"`
	Size   int64       `json:"size"`
	Digest Hash        `json:"digest"`
	Chunks []Chunk     `json:"chunks"`
}

type Manifest struct {
	Version  int       `json:"version"`
	Sections []Section `json:"sections"`
}

func BuildManifest(sources ...SectionSource) (Manifest, error) {
	return BuildManifestContext(context.Background(), sources...)
}

func BuildManifestContext(ctx context.Context, sources ...SectionSource) (Manifest, error) {
	byName := make(map[SectionName]SectionSource, 2)
	for _, source := range sources {
		if source.Reader == nil || source.Size <= 0 || (source.Name != V0 && source.Name != V1) || byName[source.Name].Reader != nil {
			return Manifest{}, fmt.Errorf("%w: bad source section %q", ErrInvalidManifest, source.Name)
		}
		byName[source.Name] = source
	}
	base, ok := byName[V0]
	if !ok || byName[V1].Size > math.MaxInt64-base.Size {
		return Manifest{}, fmt.Errorf("%w: missing V0 or section size overflow", ErrInvalidManifest)
	}
	manifest := Manifest{Version: ManifestVersion, Sections: make([]Section, 0, len(sources))}
	for _, name := range []SectionName{V0, V1} {
		if source, present := byName[name]; present {
			section, err := BuildSection(ctx, source)
			if err != nil {
				return Manifest{}, fmt.Errorf("scan %s: %w", name, err)
			}
			manifest.Sections = append(manifest.Sections, section)
		}
	}
	return manifest, nil
}

func BuildSection(ctx context.Context, source SectionSource) (Section, error) {
	if source.Reader == nil || source.Size <= 0 || (source.Name != V0 && source.Name != V1) {
		return Section{}, fmt.Errorf("%w: bad source section %q", ErrInvalidManifest, source.Name)
	}
	return scanSection(ctx, source)
}

func (manifest Manifest) Root() Hash {
	data, _ := json.Marshal(manifest)
	return Sum(append([]byte("cloudos/distchunk/manifest\x00"), data...))
}

func (manifest Manifest) Verify(trustedRoot Hash) error {
	if err := manifest.Validate(); err != nil {
		return err
	}
	if manifest.Root() != trustedRoot {
		return ErrManifestMismatch
	}
	return nil
}

func (manifest Manifest) Validate() error {
	if manifest.Version != ManifestVersion || len(manifest.Sections) < 1 || len(manifest.Sections) > 2 {
		return fmt.Errorf("%w: unsupported version or section count", ErrInvalidManifest)
	}
	blocks := make(map[Hash]Chunk)
	zeros := make(map[int64]Hash)
	var total int64
	for index, section := range manifest.Sections {
		if (index == 0 && section.Name != V0) || (index == 1 && section.Name != V1) || section.Size <= 0 || section.Size > math.MaxInt64-total || len(section.Chunks) == 0 {
			return fmt.Errorf("%w: invalid section %q", ErrInvalidManifest, section.Name)
		}
		total += section.Size
		var offset int64
		for ordinal, chunk := range section.Chunks {
			if chunk.Offset != offset || chunk.Length <= 0 || chunk.Length > MaxChunkSize || chunk.Length > section.Size-offset ||
				(ordinal < len(section.Chunks)-1 && chunk.Length < MinChunkSize) {
				return fmt.Errorf("%w: invalid chunk %d in %s", ErrInvalidManifest, ordinal, section.Name)
			}
			if existing, ok := blocks[chunk.Hash]; ok && (existing.Length != chunk.Length || existing.Zero != chunk.Zero) {
				return fmt.Errorf("%w: conflicting metadata for %s", ErrInvalidManifest, chunk.Hash)
			}
			blocks[chunk.Hash] = chunk
			if chunk.Zero {
				if existing, ok := zeros[chunk.Length]; ok && existing != chunk.Hash {
					return fmt.Errorf("%w: conflicting zero hashes", ErrInvalidManifest)
				}
				zeros[chunk.Length] = chunk.Hash
			}
			offset += chunk.Length
		}
		if offset != section.Size {
			return fmt.Errorf("%w: incomplete section %s", ErrInvalidManifest, section.Name)
		}
	}
	lengths := make([]int64, 0, len(zeros))
	for length := range zeros {
		lengths = append(lengths, length)
	}
	slices.Sort(lengths)
	var offset int64
	var zeroBuf [32 << 10]byte
	digest := sha256.New()
	for _, length := range lengths {
		for offset < length {
			count := min(length-offset, int64(len(zeroBuf)))
			_, _ = digest.Write(zeroBuf[:count])
			offset += count
		}
		if Hash(digest.Sum(nil)) != zeros[length] {
			return fmt.Errorf("%w: wrong zero chunk hash", ErrInvalidManifest)
		}
	}
	return nil
}

func (manifest Manifest) clone() Manifest {
	manifest.Sections = slices.Clone(manifest.Sections)
	for index := range manifest.Sections {
		manifest.Sections[index].Chunks = slices.Clone(manifest.Sections[index].Chunks)
	}
	return manifest
}

type Delta struct {
	Missing       []Block
	DownloadBytes int64
	ReuseBytes    int64
	ZeroBytes     int64
}

func (manifest Manifest) Delta(local ...Manifest) (Delta, error) {
	if err := manifest.Validate(); err != nil {
		return Delta{}, err
	}
	available, err := availableBlocks(local)
	if err != nil {
		return Delta{}, err
	}
	return manifest.delta(available, 0), nil
}

func availableBlocks(local []Manifest) (map[Block]bool, error) {
	available := make(map[Block]bool)
	for _, existing := range local {
		if err := existing.Validate(); err != nil {
			return nil, err
		}
		for _, section := range existing.Sections {
			for _, chunk := range section.Chunks {
				available[chunk.Block] = true
			}
		}
	}
	return available, nil
}

func (manifest Manifest) delta(available map[Block]bool, sealedMask byte) Delta {
	var result Delta
	for index, section := range manifest.Sections {
		if sealedMask&(1<<index) != 0 {
			result.ReuseBytes += section.Size
			continue
		}
		for _, chunk := range section.Chunks {
			switch {
			case chunk.Zero:
				result.ZeroBytes += chunk.Length
			case available[chunk.Block]:
				result.ReuseBytes += chunk.Length
			default:
				result.Missing = append(result.Missing, chunk.Block)
				result.DownloadBytes += chunk.Length
				available[chunk.Block] = true
			}
		}
	}
	return result
}
