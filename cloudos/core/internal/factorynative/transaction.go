package factorynative

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"clouddesktop/cloudos/core/internal/vhdx"
)

const restoreIntent = ".cloudos-factory-restore.pending"

func restoreIdle(root *os.Root) error {
	if _, err := root.Lstat(restoreIntent); !errors.Is(err, fs.ErrNotExist) {
		return errors.New("unfinished or unreadable factory restore intent; inspect the active, staged and recovery files offline")
	}
	return nil
}

func sameSnapshot(before, after os.FileInfo) bool {
	return after != nil && before != nil && after.Mode().IsRegular() && os.SameFile(before, after) &&
		before.Size() == after.Size() && before.ModTime().Equal(after.ModTime()) && before.Mode() == after.Mode()
}

func requireSnapshot(root *os.Root, path string, before os.FileInfo) error {
	after, err := root.Lstat(path)
	if err != nil || !sameSnapshot(before, after) {
		return fmt.Errorf("%s identity or metadata changed: %v", path, err)
	}
	return nil
}

func replaceActive(ctx context.Context, root *os.Root, old os.FileInfo, template io.ReaderAt, size int64, hash [sha256.Size]byte, flush func() error) (recovery string, result error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := restoreIdle(root); err != nil {
		return "", err
	}
	if err := requireSnapshot(root, activeName, old); err != nil {
		return "", err
	}
	if size <= 0 || size > maxTemplate {
		return "", errors.New("invalid blank template size")
	}
	id, err := vhdx.NewGUID()
	if err != nil {
		return "", err
	}
	backup := "recovery-" + strings.ToLower(id.String()) + ".vhdx"
	stage := "restore-" + strings.ToLower(id.String()) + ".vhdx.new"
	intent, err := root.OpenFile(restoreIntent, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer func() {
		if result != nil {
			result = fmt.Errorf("restore intent %s retained (recovery %s, stage %s): %w", restoreIntent, backup, stage, result)
		}
	}()
	record := struct {
		Recovery string `json:"recovery"`
		Stage    string `json:"stage"`
	}{backup, stage}
	if err := errors.Join(json.NewEncoder(intent).Encode(record), intent.Sync(), intent.Close()); err != nil {
		return "", err
	}
	if err := flush(); err != nil {
		return "", fmt.Errorf("persist restore intent: %w", err)
	}
	output, err := root.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	target := struct{ io.Writer }{output}
	count, copyErr := io.CopyBuffer(target, contextualReader{ctx, io.NewSectionReader(template, 0, size)}, make([]byte, min(size, mib)))
	if err := errors.Join(copyErr, output.Sync(), output.Close()); err != nil || count != size {
		return "", fmt.Errorf("stage blank VHDX (wrote %d of %d bytes): %v", count, size, err)
	}
	staged, err := verifyReplacement(ctx, root, stage, size, hash)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := requireSnapshot(root, activeName, old); err != nil {
		return "", err
	}
	if err := root.Link(activeName, backup); err != nil {
		return "", fmt.Errorf("could not preserve the original child; active name was not replaced: %w", err)
	}
	if err := requireSnapshot(root, backup, old); err != nil {
		return "", err
	}
	if err := flush(); err != nil {
		return "", fmt.Errorf("persist old child link before replacement: %w", err)
	}
	if err := errors.Join(requireSnapshot(root, activeName, old), requireSnapshot(root, stage, staged)); err != nil {
		return "", err
	}
	if err := root.Rename(stage, activeName); err != nil {
		return "", fmt.Errorf("replace active name: %w", err)
	}
	if err := flush(); err != nil {
		return "", fmt.Errorf("persist replacement: %w", err)
	}
	installed, err := verifyReplacement(ctx, root, activeName, size, hash)
	if err != nil || !sameSnapshot(staged, installed) {
		return "", fmt.Errorf("installed child does not match verified staging identity and bytes: %v", err)
	}
	if err := requireSnapshot(root, backup, old); err != nil {
		return "", err
	}
	if err := root.Remove(restoreIntent); err != nil {
		return "", err
	}
	if err := flush(); err != nil {
		return "", fmt.Errorf("could not confirm final restore durability (recovery %s): %w", backup, err)
	}
	return backup, nil
}

func verifyReplacement(ctx context.Context, root *os.Root, name string, size int64, hash [sha256.Size]byte) (os.FileInfo, error) {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() != size {
		return nil, fmt.Errorf("%s is not the expected regular file: %v", name, err)
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	actual, err := file.Stat()
	if err != nil || !sameSnapshot(info, actual) {
		return nil, errors.Join(fmt.Errorf("%s changed during verification: %v", name, err), file.Close())
	}
	return info, errors.Join(verifyDigest(ctx, file, size, hash), file.Close())
}
