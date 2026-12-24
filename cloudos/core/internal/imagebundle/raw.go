package imagebundle

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/vhdx"
)

const (
	Version          = 2
	legacyVersion    = 1
	Alignment        = 64 << 10
	releaseAlignment = 512 << 10
	MaxRawSize       = 256 << 30
	MaxMemberSize    = 128 << 30
	maxManifest      = 16 << 10
	headerSize       = 32
	rawMagic         = "CLOUDBND"
)

type Slot string

const (
	SlotV0 Slot = "V0"
	SlotV1 Slot = "V1"
)

const (
	V0Filename = "base.vhdx"
	V1Filename = "version-1.vhdx"
)

type Manifest struct {
	Version     int                   `json:"version"`
	SystemID    string                `json:"systemID"`
	DefaultSlot Slot                  `json:"defaultSlot"`
	V0          Member                `json:"v0"`
	V1          *Member               `json:"v1"`
	Release     *imagerelease.History `json:"release,omitempty"`
}

type Member struct {
	Slot           Slot   `json:"slot"`
	Offset         int64  `json:"offset"`
	Size           int64  `json:"size"`
	SHA256         string `json:"sha256"`
	VirtualSize    int64  `json:"virtualSize"`
	VirtualDiskID  string `json:"virtualDiskID"`
	FileWriteGUID  string `json:"fileWriteGUID"`
	DataWriteGUID  string `json:"dataWriteGUID"`
	ParentDataGUID string `json:"parentDataWriteGUID,omitempty"`
}

func (manifest Manifest) members() []Member {
	if manifest.V1 != nil {
		return []Member{manifest.V0, *manifest.V1}
	}
	return []Member{manifest.V0}
}

// BaseIdentity returns the remote base (V0) lineage identity: the release
// history's V0Digest when a release is recorded, otherwise the V0 file
// SHA-256. Compacting a base changes its file hash but not its lineage, so
// callers comparing bases across machines must use this instead of V0.SHA256.
func (manifest Manifest) BaseIdentity() string {
	if manifest.Release != nil && len(manifest.Release.Records) > 0 {
		return manifest.Release.Records[0].V0Digest
	}
	return manifest.V0.SHA256
}

func aligned(size int64) int64 { return (size + Alignment - 1) &^ (Alignment - 1) }

func validateSystem(systemID string, slot Slot, hasV1 bool) error {
	if !imagerelease.ValidSystemID(systemID) || (slot != SlotV0 && (slot != SlotV1 || !hasV1)) {
		return fmt.Errorf("%w: invalid systemID or defaultSlot", ErrFormat)
	}
	return nil
}

func digestBytes(value string) ([]byte, error) {
	if len(value) != 64 || value != strings.ToLower(value) {
		return nil, fmt.Errorf("%w: SHA-256 must be 64 lowercase hexadecimal characters", ErrFormat)
	}
	digest, err := hex.DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid SHA-256", ErrFormat)
	}
	return digest, nil
}

func manifestLayout(version int) (int, int) {
	switch version {
	case legacyVersion:
		return Alignment, maxManifest
	case Version:
		return releaseAlignment, releaseAlignment - headerSize
	default:
		return 0, 0
	}
}

func validateManifest(manifest Manifest, size int64) error {
	firstMember, _ := manifestLayout(manifest.Version)
	if firstMember == 0 || size < int64(firstMember) || size > MaxRawSize {
		return fmt.Errorf("%w: RAW version or size is out of range", ErrFormat)
	}
	if err := validateSystem(manifest.SystemID, manifest.DefaultSlot, manifest.V1 != nil); err != nil {
		return err
	}
	if manifest.Version == Version {
		if manifest.V1 == nil || manifest.Release == nil || manifest.Release.MatchImage(manifest.SystemID, manifest.V1.SHA256) != nil {
			return fmt.Errorf("%w: release history must match the system and both image members", ErrFormat)
		}
	} else if manifest.Release != nil {
		return fmt.Errorf("%w: release history requires RAW version %d", ErrFormat, Version)
	}
	offset := int64(firstMember)
	for index, member := range manifest.members() {
		slot := [2]Slot{SlotV0, SlotV1}[index]
		if member.Slot != slot || member.Offset != offset || member.Size < 4<<20 || member.Size > MaxMemberSize || member.Size%512 != 0 ||
			member.Offset > size || member.Size > size-member.Offset || member.VirtualSize < 1<<20 || member.VirtualSize > MaxMemberSize || member.VirtualSize%512 != 0 {
			return fmt.Errorf("%w: invalid %s span, geometry or slot", ErrFormat, slot)
		}
		if _, err := digestBytes(member.SHA256); err != nil {
			return err
		}
		for _, text := range []string{member.VirtualDiskID, member.FileWriteGUID, member.DataWriteGUID} {
			guid, err := vhdx.ParseGUID(text)
			if err != nil || guid.IsZero() || guid.String() != text {
				return fmt.Errorf("%w: invalid %s GUID", ErrFormat, slot)
			}
		}
		if index == 0 && member.ParentDataGUID != "" || index == 1 && (member.ParentDataGUID != manifest.V0.DataWriteGUID ||
			member.VirtualDiskID != manifest.V0.VirtualDiskID || member.VirtualSize != manifest.V0.VirtualSize ||
			member.FileWriteGUID == manifest.V0.FileWriteGUID || member.DataWriteGUID == manifest.V0.DataWriteGUID) {
			return fmt.Errorf("%w: inconsistent %s parent", ErrFormat, slot)
		}
		offset = aligned(member.Offset + member.Size)
	}
	if offset != size {
		return fmt.Errorf("%w: noncanonical RAW length", ErrFormat)
	}
	return nil
}

func rawHeader(manifest Manifest) ([]byte, int64, error) {
	members := manifest.members()
	last := members[len(members)-1]
	size := aligned(last.Offset + last.Size)
	if err := validateManifest(manifest, size); err != nil {
		return nil, 0, err
	}
	data, err := json.Marshal(manifest)
	firstMember, limit := manifestLayout(manifest.Version)
	if err != nil || len(data) > limit {
		return nil, 0, fmt.Errorf("%w: invalid RAW manifest length", ErrFormat)
	}
	block := make([]byte, firstMember)
	copy(block, rawMagic)
	binary.LittleEndian.PutUint32(block[8:], uint32(manifest.Version))
	binary.LittleEndian.PutUint32(block[12:], uint32(len(data)))
	binary.LittleEndian.PutUint64(block[16:], uint64(size))
	copy(block[headerSize:], data)
	return block, size, nil
}

func readManifest(raw io.ReaderAt, size int64) (Manifest, error) {
	var manifest Manifest
	if size < Alignment || size > MaxRawSize {
		return manifest, fmt.Errorf("%w: RAW size out of bounds", ErrFormat)
	}
	var header [headerSize]byte
	if err := readAt(raw, header[:], 0); err != nil {
		return manifest, err
	}
	if string(header[:8]) != rawMagic {
		return manifest, ErrNotBundle
	}
	version := int(binary.LittleEndian.Uint32(header[8:]))
	length := int(binary.LittleEndian.Uint32(header[12:]))
	firstMember, limit := manifestLayout(version)
	if length < 2 || length > limit || int64(firstMember) > size ||
		binary.LittleEndian.Uint64(header[16:]) != uint64(size) || !allZero(header[24:]) {
		return manifest, fmt.Errorf("%w: invalid RAW header", ErrFormat)
	}
	block := make([]byte, firstMember-headerSize)
	if err := readAt(raw, block, headerSize); err != nil {
		return manifest, err
	}
	if !allZero(block[length:]) {
		return manifest, fmt.Errorf("%w: nonzero RAW manifest padding", ErrFormat)
	}
	if err := decodeManifest(block[:length], version, &manifest); err != nil {
		return manifest, fmt.Errorf("%w: manifest: %v", ErrFormat, err)
	}
	if manifest.Version != version {
		return manifest, fmt.Errorf("%w: RAW header and manifest versions differ", ErrFormat)
	}
	if err := validateManifest(manifest, size); err != nil {
		return manifest, err
	}
	for _, member := range manifest.members() {
		end := member.Offset + member.Size
		padding := make([]byte, aligned(end)-end)
		if len(padding) > 0 {
			if err := readAt(raw, padding, end); err != nil {
				return manifest, err
			}
			if !allZero(padding) {
				return manifest, fmt.Errorf("%w: nonzero RAW member padding", ErrFormat)
			}
		}
	}
	return manifest, nil
}

func decodeManifest(data []byte, version int, manifest *Manifest) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	memberKeys := []string{"slot", "offset", "size", "sha256", "virtualSize", "virtualDiskID", "fileWriteGUID", "dataWriteGUID"}
	keys := []string{"version", "systemID", "defaultSlot", "v0", "v1"}
	if version == Version {
		keys = append(keys, "release")
	}
	if err := jsonObject(decoder, keys, func(key string, raw json.RawMessage) error {
		switch key {
		case "v0", "v1":
			if key == "v1" && bytes.Equal(raw, []byte("null")) {
				return nil
			}
			keys := memberKeys
			if key == "v1" {
				keys = append(keys, "parentDataWriteGUID")
			}
			return jsonObject(json.NewDecoder(bytes.NewReader(raw)), keys, nil)
		case "release":
			return validateReleaseJSON(raw)
		default:
			return nil
		}
	}); err != nil {
		return err
	}
	return json.Unmarshal(data, manifest)
}

func validateReleaseJSON(data json.RawMessage) error {
	return jsonObject(json.NewDecoder(bytes.NewReader(data)), []string{"records"}, func(_ string, raw json.RawMessage) error {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
			return fmt.Errorf("expected a release records array")
		}
		for count := 0; decoder.More(); count++ {
			if count == imagerelease.MaxRecords {
				return fmt.Errorf("too many release records")
			}
			var record json.RawMessage
			if err := decoder.Decode(&record); err != nil {
				return err
			}
			if err := jsonObject(json.NewDecoder(bytes.NewReader(record)), []string{"systemID", "v0Digest", "lineageID", "revision", "parentID", "v1Digest", "id"}, nil); err != nil {
				return err
			}
		}
		_, err := decoder.Token()
		return err
	})
}

func jsonObject(decoder *json.Decoder, keys []string, visit func(string, json.RawMessage) error) error {
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return fmt.Errorf("expected a JSON object")
	}
	required := make(map[string]bool, len(keys))
	for _, key := range keys {
		required[key] = true
	}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || !required[key] {
			return fmt.Errorf("unexpected or duplicate key %q", key)
		}
		delete(required, key)
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return err
		}
		if bytes.Equal(raw, []byte("null")) && key != "v1" {
			return fmt.Errorf("unexpected null %q", key)
		}
		if visit != nil {
			if err := visit(key, raw); err != nil {
				return err
			}
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') || len(required) != 0 {
		return fmt.Errorf("incomplete JSON object")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("trailing JSON input")
	}
	return nil
}

type rawView struct {
	header   []byte
	size     int64
	members  []Member
	readers  []io.ReaderAt
	progress func(int64)
}

func (view rawView) ReadAt(output []byte, offset int64) (int, error) {
	if offset < 0 || offset > view.size {
		return 0, io.EOF
	}
	length := int(min(int64(len(output)), view.size-offset))
	clear(output[:length])
	if offset < int64(len(view.header)) {
		copy(output[:length], view.header[offset:])
	}
	for index, member := range view.members {
		start, end := max(offset, member.Offset), min(offset+int64(length), member.Offset+member.Size)
		if start < end {
			if err := readAt(view.readers[index], output[start-offset:end-offset], start-member.Offset); err != nil {
				return int(start - offset), err
			}
		}
	}
	if length < len(output) {
		return length, io.EOF
	}
	return length, nil
}

func readAt(reader io.ReaderAt, output []byte, offset int64) error {
	count, err := reader.ReadAt(output, offset)
	if count == len(output) && (err == nil || err == io.EOF) {
		return nil
	}
	if err == nil || err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

func allZero(data []byte) bool {
	for _, value := range data {
		if value != 0 {
			return false
		}
	}
	return true
}
