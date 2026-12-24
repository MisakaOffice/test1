package linuxboot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"clouddesktop/cloudos/core/internal/linuxroot"
)

type FileReceipt struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// DigestMemo lets a caller skip re-hashing a pinned file whose full SHA-256
// already matched while its observed identity (device, inode, size, mtime,
// ctime) is unchanged. Known must bind the receipt and the observed identity.
// Remember is called only after a full digest matched; it must ignore the
// result unless before and after carry the same identity.
type DigestMemo interface {
	Known(name string, receipt FileReceipt, info os.FileInfo) bool
	Remember(name string, receipt FileReceipt, before, after os.FileInfo)
}

func VerifyPublishedFiles(ctx context.Context, manifest Manifest, pool Pool, receipts map[string]FileReceipt, pinned map[string]*os.File) error {
	return verifyPublishedFiles(ctx, manifest, pool, receipts, pinned, false, nil)
}

func VerifyPublishedFilesMemo(ctx context.Context, manifest Manifest, pool Pool, receipts map[string]FileReceipt, pinned map[string]*os.File, memo DigestMemo) error {
	return verifyPublishedFiles(ctx, manifest, pool, receipts, pinned, false, memo)
}

func PreflightPublishedFiles(ctx context.Context, manifest Manifest, pool Pool, receipts map[string]FileReceipt, pinned map[string]*os.File) error {
	return verifyPublishedFiles(ctx, manifest, pool, receipts, pinned, true, nil)
}

func verifyPublishedFiles(ctx context.Context, manifest Manifest, pool Pool, receipts map[string]FileReceipt, pinned map[string]*os.File, preflight bool, memo DigestMemo) error {
	if err := Validate(manifest, pool); err != nil {
		return err
	}
	if len(receipts) != len(manifest.Files) || len(pinned) != len(manifest.Files) {
		return errors.New("incomplete Linux publication or unexpected artifacts")
	}
	seen := make([]os.FileInfo, 0, len(pinned))
	buffer := make([]byte, 1<<20)
	for _, name := range manifest.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		file, receipt := pinned[name], receipts[name]
		digest, err := hex.DecodeString(receipt.SHA256)
		if err != nil || len(digest) != sha256.Size || hex.EncodeToString(digest) != receipt.SHA256 || file == nil || receipt.Size <= 0 {
			return fmt.Errorf("invalid Linux receipt or missing handle: %s", name)
		}
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() != receipt.Size {
			return fmt.Errorf("invalid Linux file: %s", name)
		}
		for _, previous := range seen {
			if os.SameFile(previous, info) {
				return errors.New("Linux publication contains aliased files")
			}
		}
		seen = append(seen, info)
		hashed := false
		if preflight && strings.HasSuffix(name, "/root.ext4") {
			if err := linuxroot.CheckCleanExt4(file); err != nil {
				return fmt.Errorf("Linux 根盘状态异常 %s：%w", name, err)
			}
		} else if memo == nil || !memo.Known(name, receipt, info) {
			if err := verifyDigest(ctx, file, name, receipt, buffer); err != nil {
				return err
			}
			hashed = true
		}
		after, err := file.Stat()
		if err != nil || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
			return fmt.Errorf("Linux publication no longer matches its receipt: %s", name)
		}
		if hashed && memo != nil {
			memo.Remember(name, receipt, info, after)
		}
	}
	return ctx.Err()
}

func verifyDigest(ctx context.Context, file *os.File, name string, receipt FileReceipt, buffer []byte) error {
	hash := sha256.New()
	for offset := int64(0); offset < receipt.Size; {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk := buffer[:min(int64(len(buffer)), receipt.Size-offset)]
		count, err := file.ReadAt(chunk, offset)
		if count != len(chunk) || (err != nil && err != io.EOF) {
			return fmt.Errorf("read Linux artifact %s: %w", name, errors.Join(io.ErrUnexpectedEOF, err))
		}
		hash.Write(chunk)
		offset += int64(count)
	}
	if hex.EncodeToString(hash.Sum(nil)) != receipt.SHA256 {
		return fmt.Errorf("Linux publication no longer matches its receipt: %s", name)
	}
	return nil
}
