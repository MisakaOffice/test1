package vhdxprep

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

const exportRoot = `\CloudOS\Export`

func (target *windowsTarget) activeHash(ctx context.Context) (string, error) {
	if _, err := target.active.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	return streamHash(ctx, target.active, io.Discard, target.activeSize)
}

func (target *windowsTarget) writeOfflineReceipt(receipt OfflineReceipt) error {
	return writeJSON(volumePath(target.cache.volumeName, OfflineReceiptPath), receipt)
}

func (target *windowsTarget) exportPath() string { return exportRoot + `\` + target.config.ExportName }

func diskReadBuffer() []byte {
	const sectorAlignment, size = 4096, 1 << 20
	buffer := make([]byte, size+sectorAlignment-1)
	offset := -uintptr(unsafe.Pointer(&buffer[0])) & (sectorAlignment - 1)
	return buffer[offset : offset+size]
}

func (target *windowsTarget) checkExportBudget() error {
	var free uint64
	ok, _, err := kernel.NewProc("GetDiskFreeSpaceExW").Call(uintptr(unsafe.Pointer(utf16Ptr(target.cache.guidRoot))), uintptr(unsafe.Pointer(&free)), 0, 0)
	if ok == 0 {
		return fmt.Errorf("measure free WINCACHE space: %w", err)
	}
	reserve := target.config.ExportReserveBytes
	const metadataSlack = 16 << 20
	if free < reserve || free-reserve < metadataSlack || target.logicalSize > free-reserve-metadataSlack {
		return fmt.Errorf("WINCACHE has %d free bytes, insufficient for a %d-byte raw view, metadata and a %d-byte reserve", free, target.logicalSize, reserve)
	}
	return nil
}

func (target *windowsTarget) checkNewExport(createRoot bool) error {
	cache := target.cache.volumeName
	root, err := checkedTree(cache, exportRoot, true, false, fileReadAttrs, fileShare, nil)
	if missing(err) && !createRoot {
		return nil
	}
	if missing(err) && createRoot {
		if err := os.Mkdir(volumePath(cache, exportRoot), 0700); err != nil {
			return fmt.Errorf("create WINCACHE export root: %w", err)
		}
		root, err = checkedTree(cache, exportRoot, true, false, fileReadAttrs, fileShare, nil)
	}
	if err != nil {
		return err
	}
	if createRoot {
		target.pin(root)
	} else {
		defer root.close()
	}
	absent, err := expectAbsent(cache, target.exportPath())
	if err != nil {
		return err
	}
	if !absent {
		return errors.New("export requires a new directory and will not overwrite an existing export")
	}
	return nil
}

func (target *windowsTarget) export(ctx context.Context) (*ExportReceipt, error) {
	if err := target.checkNewExport(false); err != nil {
		return nil, err
	}
	if err := target.checkExportBudget(); err != nil || !target.config.Apply {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := target.beginApply(); err != nil {
		return nil, err
	}
	activeSum, err := target.activeHash(ctx)
	if err != nil {
		return nil, err
	}
	if err := target.recheck(); err != nil {
		return nil, err
	}
	if err := target.checkExportBudget(); err != nil {
		return nil, err
	}
	if err := target.checkNewExport(true); err != nil {
		return nil, err
	}
	cache, export := target.cache.volumeName, target.exportPath()
	if err := os.Mkdir(volumePath(cache, export), 0700); err != nil {
		return nil, err
	}
	directory, err := checkedTree(cache, export, true, false, fileReadAttrs, fileShare, nil)
	if err != nil {
		return nil, err
	}
	defer directory.close()
	path := volumePath(cache, export+`\view.raw`)
	handle, err := openHandle(path, syscall.GENERIC_WRITE, 0, syscall.CREATE_NEW, syscall.FILE_FLAG_OPEN_REPARSE_POINT)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(handle), path)
	defer file.Close()
	actual, err := finalPath(handle)
	if err != nil || !strings.EqualFold(actual, path) {
		return nil, fmt.Errorf("cannot verify export output path: %v", err)
	}
	viewSum, err := streamHashBuffer(ctx, target.logical, file, target.logicalSize, diskReadBuffer())
	if err == nil {
		err = file.Sync()
	}
	if err != nil {
		return nil, fmt.Errorf("incomplete export; no receipt was issued for %s: %w", target.config.ExportName, err)
	}
	if err := target.recheck(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	receipt := ExportReceipt{Protocol: 1, SystemID: target.config.SystemID, Version: target.config.SourceVersion, Role: target.config.ExportRole,
		Name: target.config.ExportName, CachePartUUID: target.config.CachePartUUID, ActiveSHA256: activeSum,
		RawSHA256: viewSum, VirtualBytes: target.logicalSize}
	if err := writeJSON(volumePath(cache, export+`\receipt.json`), receipt); err != nil {
		return nil, err
	}
	return &receipt, nil
}
