package runtime

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

const (
	importQCOW2V2HeaderSize = 72
	importQCOW2V3HeaderSize = 104

	importQCOW2ExtBackingFormat = 0xe2792aca
	importQCOW2ExtFeatureTable  = 0x6803f857
	importQCOW2ExtBitmaps       = 0x23852875
	importQCOW2ExtCrypto        = 0x0537be77
	importQCOW2ExtDataFile      = 0x44415441

	importQCOW2DirtyOrCorrupt  = 0b00011
	importQCOW2ExternalData    = 1 << 2
	importQCOW2Compression     = 1 << 3
	importQCOW2ExtendedL2      = 1 << 4
	importQCOW2LazyRefcounts   = 1 << 0
	importQCOW2BitmapAutoclear = 1 << 0
	importQCOW2RawData         = 1 << 1
)

func validateImportMediaQCOW2(ctx context.Context, filename string, runner imageCommandRunner) error {
	if err := ctx.Err(); err != nil {
		return importMediaStoreError("import-canceled", filename, err)
	}
	file, err := os.Open(filename)
	if err != nil {
		return importMediaStoreError("media-store-failed", filename, err)
	}
	headerErr := checkImportMediaQCOW2Header(file, filename)
	closeErr := file.Close()
	if headerErr != nil {
		return headerErr
	}
	if closeErr != nil {
		return importMediaStoreError("media-store-failed", filename, closeErr)
	}
	if err := ctx.Err(); err != nil {
		return importMediaStoreError("import-canceled", filename, err)
	}
	output, err := runner.Run(ctx, string(ToolQemuImg), "check", "-f", "qcow2", "--output=json", "--", filename)
	if contextErr := ctx.Err(); contextErr != nil {
		return importMediaStoreError("import-canceled", filename, contextErr)
	}
	if err != nil {
		return importMediaStoreError("command-failed", filename, err)
	}
	var check struct {
		Format      string `json:"format"`
		CheckErrors *int64 `json:"check-errors"`
		Corruptions int64  `json:"corruptions"`
		Leaks       int64  `json:"leaks"`
	}
	if err := json.Unmarshal(output, &check); err != nil {
		return importMediaStoreError("invalid-image", filename, err)
	}
	if check.Format != "qcow2" || check.CheckErrors == nil || *check.CheckErrors != 0 || check.Corruptions != 0 || check.Leaks != 0 {
		return importMediaStoreError("invalid-image", filename, errors.New("qcow2 health check did not report a clean image"))
	}
	return nil
}

func checkImportMediaQCOW2Header(file *os.File, filename string) error {
	badHeader := func(code, message string) error {
		return importMediaStoreError(code, filename, errors.New(message))
	}
	var header [importQCOW2V3HeaderSize]byte
	if _, err := file.ReadAt(header[:8], 0); err != nil {
		return importMediaStoreError("invalid-format", filename, importMediaHeaderReadError(err))
	}
	if string(header[:4]) != "QFI\xfb" {
		return badHeader("invalid-format", "source is not a QCOW2 image")
	}
	version := binary.BigEndian.Uint32(header[4:8])
	headerSize := importQCOW2V2HeaderSize
	switch version {
	case 2:
	case 3:
		headerSize = importQCOW2V3HeaderSize
	default:
		return badHeader("unsupported-image", "only QCOW2 versions 2 and 3 are supported")
	}
	if _, err := file.ReadAt(header[8:headerSize], 8); err != nil {
		return importMediaStoreError("invalid-image", filename, importMediaHeaderReadError(err))
	}
	if binary.BigEndian.Uint64(header[8:16]) != 0 || binary.BigEndian.Uint32(header[16:20]) != 0 {
		return badHeader("image-not-standalone", "QCOW2 backing files are not supported; import a standalone image")
	}
	clusterBits := binary.BigEndian.Uint32(header[20:24])
	virtualSize := binary.BigEndian.Uint64(header[24:32])
	if clusterBits < 9 || clusterBits > 21 || virtualSize == 0 || virtualSize > 1<<63-1 {
		return badHeader("invalid-image", "invalid QCOW2 cluster size or virtual disk size")
	}
	if binary.BigEndian.Uint32(header[32:36]) != 0 {
		return badHeader("unsupported-image", "encrypted QCOW2 images are not supported")
	}
	if version == 3 {
		incompatible := binary.BigEndian.Uint64(header[72:80])
		compatible := binary.BigEndian.Uint64(header[80:88])
		autoclear := binary.BigEndian.Uint64(header[88:96])
		if incompatible&importQCOW2ExternalData != 0 || autoclear&importQCOW2RawData != 0 {
			return badHeader("image-not-standalone", "QCOW2 external data files are not supported; import a standalone image")
		}
		if incompatible&importQCOW2DirtyOrCorrupt != 0 {
			return badHeader("invalid-image", "QCOW2 is marked dirty or corrupt")
		}
		if incompatible & ^uint64(importQCOW2Compression|importQCOW2ExtendedL2) != 0 ||
			compatible & ^uint64(importQCOW2LazyRefcounts) != 0 || autoclear & ^uint64(importQCOW2BitmapAutoclear) != 0 {
			return badHeader("unsupported-image", "QCOW2 contains unsupported feature bits")
		}
		headerSize = int(binary.BigEndian.Uint32(header[100:104]))
		if headerSize != importQCOW2V3HeaderSize && headerSize != importQCOW2V3HeaderSize+8 {
			return badHeader("invalid-image", "unexpected QCOW2 v3 header size")
		}
	}
	cluster := make([]byte, 1<<clusterBits)
	if _, err := file.ReadAt(cluster, 0); err != nil {
		return importMediaStoreError("invalid-image", filename, importMediaHeaderReadError(err))
	}
	for offset := headerSize; offset < len(cluster); {
		extension := binary.BigEndian.Uint32(cluster[offset : offset+4])
		length := uint64(binary.BigEndian.Uint32(cluster[offset+4 : offset+8]))
		padded := (length + 7) &^ uint64(7)
		if padded > uint64(len(cluster)-offset-8) || extension == 0 && length != 0 {
			return badHeader("invalid-image", "malformed QCOW2 header extension")
		}
		switch extension {
		case 0:
			return nil
		case importQCOW2ExtBackingFormat, importQCOW2ExtDataFile:
			return badHeader("image-not-standalone", "QCOW2 header references backing or external data")
		case importQCOW2ExtCrypto:
			return badHeader("unsupported-image", "encrypted QCOW2 images are not supported")
		case importQCOW2ExtFeatureTable, importQCOW2ExtBitmaps:
		default:
			return badHeader("unsupported-image", fmt.Sprintf("unknown QCOW2 header extension %#08x", extension))
		}
		offset += 8 + int(padded)
	}
	return nil
}

func importMediaHeaderReadError(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}
