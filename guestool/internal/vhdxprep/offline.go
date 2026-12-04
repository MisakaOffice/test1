package vhdxprep

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

type OfflineReceipt struct {
	Protocol      int    `json:"protocol"`
	CachePartUUID string `json:"cache_partuuid"`
	ActivePath    string `json:"active_path"`
	ActiveSHA256  string `json:"active_sha256"`
}

type ExportReceipt struct {
	Protocol      int    `json:"protocol"`
	SystemID      string `json:"system_id"`
	Version       string `json:"version"`
	Role          string `json:"role"`
	Name          string `json:"name"`
	CachePartUUID string `json:"cache_partuuid"`
	ActiveSHA256  string `json:"active_sha256"`
	RawSHA256     string `json:"raw_sha256"`
	VirtualBytes  uint64 `json:"virtual_bytes"`
}

type offlineTarget interface {
	beginApply() error
	recheck() error
	activeHash(context.Context) (string, error)
	writeOfflineReceipt(OfflineReceipt) error
}

func approveOffline(ctx context.Context, config Config, target offlineTarget) (*OfflineReceipt, error) {
	if !config.Apply {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := target.beginApply(); err != nil {
		return nil, err
	}
	digest, err := target.activeHash(ctx)
	if err != nil {
		return nil, err
	}
	if !sumPattern.MatchString(digest) {
		return nil, errors.New("invalid active VHDX digest")
	}
	if err := target.recheck(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	receipt := OfflineReceipt{Protocol: 1, CachePartUUID: config.CachePartUUID, ActivePath: ActivePath, ActiveSHA256: digest}
	if err := target.writeOfflineReceipt(receipt); err != nil {
		return nil, err
	}
	return &receipt, nil
}

func streamHash(ctx context.Context, source io.Reader, dest io.Writer, limit uint64) (string, error) {
	return streamHashBuffer(ctx, source, dest, limit, make([]byte, 1<<20))
}

func streamHashBuffer(ctx context.Context, source io.Reader, dest io.Writer, limit uint64, buffer []byte) (string, error) {
	if limit == 0 || limit >= 1<<63 {
		return "", errors.New("invalid verified input size")
	}
	digest := sha256.New()
	for offset := uint64(0); offset < limit; {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		chunk := buffer[:min(uint64(len(buffer)), limit-offset)]
		count, err := io.ReadFull(source, chunk)
		if err != nil || count != len(chunk) {
			return "", fmt.Errorf("read %d of %d required bytes: %w", offset+uint64(count), limit, err)
		}
		if written, err := dest.Write(chunk); err != nil || written != count {
			return "", fmt.Errorf("write logical view at offset %d: %w", offset, errors.Join(err, io.ErrShortWrite))
		}
		digest.Write(chunk)
		offset += uint64(count)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}
