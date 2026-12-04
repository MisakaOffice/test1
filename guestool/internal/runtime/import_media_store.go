package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const importMediaImageFile = "image.qcow2"

type importMediaFileOpener func(context.Context, string, string, func(*os.File) error) error

func ImportMediaImage(ctx context.Context, deviceID, relativePath, systemsDir string) (SystemRecord, error) {
	return importMediaImage(ctx, deviceID, relativePath, systemsDir, WithImportMediaFile, imageRunner)
}

func enoughForImport(free, size, reserve uint64) bool {
	return size > 0 && free >= reserve && free-reserve >= size
}

func ImportMediaWithBudget(ctx context.Context, deviceID, relativePath, systemsDir string, reserve uint64, available func(string) (uint64, error)) (SystemRecord, error) {
	open := func(ctx context.Context, id, path string, consume func(*os.File) error) error {
		return WithImportMediaFile(ctx, id, path, func(file *os.File) error {
			st, err := file.Stat()
			if err != nil {
				return err
			}
			free, err := available(systemsDir)
			if err != nil {
				return err
			}
			if st.Size() <= 0 || !enoughForImport(free, uint64(st.Size()), reserve) {
				return errors.New("仓库可用空间不足或会侵占 CloudOS 的系统预留；请使用已登记的外部仓库。")
			}
			return consume(file)
		})
	}
	return importMediaImage(ctx, deviceID, relativePath, systemsDir, open, imageRunner)
}

func importMediaImage(ctx context.Context, deviceID, relativePath, systemsDir string, open importMediaFileOpener, runner imageCommandRunner) (_ SystemRecord, retErr error) {
	if deviceID == "" || relativePath == "" || systemsDir == "" {
		return SystemRecord{}, importMediaStoreError("invalid-request", "", errors.New("device ID, image path, and systems directory are required"))
	}
	if err := ctx.Err(); err != nil {
		return SystemRecord{}, importMediaStoreError("import-canceled", "", err)
	}
	systemsDir, err := filepath.Abs(systemsDir)
	if err != nil {
		return SystemRecord{}, importMediaStoreError("invalid-request", "", err)
	}
	if err := os.MkdirAll(systemsDir, 0o755); err != nil {
		return SystemRecord{}, importMediaStoreError("media-store-failed", systemsDir, err)
	}
	workspace, err := os.MkdirTemp(systemsDir, ".media-import-")
	if err != nil {
		return SystemRecord{}, importMediaStoreError("media-store-failed", systemsDir, err)
	}
	committed := false
	defer func() {
		if err := os.RemoveAll(workspace); err != nil && !committed {
			retErr = errors.Join(retErr, importMediaStoreError("media-store-cleanup-failed", workspace, err))
		}
	}()
	stagedDir := filepath.Join(workspace, "system")
	if err := os.Mkdir(stagedDir, 0o755); err != nil {
		return SystemRecord{}, importMediaStoreError("media-store-failed", stagedDir, err)
	}
	stagedImage := filepath.Join(stagedDir, importMediaImageFile)
	var digest string
	err = open(ctx, deviceID, relativePath, func(source *os.File) error {
		var copyErr error
		digest, copyErr = stageImportMediaImage(ctx, source, relativePath, stagedImage)
		return copyErr
	})
	if err != nil {
		return SystemRecord{}, importMediaStoreError("media-copy-failed", relativePath, err)
	}
	if err := validateImportMediaQCOW2(ctx, stagedImage, runner); err != nil {
		return SystemRecord{}, err
	}
	baseName := path.Base(relativePath)
	id := "media-" + digest
	finalDir := filepath.Join(systemsDir, id)
	record := SystemRecord{
		ID:                  id,
		Name:                strings.TrimSuffix(baseName, path.Ext(baseName)),
		OSType:              "windows",
		BootMode:            "UEFI",
		MaterializationMode: "disk",
		ImagePath:           filepath.Join(finalDir, importMediaImageFile),
		SHA256:              digest,
		ImportedAt:          time.Now().UTC().Format(time.RFC3339Nano),
	}
	if record.Name == "" {
		record.Name = baseName
	}
	metadata, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return SystemRecord{}, importMediaStoreError("media-store-failed", stagedDir, err)
	}
	if err := writeFileAtomic(filepath.Join(stagedDir, "system.json"), append(metadata, '\n')); err != nil {
		return SystemRecord{}, importMediaStoreError("media-store-failed", stagedDir, err)
	}
	if err := ctx.Err(); err != nil {
		return SystemRecord{}, importMediaStoreError("import-canceled", relativePath, err)
	}
	if err := publishImportMediaDirectory(stagedDir, finalDir); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return SystemRecord{}, importMediaStoreError("media-publish-failed", finalDir, err)
		}
		existing, err := existingImportMediaSystem(ctx, finalDir, record)
		if err != nil {
			return SystemRecord{}, importMediaStoreError("system-conflict", finalDir, err)
		}
		return existing, nil
	}
	committed = true
	return record, nil
}

func stageImportMediaImage(ctx context.Context, source *os.File, relativePath, destination string) (_ string, retErr error) {
	info, err := source.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 {
		return "", importMediaStoreError("invalid-image", relativePath, errors.New("source must be a non-empty regular file"))
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := checkImportMediaQCOW2Header(source, relativePath); err != nil {
		return "", err
	}
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer func() { retErr = errors.Join(retErr, output.Close()) }()
	digest, err := copyImportMediaStream(ctx, output, source, info.Size())
	if err != nil {
		return "", err
	}
	after, err := source.Stat()
	if err != nil {
		return "", err
	}
	if after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
		return "", importMediaStoreError("media-image-changed", relativePath, errors.New("source changed while copying"))
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := output.Sync(); err != nil {
		return "", err
	}
	return digest, ctx.Err()
}

func copyImportMediaStream(ctx context.Context, dst io.Writer, src io.Reader, size int64) (string, error) {
	digest := sha256.New()
	buffer := make([]byte, 256*1024)
	for remaining := size; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		read, readErr := src.Read(buffer[:min(int64(len(buffer)), remaining)])
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if readErr != nil && readErr != io.EOF {
			return "", readErr
		}
		if read == 0 || readErr == io.EOF && int64(read) < remaining {
			return "", io.ErrUnexpectedEOF
		}
		written, err := dst.Write(buffer[:read])
		if err != nil {
			return "", err
		}
		if written != read {
			return "", io.ErrShortWrite
		}
		_, _ = digest.Write(buffer[:read])
		remaining -= int64(read)
	}
	return hex.EncodeToString(digest.Sum(nil)), ctx.Err()
}

func existingImportMediaSystem(ctx context.Context, dir string, expected SystemRecord) (SystemRecord, error) {
	var record SystemRecord
	info, err := os.Lstat(dir)
	if err != nil {
		return record, err
	}
	if !info.IsDir() {
		return record, errors.New("destination is not a system directory")
	}
	metadataPath := filepath.Join(dir, "system.json")
	for _, filename := range []string{metadataPath, expected.ImagePath} {
		info, err := os.Lstat(filename)
		if err != nil {
			return record, err
		}
		if !info.Mode().IsRegular() {
			return record, fmt.Errorf("%s is not a regular system file", filepath.Base(filename))
		}
	}
	data, err := os.ReadFile(metadataPath)
	if err != nil {
		return record, err
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return SystemRecord{}, err
	}
	if record.ID != expected.ID || record.SHA256 != expected.SHA256 || record.ImagePath != expected.ImagePath {
		return SystemRecord{}, errors.New("destination already exists with different metadata")
	}
	image, err := os.Open(expected.ImagePath)
	if err != nil {
		return SystemRecord{}, err
	}
	defer image.Close()
	info, err = image.Stat()
	if err != nil {
		return SystemRecord{}, err
	}
	digest, err := copyImportMediaStream(ctx, io.Discard, image, info.Size())
	if err != nil {
		return SystemRecord{}, err
	}
	if digest != expected.SHA256 {
		return SystemRecord{}, errors.New("existing system image does not match its checksum")
	}
	return record, nil
}

func importMediaStoreError(code, path string, err error) error {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		code = "import-canceled"
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT), importMediaPlatformDiskFull(err):
		code = "insufficient-space"
	case code == "media-copy-failed" && errors.Is(err, io.ErrUnexpectedEOF):
		code = "media-short-read"
	default:
		var existing *Error
		if errors.As(err, &existing) {
			return err
		}
		if errors.Is(err, ErrInvalidArgument) {
			code = "invalid-request"
		}
	}
	return &Error{Code: code, Operation: "import media image", Path: path, Err: err}
}
