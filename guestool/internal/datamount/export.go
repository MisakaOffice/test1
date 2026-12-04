package datamount

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strings"

	"clouddesktop/guestool/internal/vhdhandoff"
)

const activeRelativePath = `\CloudOS\Boot\active.vhdx`

type ExportRequest struct {
	SystemID, Version, Role, Name       string
	DiskGUID, CachePARTUUID, BaseSHA256 string
}

type ExportReceipt struct {
	Protocol      int    `json:"protocol"`
	SystemID      string `json:"system_id"`
	Version       string `json:"version"`
	Role          string `json:"role"`
	Name          string `json:"name"`
	CachePARTUUID string `json:"cache_partuuid"`
	ActiveSHA256  string `json:"active_sha256"`
	RawSHA256     string `json:"raw_sha256"`
	VirtualBytes  int64  `json:"virtual_bytes"`
}

func exportParent(request ExportRequest) (string, error) {
	if !safeComponent(request.SystemID) || !safeComponent(request.Version) || !safeComponent(request.Name) || request.Role != "admin" {
		return "", errors.New("export requires safe system, version and name components and role admin")
	}
	if !vhdhandoff.ValidUUID(request.DiskGUID) || !vhdhandoff.ValidUUID(request.CachePARTUUID) || request.DiskGUID == request.CachePARTUUID {
		return "", errors.New("export requires distinct lowercase GPT disk and cache partition GUIDs")
	}
	digest, err := hex.DecodeString(request.BaseSHA256)
	if err != nil || len(digest) != sha256.Size || strings.ToLower(request.BaseSHA256) != request.BaseSHA256 {
		return "", errors.New("export requires the expected lowercase parent SHA-256")
	}
	return `\CloudOS\Bases\` + request.SystemID + `\` + request.Version + `\base.vhdx`, nil
}

type rawResult struct {
	Bytes  int64
	SHA256 string
}

type contextReader struct {
	context context.Context
	reader  io.Reader
}

func (reader contextReader) Read(data []byte) (int, error) {
	if err := reader.context.Err(); err != nil {
		return 0, err
	}
	return reader.reader.Read(data)
}

func copyRaw(ctx context.Context, path string, size int64, source io.Reader, recheck func() error) (result rawResult, err error) {
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if size <= 0 {
		return result, errors.New("invalid raw export size")
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return result, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(path))
		}
	}()
	digest := sha256.New()
	result.Bytes, err = io.CopyBuffer(io.MultiWriter(file, digest), io.LimitReader(contextReader{ctx, source}, size), make([]byte, 1024*1024))
	if err == nil && result.Bytes != size {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		err = errors.Join(ctx.Err(), recheck())
	}
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return rawResult{}, err
	}
	result.SHA256 = hex.EncodeToString(digest.Sum(nil))
	return result, nil
}
