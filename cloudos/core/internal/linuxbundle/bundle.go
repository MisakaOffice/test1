// Package linuxbundle streams inert Linux boot artifacts. V1 of the portable format has
// an aligned raw stream with a canonical JSON manifest followed by three or six bounded
// member extents. Offsets are derived, never supplied by the manifest. The optional static
// QCOW2 v3 shell fixes 64 KiB clusters and all metadata/refcounts; arbitrary QEMU-converted,
// sparse, backed, encrypted, snapshot, external-data and QCOW2-compressed images are not
// input formats. Pack compresses members independently with raw DEFLATE when smaller.
// A reader never mounts an image or opens member names as paths. It does not certify
// these opaque bytes as a bootable kernel, a safe initrd, or a clean ext4 filesystem.
//
// Preview never confers trust. A local policy must pin the domain-separated manifest
// digest (SHA-256 of "CLDLNX01\x00" and the canonical JSON). This transitively pins each
// allowed slot, role, uncompressed digest, length, release identity and direct parent.
// ExtractTo reopens and checks this pin before writing and checks every uncompressed
// member while streaming. Callers own authorization, immutable inputs, isolated staging,
// disk quotas and atomic deployment; do not publish partial outputs on error.
package linuxbundle

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"clouddesktop/cloudos/core/internal/imagerelease"
)

type Format uint8

const (
	Raw Format = iota + 1
	QCOW2
)
const (
	block            = 64 << 10
	headerSize       = 16 << 10
	magic            = "CLDLNX01"
	maxRoot    int64 = 128 << 30
	maxKernel  int64 = 256 << 20
	maxInitrd  int64 = 1 << 30
	maxTotal         = 2 * (maxRoot + maxKernel + maxInitrd)
	maxRaw           = maxTotal + headerSize + block
)

var ErrFormat = errors.New("invalid Linux bundle")
var ErrApproval = errors.New("Linux bundle not approved")

type Release struct {
	SystemID     string `json:"systemID"`
	LineageID    string `json:"lineageID"`
	Revision     uint64 `json:"revision"`
	ParentSHA256 string `json:"parentManifestSHA256,omitempty"`
}
type Member struct {
	Slot   string `json:"slot"`
	Kind   string `json:"kind"`
	Size   int64  `json:"size"`
	Stored int64  `json:"stored"`
	Codec  string `json:"codec"`
	SHA256 string `json:"sha256"`
}
type Manifest struct {
	Version int      `json:"version"`
	Release Release  `json:"release"`
	Members []Member `json:"members"`
}
type Info struct {
	Manifest Manifest
	Digest   [32]byte
}

func (info Info) HexDigest() string { return hex.EncodeToString(info.Digest[:]) }

// CheckSuccessor checks a direct child of a locally retained, previously approved release.
// It does not authorize either manifest. V0 content is immutable; V1 is a full replacement.
func CheckSuccessor(parent, child Manifest) error {
	prior, _, err := manifestInfo(parent)
	if err != nil {
		return err
	}
	if _, err := layout(child); err != nil {
		return err
	}
	if child.Release.SystemID != parent.Release.SystemID || child.Release.LineageID != parent.Release.LineageID ||
		child.Release.Revision <= parent.Release.Revision || child.Release.Revision-parent.Release.Revision != 1 ||
		child.Release.ParentSHA256 != prior.HexDigest() {
		return invalid("not a direct child of this release")
	}
	for i := 0; i < 3; i++ {
		if parent.Members[i].Size != child.Members[i].Size || parent.Members[i].SHA256 != child.Members[i].SHA256 {
			return invalid("successor changes V0 content")
		}
	}
	return nil
}

type Input struct {
	Slot, Kind string
	Size       int64
	Reader     io.ReaderAt
}

func invalid(reason string) error { return fmt.Errorf("%w: %s", ErrFormat, reason) }
func validHex(s string, n int) bool {
	if len(s) != n || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
func (r Release) validate() error {
	if !imagerelease.ValidSystemID(r.SystemID) || !validHex(r.LineageID, 32) || r.LineageID == strings.Repeat("0", 32) || r.Revision == 0 || r.Revision == 1 && r.ParentSHA256 != "" || r.Revision > 1 && (!validHex(r.ParentSHA256, 64) || r.ParentSHA256 == strings.Repeat("0", 64)) {
		return invalid("invalid release identity or parent")
	}
	return nil
}
func inventory(index int, slot, kind string, size int64) error {
	kinds := [3]string{"kernel", "initrd", "root.ext4"}
	limits := [3]int64{maxKernel, maxInitrd, maxRoot}
	if index < 0 || index >= 6 || slot != [2]string{"V0", "V1"}[index/3] || kind != kinds[index%3] || size < 1 || size > limits[index%3] {
		return invalid("unexpected member, order, or size")
	}
	return nil
}
func layout(m Manifest) (int64, error) {
	if m.Version != 1 || len(m.Members) != 3 && len(m.Members) != 6 {
		return 0, invalid("unsupported version or incomplete slots")
	}
	if err := m.Release.validate(); err != nil {
		return 0, err
	}
	total := int64(headerSize)
	for index, item := range m.Members {
		if err := inventory(index, item.Slot, item.Kind, item.Size); err != nil {
			return 0, err
		}
		if !validHex(item.SHA256, 64) || !(item.Codec == "none" && item.Stored == item.Size || item.Codec == "deflate" && item.Stored > 0 && item.Stored < item.Size) {
			return 0, invalid("digest, codec or stored length")
		}
		total += item.Stored
	}
	return total, nil
}
func align(n int64) int64 { return (n + block - 1) / block * block }
func readAt(reader io.ReaderAt, data []byte, offset int64) error {
	n, err := reader.ReadAt(data, offset)
	if n != len(data) {
		if err != nil {
			return err
		}
		return io.ErrUnexpectedEOF
	}
	if err == io.EOF {
		return nil
	}
	return err
}
func write(out io.Writer, data []byte) error {
	n, err := out.Write(data)
	if n != len(data) && err == nil {
		return io.ErrShortWrite
	}
	return err
}
func copyN(ctx context.Context, out io.Writer, in io.Reader, size int64) error {
	var buf [block]byte
	for size > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk := buf[:min(size, int64(len(buf)))]
		if _, err := io.ReadFull(in, chunk); err != nil {
			return err
		}
		if err := write(out, chunk); err != nil {
			return err
		}
		size -= int64(len(chunk))
	}
	return ctx.Err()
}

// ManifestDigest validates and hashes the canonical manifest, including its domain separator.
func ManifestDigest(m Manifest) ([32]byte, error) {
	info, _, err := manifestInfo(m)
	return info.Digest, err
}

func manifestInfo(m Manifest) (Info, []byte, error) {
	if _, err := layout(m); err != nil {
		return Info{}, nil, err
	}
	data, err := json.Marshal(m)
	if err != nil {
		return Info{}, nil, err
	}
	if len(data) > headerSize-12 {
		return Info{}, nil, invalid("manifest too large")
	}
	return Info{m, sha256.Sum256(append([]byte(magic+"\x00"), data...))}, data, nil
}

// Pack expects caller-owned immutable, bounded source regions, in V0 then V1 order.
// Output is unpublished staging: discard it on any error. Compressed bytes are spooled
// in a private temporary file, never a filename from a member or manifest.
func Pack(ctx context.Context, out io.Writer, format Format, release Release, inputs []Input) (Info, error) {
	if staged, ok := out.(StagedExport); ok {
		return PackIn(ctx, filepath.Dir(staged.Name()), staged.File, format, release, inputs)
	}
	return PackIn(ctx, "", out, format, release, inputs)
}

type StagedExport struct{ *os.File }

// PackIn is Pack with a caller-selected temporary volume for the encoded payload spool.
// An empty scratchDir uses the OS temp directory. Never derive it from imported data.
func PackIn(ctx context.Context, scratchDir string, out io.Writer, format Format, release Release, inputs []Input) (Info, error) {
	if err := ctx.Err(); err != nil {
		return Info{}, err
	}
	if out == nil || format != Raw && format != QCOW2 || len(inputs) != 3 && len(inputs) != 6 {
		return Info{}, invalid("invalid output or slots")
	}
	if err := release.validate(); err != nil {
		return Info{}, err
	}
	for index, input := range inputs {
		if err := inventory(index, input.Slot, input.Kind, input.Size); err != nil {
			return Info{}, err
		}
		if input.Reader == nil {
			return Info{}, invalid("missing reader")
		}
	}
	spool, err := os.CreateTemp(scratchDir, "cloudos-linuxbundle-*")
	if err != nil {
		return Info{}, err
	}
	defer os.Remove(spool.Name())
	defer spool.Close()
	m := Manifest{Version: 1, Release: release}
	start := int64(0)
	for _, input := range inputs {
		hash := sha256.New()
		encoder, err := flate.NewWriter(spool, flate.BestSpeed)
		if err != nil {
			return Info{}, err
		}
		err = copyN(ctx, io.MultiWriter(hash, encoder), io.NewSectionReader(input.Reader, 0, input.Size), input.Size)
		if err = errors.Join(err, encoder.Close()); err != nil {
			return Info{}, err
		}
		end, err := spool.Seek(0, io.SeekCurrent)
		if err != nil {
			return Info{}, err
		}
		item := Member{input.Slot, input.Kind, input.Size, end - start, "deflate", hex.EncodeToString(hash.Sum(nil))}
		if item.Stored >= item.Size {
			if _, err = spool.Seek(start, io.SeekStart); err != nil {
				return Info{}, err
			}
			hash.Reset()
			if err = copyN(ctx, io.MultiWriter(spool, hash), io.NewSectionReader(input.Reader, 0, input.Size), input.Size); err != nil {
				return Info{}, err
			}
			if hex.EncodeToString(hash.Sum(nil)) != item.SHA256 {
				return Info{}, invalid("source changed during packing")
			}
			item.Stored, item.Codec = item.Size, "none"
		}
		start += item.Stored
		m.Members = append(m.Members, item)
	}
	info, manifest, err := manifestInfo(m)
	if err != nil {
		return Info{}, err
	}
	header := make([]byte, headerSize)
	copy(header, magic)
	binary.BigEndian.PutUint32(header[8:12], uint32(len(manifest)))
	copy(header[12:], manifest)
	end := int64(headerSize) + start
	size := align(end)
	raw := io.MultiReader(bytes.NewReader(header), io.NewSectionReader(spool, 0, start), bytes.NewReader(make([]byte, size-end)))
	if format == QCOW2 {
		err = writeShell(ctx, out, size)
	}
	if err == nil {
		err = copyN(ctx, out, raw, size)
	}
	if err != nil {
		return Info{}, err
	}
	return info, nil
}

type opened struct {
	info Info
	raw  io.ReaderAt
}

func open(ctx context.Context, in io.ReaderAt, size int64) (opened, error) {
	if err := ctx.Err(); err != nil {
		return opened{}, err
	}
	if in == nil || size < block || size > maxRaw+(1<<30) {
		return opened{}, invalid("source length")
	}
	var prefix [8]byte
	if err := readAt(in, prefix[:], 0); err != nil {
		return opened{}, err
	}
	if string(prefix[:4]) == "QFI\xfb" {
		view, n, err := openShell(ctx, in, size)
		if err != nil {
			return opened{}, err
		}
		in, size = view, n
	} else if string(prefix[:]) != magic {
		return opened{}, invalid("unknown container")
	}
	header := make([]byte, headerSize)
	if err := readAt(in, header, 0); err != nil {
		return opened{}, err
	}
	length := binary.BigEndian.Uint32(header[8:])
	if string(header[:8]) != magic || length == 0 || length > headerSize-12 {
		return opened{}, invalid("raw header")
	}
	data := header[12 : 12+length]
	if !zero(header[12+length:]) {
		return opened{}, invalid("header slack")
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return opened{}, invalid("manifest JSON")
	}
	info, canonical, err := manifestInfo(manifest)
	if err != nil {
		return opened{}, err
	}
	if !bytes.Equal(data, canonical) {
		return opened{}, invalid("noncanonical or unexpected manifest fields")
	}
	end, _ := layout(manifest)
	if size != align(end) {
		return opened{}, invalid("member extent or trailing bytes")
	}
	if end < size {
		padding := make([]byte, size-end)
		if err := readAt(in, padding, end); err != nil {
			return opened{}, err
		}
		if !zero(padding) {
			return opened{}, invalid("payload slack")
		}
	}
	return opened{info, in}, ctx.Err()
}
func zero(data []byte) bool {
	for _, v := range data {
		if v != 0 {
			return false
		}
	}
	return true
}

// Preview inspects structure, not member contents or trust. Digest pins the entire canonical manifest.
func Preview(ctx context.Context, in io.ReaderAt, size int64) (Info, error) {
	view, err := open(ctx, in, size)
	return view.info, err
}

// ExtractTo accepts only the locally approved digest. Targets must be private, disposable staging
// sinks in inventory order: publish nothing until this function succeeds for every member.
func ExtractTo(ctx context.Context, in io.ReaderAt, size int64, approved [32]byte, targets []io.Writer) error {
	view, err := open(ctx, in, size)
	if err != nil {
		return err
	}
	if view.info.Digest != approved {
		return ErrApproval
	}
	if len(targets) != len(view.info.Manifest.Members) {
		return invalid("missing targets")
	}
	for _, target := range targets {
		if target == nil {
			return invalid("nil target")
		}
	}
	offset := int64(headerSize)
	for index, member := range view.info.Manifest.Members {
		section := io.NewSectionReader(view.raw, offset, member.Stored)
		hash := sha256.New()
		dst := io.MultiWriter(targets[index], hash)
		if member.Codec == "none" {
			err = copyN(ctx, dst, section, member.Size)
		} else {
			err = inflate(ctx, dst, section, member)
		}
		if err != nil {
			return fmt.Errorf("%s %s: %w", member.Slot, member.Kind, err)
		}
		if hex.EncodeToString(hash.Sum(nil)) != member.SHA256 {
			return invalid("member checksum mismatch")
		}
		offset += member.Stored
	}
	return ctx.Err()
}
