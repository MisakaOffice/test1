package desktopvolume

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"clouddesktop/cloudos/core/internal/desktop/snapshotprogress"
)

const reserveBytes = 1 << 30

var ErrRepositorySpace = errors.New("insufficient snapshot repository space")

type spaceWriter struct {
	io.Writer
	available func() (uint64, error)
}

func (output spaceWriter) check(want uint64) error {
	available, err := output.available()
	if err != nil {
		return fmt.Errorf("check repository free space: %w", err)
	}
	if available < reserveBytes || want > available-reserveBytes {
		return fmt.Errorf("%w: %d bytes available, %d bytes to write, and a 1 GiB reserve", ErrRepositorySpace, available, want)
	}
	return nil
}

func (output spaceWriter) Write(data []byte) (int, error) {
	if err := output.check(uint64(len(data))); err != nil {
		return 0, err
	}
	return output.Writer.Write(data)
}

type ntfsIdentity struct {
	Size       int64
	SectorSize uint32
	BootHash   [32]byte
	BackupHash [32]byte
}

func readNTFS(input io.ReaderAt, size int64, sector uint32) (ntfsIdentity, error) {
	var boot [512]byte
	if _, err := input.ReadAt(boot[:], 0); err != nil {
		return ntfsIdentity{}, fmt.Errorf("read NTFS boot sector: %w", err)
	}
	if !powerOfTwo(uint64(sector)) || sector < 512 || sector > 4096 || size < int64(sector)*2 || size%int64(sector) != 0 ||
		string(boot[3:11]) != "NTFS    " || uint32(binary.LittleEndian.Uint16(boot[11:])) != sector || boot[510] != 0x55 || boot[511] != 0xaa {
		return ntfsIdentity{}, errors.New("registered C: does not have a valid NTFS boot sector and matching geometry")
	}
	cluster := uint64(boot[13])
	if cluster >= 240 && cluster <= 253 {
		cluster = 1 << (256 - cluster)
	}
	sectors := binary.LittleEndian.Uint64(boot[40:])
	capacity := uint64(size / int64(sector))
	mft, mirror, serial := binary.LittleEndian.Uint64(boot[48:]), binary.LittleEndian.Uint64(boot[56:]), binary.LittleEndian.Uint64(boot[72:])
	if !powerOfTwo(cluster) || cluster*uint64(sector) > 2<<20 || (sectors != capacity && sectors != capacity-1) ||
		mft == 0 || mirror == 0 || mft == mirror || mft >= sectors/cluster || mirror >= sectors/cluster || serial == 0 {
		return ntfsIdentity{}, errors.New("invalid NTFS geometry, MFT locations, or volume serial")
	}
	var backup [512]byte
	if _, err := input.ReadAt(backup[:], size-int64(sector)); err != nil {
		return ntfsIdentity{}, fmt.Errorf("read backup NTFS boot sector: %w", err)
	}
	if string(backup[3:84]) != string(boot[3:84]) || backup[510] != 0x55 || backup[511] != 0xaa {
		return ntfsIdentity{}, errors.New("NTFS backup boot sector does not match the primary geometry and serial")
	}
	return ntfsIdentity{size, sector, sha256.Sum256(boot[:]), sha256.Sum256(backup[:])}, nil
}

func powerOfTwo(value uint64) bool { return value != 0 && value&(value-1) == 0 }

func copyBounded(ctx context.Context, output io.Writer, input io.Reader, size int64) (int64, error) {
	if size < 0 {
		return 0, errors.New("invalid negative stream size")
	}
	buffer := make([]byte, min(size, 1<<20))
	var total int64
	for total < size {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		chunk := buffer[:min(int64(len(buffer)), size-total)]
		if _, err := io.ReadFull(input, chunk); err != nil {
			return total, err
		}
		count, err := output.Write(chunk)
		total += int64(count)
		if err != nil {
			return total, err
		}
		if count != len(chunk) {
			return total, io.ErrShortWrite
		}
	}
	return total, ctx.Err()
}

func captureRaw(ctx context.Context, output io.Writer, input io.Reader, size int64, report func(done, total int64), finish func() error) error {
	buffer := bufio.NewWriterSize(output, 256<<10)
	compressed, err := gzip.NewWriterLevel(buffer, gzip.BestSpeed)
	if err != nil {
		return err
	}
	if _, err := copyBounded(ctx, snapshotprogress.Track(compressed, size, report), input, size); err != nil {
		return err
	}
	if err := compressed.Close(); err != nil {
		return err
	}
	if err := buffer.Flush(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if finish != nil {
		if err := finish(); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if report != nil && size > 0 {
		report(size, size)
	}
	return ctx.Err()
}

func validateSnapshot(ctx context.Context, input io.Reader, expectedSHA string, identity ntfsIdentity) ([32]byte, error) {
	return validateSnapshotObserved(ctx, input, expectedSHA, identity, nil)
}

func validateSnapshotObserved(ctx context.Context, input io.Reader, expectedSHA string, identity ntfsIdentity, report func(done, total int64)) ([32]byte, error) {
	var digest [32]byte
	want, err := hex.DecodeString(expectedSHA)
	if err != nil || len(want) != sha256.Size {
		return digest, errors.New("expected SHA-256 of the gzip file is required")
	}
	compressedHash := sha256.New()
	sectors := bootSectors{backupOffset: identity.Size - int64(identity.SectorSize)}
	rawHash := sha256.New()
	output := snapshotprogress.Track(io.MultiWriter(&sectors, rawHash), identity.Size, report)
	if err := decodeSnapshot(ctx, output, io.TeeReader(input, compressedHash), identity.Size); err != nil {
		return digest, err
	}
	if !strings.EqualFold(hex.EncodeToString(compressedHash.Sum(nil)), expectedSHA) {
		return digest, errors.New("snapshot gzip SHA-256 mismatch")
	}
	current, err := readNTFS(&sectors, identity.Size, identity.SectorSize)
	if err != nil || current != identity {
		return digest, errors.New("snapshot NTFS boot identity differs from registered C:")
	}
	copy(digest[:], rawHash.Sum(nil))
	return digest, ctx.Err()
}

type bootSectors struct {
	offset, backupOffset int64
	primary, backup      [512]byte
}

func (sectors *bootSectors) Write(data []byte) (int, error) {
	for _, region := range []struct {
		start int64
		dst   []byte
	}{{0, sectors.primary[:]}, {sectors.backupOffset, sectors.backup[:]}} {
		start := max(region.start, sectors.offset)
		end := min(region.start+int64(len(region.dst)), sectors.offset+int64(len(data)))
		if start < end {
			copy(region.dst[start-region.start:end-region.start], data[start-sectors.offset:end-sectors.offset])
		}
	}
	sectors.offset += int64(len(data))
	return len(data), nil
}

func (sectors *bootSectors) ReadAt(data []byte, offset int64) (int, error) {
	var count int
	switch offset {
	case 0:
		count = copy(data, sectors.primary[:])
	case sectors.backupOffset:
		count = copy(data, sectors.backup[:])
	}
	if count != len(data) {
		return count, io.EOF
	}
	return count, nil
}

func applySnapshot(ctx context.Context, target io.Writer, input io.Reader, size int64, expected [32]byte) error {
	actual := sha256.New()
	if err := decodeSnapshot(ctx, io.MultiWriter(target, actual), input, size); err != nil {
		return err
	}
	if string(actual.Sum(nil)) != string(expected[:]) {
		return errors.New("snapshot contents changed during restoration")
	}
	return nil
}

func decodeSnapshot(ctx context.Context, output io.Writer, input io.Reader, size int64) error {
	buffer := bufio.NewReader(input)
	decoded, err := gzip.NewReader(buffer)
	if err != nil {
		return fmt.Errorf("invalid snapshot gzip header: %w", err)
	}
	defer decoded.Close()
	decoded.Multistream(false)
	if _, err := copyBounded(ctx, output, decoded, size); err != nil {
		return fmt.Errorf("decode snapshot: %w", err)
	}
	if _, err := io.ReadFull(decoded, make([]byte, 1)); err != io.EOF {
		return fmt.Errorf("snapshot has an invalid gzip trailer or exceeds registered C: size: %v", err)
	}
	if _, err := buffer.Peek(1); err != io.EOF {
		return errors.New("snapshot must contain exactly one gzip member and no trailing data")
	}
	return ctx.Err()
}
