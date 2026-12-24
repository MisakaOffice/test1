package factorynative

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/vhdx"
)

const maxSealBytes = 8192
const factoryCachePath = "/" + cachelayout.Factory

type sealRecord struct {
	Version     int                `json:"version"`
	SystemID    string             `json:"systemId"`
	Name        string             `json:"name"`
	Machine     string             `json:"machineUuid"`
	Disk        string             `json:"diskGuid"`
	Sector      uint64             `json:"logicalSector"`
	Partitions  [4]sealedPartition `json:"partitions"`
	CacheSerial uint64             `json:"cacheSerial"`
	Images      [2]sealedImage     `json:"images"`
	Inner       [32]byte           `json:"innerIdentity"`
}

type sealedPartition struct {
	ID      string `json:"partUuid"`
	Start   uint64 `json:"start"`
	Sectors uint64 `json:"sectors"`
}

type sealedImage struct {
	File        sealedFile `json:"file"`
	SHA256      [32]byte   `json:"sha256"`
	Metadata    [32]byte   `json:"metadataSha256"`
	VirtualDisk string     `json:"virtualDiskId"`
	FileWrite   string     `json:"fileWriteGuid"`
	DataWrite   string     `json:"dataWriteGuid"`
}

type ntfsReference struct {
	Number   uint64
	Sequence uint16
}

type sealedFile struct {
	Reference  uint64   `json:"mftRecord"`
	Sequence   uint16   `json:"mftSequence"`
	Size       int64    `json:"size"`
	Modified   int64    `json:"mtimeNs"`
	Changed    int64    `json:"ctimeNs"`
	Protection [32]byte `json:"protectionSha256"`
}

type sealEnvelope struct {
	Record     sealRecord `json:"record"`
	Generation string     `json:"generation"`
}

func maintenanceError(err error) error {
	return fmt.Errorf("factory-native requires offline maintenance: %w", err)
}

func newSeal(registered profile, disk diskTarget) sealRecord {
	record := sealRecord{Version: 1, SystemID: registered.systemID, Name: registered.name, Machine: registered.machine.String(),
		Disk: disk.table.id.String(), Sector: disk.sector}
	for index, part := range disk.table.parts[:min(len(disk.table.parts), len(record.Partitions))] {
		record.Partitions[index] = sealedPartition{part.id.String(), part.first, part.count}
	}
	return record
}

func (record sealRecord) checkDeployment(registered profile, disk diskTarget) error {
	expected := newSeal(registered, disk)
	if !disk.installed || validateOuter(registered, disk.table) != nil || record.Version != expected.Version || record.SystemID != expected.SystemID || record.Name != expected.Name ||
		record.Machine != expected.Machine || record.Disk != expected.Disk || record.Sector != expected.Sector || record.Partitions != expected.Partitions ||
		record.Images[0].SHA256 != registered.base || record.Images[1].SHA256 != registered.blank {
		return maintenanceError(errors.New("seal does not match the exact factory registration or deployment"))
	}
	return nil
}

func (image sealedImage) matchFile(actual sealedFile) error {
	if image.File != actual {
		return maintenanceError(errors.New("immutable file reference, timestamps, size or Windows protection changed"))
	}
	return nil
}

func (image sealedImage) matchImage(actual sealedImage) error {
	if image.Metadata != actual.Metadata || image.VirtualDisk != actual.VirtualDisk || image.FileWrite != actual.FileWrite || image.DataWrite != actual.DataWrite {
		return maintenanceError(errors.New("immutable VHDX identity or metadata changed"))
	}
	return nil
}

func encodeSeal(record sealRecord) ([]byte, string, error) {
	data, err := json.Marshal(record)
	if err != nil {
		return nil, "", err
	}
	generation := fmt.Sprintf("%x", sumBytes(data))
	encoded, err := json.Marshal(sealEnvelope{record, generation})
	return append(encoded, '\n'), generation, err
}

func validSealGeneration(generation string) bool {
	if len(generation) != 64 {
		return false
	}
	_, err := hex.DecodeString(generation)
	return strings.ToLower(generation) == generation && err == nil
}

func decodeSeal(data []byte) (sealRecord, string, error) {
	var envelope sealEnvelope
	invalid := maintenanceError(errors.New("missing, corrupt or obsolete seal; use the root-only seal command"))
	if len(data) == 0 || len(data) > maxSealBytes || json.Unmarshal(data, &envelope) != nil || envelope.Record.Version != 1 {
		return sealRecord{}, "", invalid
	}
	canonical, generation, err := encodeSeal(envelope.Record)
	if err != nil || generation != envelope.Generation || !bytes.Equal(data, canonical) {
		return sealRecord{}, "", invalid
	}
	record := envelope.Record
	if record.CacheSerial == 0 || record.Inner == [32]byte{} || record.Images[0].File.Reference == record.Images[1].File.Reference {
		return sealRecord{}, "", invalid
	}
	for index, image := range record.Images {
		file := image.File
		limit := int64(maxVirtualSize + maxVirtualSize/64)
		if index == 1 {
			limit = maxTemplate
		}
		if file.Reference < 16 || file.Reference >= 1<<48 || file.Sequence == 0 || file.Size < 4*mib || file.Size > limit ||
			file.Modified == 0 || file.Changed == 0 || file.Protection == [32]byte{} || image.SHA256 == [32]byte{} || image.Metadata == [32]byte{} {
			return sealRecord{}, "", invalid
		}
		for _, text := range []string{image.VirtualDisk, image.FileWrite, image.DataWrite} {
			if id, err := vhdx.ParseGUID(text); err != nil || id.IsZero() || id.String() != text {
				return sealRecord{}, "", invalid
			}
		}
	}
	return record, generation, nil
}

func authenticateBaseline(ctx context.Context, registered profile, files [3]chainSource) error {
	for index, digest := range [2][32]byte{registered.base, registered.blank} {
		fileIndex := index * 2
		if err := verifyDigest(ctx, files[fileIndex].Reader, files[fileIndex].Size, digest); err != nil {
			return fmt.Errorf("authenticate %s against the exact registration: %w", imageNames[fileIndex], err)
		}
	}
	return nil
}

func parseNTFSReference(info []byte) (ntfsReference, error) {
	parse := func(label string, width int) (uint64, bool) {
		line, err := ntfsField(info, label)
		fields := strings.Fields(line)
		if err != nil || len(fields) != 2 {
			return 0, false
		}
		value, err := strconv.ParseUint(fields[0], 10, width)
		return value, err == nil && fields[1] == fmt.Sprintf("(0x%x)", value)
	}
	number, numberOK := parse("Dumping Inode ", 48)
	sequence, sequenceOK := parse("MFT Record Seq. Numb.:", 16)
	if !numberOK || !sequenceOK || number < 16 || sequence == 0 {
		return ntfsReference{}, errors.New("cannot establish a unique NTFS file reference and sequence")
	}
	return ntfsReference{number, uint16(sequence)}, nil
}

func factoryDirectoryDigest(point string, systems []byte, readDescriptor func(string) ([]byte, error)) ([32]byte, error) {
	const systemsPath = "/" + cachelayout.Systems
	var hashes []byte
	for _, directory := range []string{"", "/CloudOS", systemsPath, factoryCachePath} {
		descriptor, err := readDescriptor(point + directory)
		if err != nil {
			return [32]byte{}, fmt.Errorf("WINCACHE%s: %w", directory, err)
		}
		if directory == systemsPath {
			if len(systems) == 0 || !bytes.Equal(descriptor, systems) {
				return [32]byte{}, errors.New("WINCACHE" + systemsPath + " must have the exact managed instance directory ACL")
			}
			continue
		}
		part := sumBytes(descriptor)
		hashes = append(hashes, part[:]...)
	}
	return sumBytes(hashes), nil
}

func factoryFileProtection(directories [32]byte, descriptor []byte) [32]byte {
	part := sumBytes(descriptor)
	return sumBytes(append(directories[:], part[:]...))
}

func checkWindowsReadOnly(sd []byte) error {
	invalid := errors.New("cannot prove Windows read-only protection for ordinary users (need trusted owner and a protected non-writable DACL)")
	const required = 0x8000 | 0x1000 | 0x0004
	if len(sd) < 20 || sd[0] != 1 || le.Uint16(sd[2:])&required != required {
		return invalid
	}
	owner, dacl := uint64(le.Uint32(sd[4:])), uint64(le.Uint32(sd[16:]))
	if owner < 20 || owner%4 != 0 || dacl < 20 || dacl%4 != 0 || owner >= uint64(len(sd)) || dacl+8 > uint64(len(sd)) {
		return invalid
	}
	sid, ok := windowsSID(sd[owner:])
	if !ok || !trustedWindowsSID(sid) || !(owner+uint64(len(sid)) <= dacl || dacl+uint64(le.Uint16(sd[dacl+2:])) <= owner) {
		return invalid
	}
	acl := sd[dacl:]
	size, count := int(le.Uint16(acl[2:])), int(le.Uint16(acl[4:]))
	if (acl[0] != 2 && acl[0] != 4) || size < 8 || size > len(acl) || count > (size-8)/16 {
		return invalid
	}
	const readOnly = 0x80000000 | 0x20000000 | 0x001200a9
	entries := acl[8:size]
	for range count {
		if len(entries) < 16 || (entries[0] != 0 && entries[0] != 1) || entries[1]&^byte(0x1f) != 0 {
			return invalid
		}
		length := int(le.Uint16(entries[2:]))
		if length < 16 || length > len(entries) {
			return invalid
		}
		member, ok := windowsSID(entries[8:length])
		if !ok || len(member) != length-8 || entries[0] == 0 && le.Uint32(entries[4:])&^uint32(readOnly) != 0 && !trustedWindowsSID(member) {
			return invalid
		}
		entries = entries[length:]
	}
	return nil
}

func CheckWindowsReadOnlyDescriptor(descriptor []byte) error {
	return checkWindowsReadOnly(descriptor)
}

func windowsSID(data []byte) ([]byte, bool) {
	if len(data) < 8 || data[0] != 1 || data[1] > 15 || 8+4*int(data[1]) > len(data) {
		return nil, false
	}
	return data[:8+4*int(data[1])], true
}

func trustedWindowsSID(sid []byte) bool {
	return bytes.Equal(sid, []byte{1, 1, 0, 0, 0, 0, 0, 5, 18, 0, 0, 0}) ||
		bytes.Equal(sid, []byte{1, 2, 0, 0, 0, 0, 0, 5, 32, 0, 0, 0, 32, 2, 0, 0})
}
