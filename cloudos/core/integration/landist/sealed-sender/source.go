package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/imagerelease"
)

const maxDescriptor = 512 << 10

var errSenderOnly = errors.New("sealed QA sender cannot receive, install, or register a release")

type region struct {
	Path   string `json:"path"`
	Offset int64  `json:"offset"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type descriptor struct {
	SystemID string                `json:"systemID"`
	V0       region                `json:"v0"`
	V1       *region               `json:"v1,omitempty"`
	Release  *imagerelease.History `json:"release,omitempty"`
}

func readDescriptor(input io.Reader) (descriptor, error) {
	var spec descriptor
	limited := &io.LimitedReader{R: input, N: maxDescriptor + 1}
	decoder := json.NewDecoder(limited)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&spec); err != nil {
		return spec, err
	}
	if _, err := decoder.Token(); err != io.EOF || limited.N == 0 {
		return spec, errors.New("source descriptor is oversized or has trailing data")
	}
	return spec, nil
}

func openRegion(spec region) (imagebundle.Source, *os.File, error) {
	var source imagebundle.Source
	if !filepath.IsAbs(spec.Path) || spec.Offset < 0 || spec.Offset%512 != 0 || spec.Size <= 0 || spec.Size%512 != 0 || spec.Size > imagebundle.MaxMemberSize {
		return source, nil, errors.New("source region needs an absolute regular-file path and a bounded sector-aligned span")
	}
	before, err := os.Lstat(spec.Path)
	if err != nil {
		return source, nil, err
	}
	if !before.Mode().IsRegular() || spec.Offset > before.Size() || spec.Size > before.Size()-spec.Offset {
		return source, nil, errors.New("source region exceeds the regular file or names a link")
	}
	file, err := os.Open(spec.Path)
	if err != nil {
		return source, nil, err
	}
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) || !after.Mode().IsRegular() || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		file.Close()
		return source, nil, errors.New("source changed while opening")
	}
	return imagebundle.Source{Reader: io.NewSectionReader(file, spec.Offset, spec.Size), Size: spec.Size, SHA256: spec.SHA256}, file, nil
}

type sealedBackend struct {
	request  imagebundle.ExportRequest
	manifest imagebundle.Manifest
	files    []*os.File
}

func openBackend(ctx context.Context, spec descriptor) (_ *sealedBackend, resultErr error) {
	return openBackendWithBlockV0(ctx, spec, false, nil)
}

type emitReadProgress func(phase string, completed, total int64, elapsed time.Duration) error

type progressReader struct {
	mu                sync.Mutex
	input             io.ReaderAt
	emit              emitReadProgress
	phase             string
	total, completed  int64
	started, reported time.Time
}

func monitorReads(input io.ReaderAt, total int64, phase string, emit emitReadProgress) (*progressReader, error) {
	now := time.Now()
	reader := &progressReader{input: input, emit: emit, phase: phase, total: total, started: now, reported: now}
	return reader, emit(phase, 0, total, 0)
}

func (reader *progressReader) ReadAt(output []byte, offset int64) (int, error) {
	count, err := reader.input.ReadAt(output, offset)
	reader.mu.Lock()
	defer reader.mu.Unlock()
	if offset != reader.completed || offset >= reader.total || count <= 0 || int64(count) > reader.total-offset {
		return count, err
	}
	reader.completed += int64(count)
	now := time.Now()
	if reader.completed == reader.total || now.Sub(reader.reported) >= 15*time.Second {
		reader.reported = now
		if progressErr := reader.emit(reader.phase, reader.completed, reader.total, now.Sub(reader.started)); progressErr != nil {
			return count, progressErr
		}
	}
	return count, err
}

func openBackendWithBlockV0(ctx context.Context, spec descriptor, readonlyBlock bool, emit emitReadProgress) (_ *sealedBackend, resultErr error) {
	if !imagerelease.ValidSystemID(spec.SystemID) || (spec.V1 == nil) != (spec.Release == nil) {
		return nil, errors.New("provide a registered system and, for V1, its original release history")
	}
	backend := &sealedBackend{request: imagebundle.ExportRequest{SystemID: spec.SystemID, DefaultSlot: imagebundle.SlotV0}}
	defer func() {
		if resultErr != nil {
			backend.close()
		}
	}()
	if readonlyBlock && spec.V1 != nil {
		return nil, errors.New("read-only block input supports V0-only QA")
	}
	openBase := openRegion
	if readonlyBlock {
		openBase = openReadonlyBlock
	}
	base, file, err := openBase(spec.V0)
	if err != nil {
		return nil, fmt.Errorf("V0: %w", err)
	}
	backend.request.V0 = base
	backend.files = append(backend.files, file)
	if spec.V1 != nil {
		child, file, err := openRegion(*spec.V1)
		if err != nil {
			return nil, fmt.Errorf("V1: %w", err)
		}
		backend.files = append(backend.files, file)
		backend.request.DefaultSlot, backend.request.V1, backend.request.Release = imagebundle.SlotV1, &child, spec.Release
	}
	backend.manifest, err = imagebundle.DescribeSealed(ctx, backend.request)
	if err != nil {
		return nil, err
	}
	if readonlyBlock {
		started := time.Now()
		hash := sha256.New()
		input := base.Reader
		if emit != nil {
			input, err = monitorReads(input, base.Size, "guest-hash", emit)
			if err != nil {
				return nil, err
			}
		}
		source := io.NewSectionReader(input, 0, base.Size)
		buffer := make([]byte, 4<<20)
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			count, err := source.Read(buffer)
			_, _ = hash.Write(buffer[:count])
			if errors.Is(err, io.EOF) {
				if position, _ := source.Seek(0, io.SeekCurrent); position != base.Size || fmt.Sprintf("%x", hash.Sum(nil)) != base.SHA256 {
					return nil, errors.New("read-only V0 block digest or length differs from its authorized seal")
				}
				break
			}
			if err != nil {
				return nil, err
			}
		}
		if emit != nil {
			if err := emit("guest-hash-verified", base.Size, base.Size, time.Since(started)); err != nil {
				return nil, err
			}
		}
	}
	return backend, nil
}

func (backend *sealedBackend) close() {
	for _, file := range backend.files {
		_ = file.Close()
	}
}

func (backend *sealedBackend) Inspect(ctx context.Context) (factorynative.DistributionState, error) {
	state := factorynative.DistributionState{SystemID: backend.manifest.SystemID, V0Digest: backend.manifest.V0.SHA256, V0Bytes: backend.manifest.V0.Size, Release: backend.manifest.Release}
	if backend.manifest.V1 != nil {
		state.V1Digest, state.V1Bytes = backend.manifest.V1.SHA256, backend.manifest.V1.Size
	}
	return state, ctx.Err()
}

func (backend *sealedBackend) Export(ctx context.Context, use func(imagebundle.Manifest, imagebundle.ExportRequest) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return use(backend.manifest, backend.request)
}

func (*sealedBackend) Preview(context.Context, imagebundle.Manifest) (factorynative.DistributionPreview, error) {
	return factorynative.DistributionPreview{}, errSenderOnly
}

func (*sealedBackend) Stage(context.Context, imagebundle.Manifest, string, factorynative.DistributionUse) error {
	return errSenderOnly
}

func (*sealedBackend) Install(context.Context, imagebundle.Manifest, string) (factorynative.DistributionReceipt, error) {
	return factorynative.DistributionReceipt{}, errSenderOnly
}

func (*sealedBackend) Register(context.Context, string, *imagerelease.History) error {
	return errSenderOnly
}
