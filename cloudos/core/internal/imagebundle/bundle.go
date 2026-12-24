// Package imagebundle encodes and extracts portable CloudOS two-slot Windows images.
package imagebundle

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"clouddesktop/cloudos/core/internal/imagerelease"
	"strconv"
	"strings"
)

var (
	ErrNotBundle = errors.New("not a CloudOS image bundle")
	ErrFormat    = errors.New("invalid or unsupported image bundle format")
	ErrIntegrity = errors.New("image bundle integrity check failed")
)

type Stage string

const (
	StageInspect Stage = "inspect"
	StageHash    Stage = "hash"
	StageEncode  Stage = "encode"
	StageVerify  Stage = "verify"
	StageExtract Stage = "extract"
	StagePublish Stage = "publish"
)

type Options struct {
	QEMUImg  string
	Progress func(stage Stage, done, total int64)
}

// Source is either Path or Reader with Size. An optional SHA256 is a sealed
// VHDX digest on export. Readers and opened files must remain immutable until
// the operation returns; the caller is responsible for published-image locks.
type Source struct {
	Path   string
	Reader io.ReaderAt
	Size   int64
	SHA256 string
}

type ExportRequest struct {
	SystemID    string
	DefaultSlot Slot
	V0          Source
	V1          *Source
	Options     Options
	Release     *imagerelease.History
}

type sourceView struct {
	io.ReaderAt
	size  int64
	close func() error
}

type contextReaderAt struct {
	ctx context.Context
	in  io.ReaderAt
}

func (reader contextReaderAt) ReadAt(output []byte, offset int64) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.in.ReadAt(output, offset)
}

func openSource(ctx context.Context, source Source, maximum int64) (sourceView, error) {
	if err := ctx.Err(); err != nil {
		return sourceView{}, err
	}
	if (source.Path == "") == (source.Reader == nil) {
		return sourceView{}, fmt.Errorf("%w: supply exactly one path or ReaderAt", ErrFormat)
	}
	var view sourceView
	if source.Reader != nil {
		view = sourceView{source.Reader, source.Size, func() error { return nil }}
	} else {
		info, err := os.Lstat(source.Path)
		if err != nil {
			return view, err
		}
		if !info.Mode().IsRegular() {
			return view, fmt.Errorf("%w: source is not a regular file", ErrFormat)
		}
		file, err := os.Open(source.Path)
		if err != nil {
			return view, err
		}
		opened, err := file.Stat()
		if err != nil || !os.SameFile(info, opened) {
			file.Close()
			return view, fmt.Errorf("%w: source changed while opening", ErrIntegrity)
		}
		if source.Size != 0 && source.Size != opened.Size() {
			file.Close()
			return view, fmt.Errorf("%w: source size differs from sealed size", ErrIntegrity)
		}
		view = sourceView{file, opened.Size(), file.Close}
	}
	if view.size <= 0 || view.size > maximum {
		view.close()
		return sourceView{}, fmt.Errorf("%w: source length out of range", ErrFormat)
	}
	view.ReaderAt = contextReaderAt{ctx, io.NewSectionReader(view.ReaderAt, 0, view.size)}
	return view, nil
}

func (options Options) report(stage Stage, done, total int64) {
	if options.Progress != nil {
		options.Progress(stage, done, total)
	}
}

func transfer(ctx context.Context, reader io.ReaderAt, size int64, expected string, writer io.Writer, report func(int64)) (string, error) {
	digest := sha256.New()
	if writer == nil || writer == io.Discard {
		writer = digest
	} else {
		writer = io.MultiWriter(writer, digest)
	}
	buffer := make([]byte, 1<<20)
	for offset := int64(0); offset < size; {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		chunk := buffer[:min(int64(len(buffer)), size-offset)]
		if err := readAt(reader, chunk, offset); err != nil {
			return "", err
		}
		count, err := writer.Write(chunk)
		if err != nil {
			return "", err
		}
		if count != len(chunk) {
			return "", io.ErrShortWrite
		}
		offset += int64(count)
		report(offset)
	}
	actual := hex.EncodeToString(digest.Sum(nil))
	if expected != "" && expected != actual {
		return "", fmt.Errorf("%w: SHA-256 mismatch", ErrIntegrity)
	}
	return actual, ctx.Err()
}

func runQEMU(ctx context.Context, tool string, args ...string) error {
	if tool == "" {
		tool = "qemu-img"
	}
	var output cappedOutput
	command := exec.CommandContext(ctx, tool, args...)
	command.Stdout, command.Stderr = &output, &output
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("qemu-img %s: %w: %s", args[0], err, strings.TrimSpace(output.String()))
	}
	return ctx.Err()
}

type cappedOutput struct{ bytes.Buffer }

func (output *cappedOutput) Write(data []byte) (int, error) {
	const limit = 16 << 10
	_, _ = output.Buffer.Write(data[:min(len(data), limit-output.Len())])
	return len(data), nil
}

func durablePath(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(path, "/proc/self/fd/") {
		path = "/proc/" + strconv.Itoa(os.Getpid()) + path[len("/proc/self"):]
	}
	return path, nil
}

func absent(path string) error {
	if _, err := os.Lstat(path); err == nil {
		return &os.PathError{Op: "create", Path: path, Err: os.ErrExist}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Export converts a random-access RAW view to a QCOW2 v3 in the destination
// directory. It validates the QCOW2 and rereads all member bytes before publish.
func Export(ctx context.Context, destination string, request ExportRequest) (Manifest, error) {
	var manifest Manifest
	if err := ctx.Err(); err != nil {
		return manifest, err
	}
	if err := validateSystem(request.SystemID, request.DefaultSlot, request.V1 != nil); err != nil {
		return manifest, err
	}
	version := legacyVersion
	if request.Release != nil {
		if request.V1 == nil {
			return manifest, fmt.Errorf("%w: release history requires V1", ErrFormat)
		}
		history := request.Release.Clone()
		request.Release = &history
		version = Version
	}
	destination, err := durablePath(destination)
	if err != nil {
		return manifest, err
	}
	if err := absent(destination); err != nil {
		return manifest, err
	}
	sources := []Source{request.V0}
	if request.V1 != nil {
		sources = append(sources, *request.V1)
	}
	members := make([]Member, len(sources))
	readers := make([]io.ReaderAt, len(sources))
	var total int64
	firstMember, _ := manifestLayout(version)
	offset := int64(firstMember)
	for index, source := range sources {
		view, err := openSource(ctx, source, MaxMemberSize)
		if err != nil {
			return manifest, err
		}
		defer view.close()
		readers[index] = view.ReaderAt
		members[index] = Member{Slot: [2]Slot{SlotV0, SlotV1}[index], Offset: offset, Size: view.size, SHA256: source.SHA256}
		if source.SHA256 != "" {
			if _, err := digestBytes(source.SHA256); err != nil {
				return manifest, err
			}
		}
		offset = aligned(offset + view.size)
		total += view.size
	}
	if offset > MaxRawSize {
		return manifest, fmt.Errorf("%w: RAW size exceeds limit", ErrFormat)
	}
	request.Options.report(StageInspect, 0, int64(len(members)))
	if err := inspectMembers(readers, members, false); err != nil {
		return manifest, err
	}
	request.Options.report(StageInspect, int64(len(members)), int64(len(members)))
	var hashTotal int64
	for _, member := range members {
		if member.SHA256 == "" {
			hashTotal += member.Size
		}
	}
	var hashed int64
	request.Options.report(StageHash, 0, hashTotal)
	for index, member := range members {
		if member.SHA256 == "" {
			members[index].SHA256, err = transfer(ctx, readers[index], member.Size, "", nil, func(done int64) {
				request.Options.report(StageHash, hashed+done, hashTotal)
			})
			if err != nil {
				return manifest, err
			}
			hashed += member.Size
		}
	}
	manifest = Manifest{Version: version, SystemID: request.SystemID, DefaultSlot: request.DefaultSlot, V0: members[0], Release: request.Release}
	if len(members) == 2 {
		manifest.V1 = &members[1]
	}
	header, size, err := rawHeader(manifest)
	if err != nil {
		return Manifest{}, err
	}
	if err := ctx.Err(); err != nil {
		return Manifest{}, err
	}
	dir := filepath.Dir(destination)
	temporary, err := os.CreateTemp(dir, ".cloudos-bundle-*.qcow2")
	if err != nil {
		return Manifest{}, err
	}
	defer os.Remove(temporary.Name())
	if err := temporary.Close(); err != nil {
		return Manifest{}, err
	}
	request.Options.report(StageEncode, 0, size)
	view := rawView{header: header, size: size, readers: readers, members: members,
		progress: func(done int64) { request.Options.report(StageEncode, done, size) }}
	if err := runEncoder(ctx, request.Options.QEMUImg, temporary.Name(), view); err != nil {
		return Manifest{}, err
	}
	if err := runQEMU(ctx, request.Options.QEMUImg, "check", "-f", "qcow2", temporary.Name()); err != nil {
		return Manifest{}, err
	}
	request.Options.report(StageVerify, 0, total)
	if err := extractTo(ctx, Source{Path: temporary.Name()}, &manifest, []io.Writer{io.Discard, io.Discard}, request.Options, StageVerify); err != nil {
		return Manifest{}, err
	}
	file, err := os.OpenFile(temporary.Name(), os.O_RDWR, 0)
	if err != nil {
		return Manifest{}, err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return Manifest{}, err
	}
	request.Options.report(StagePublish, 0, 1)
	if err := ctx.Err(); err != nil {
		return Manifest{}, err
	}
	if err := publishNoReplace(temporary.Name(), destination); err != nil {
		return Manifest{}, err
	}
	if err := syncDir(dir); err != nil {
		return manifest, fmt.Errorf("bundle published; directory sync failed: %w", err)
	}
	request.Options.report(StagePublish, 1, 1)
	return manifest, nil
}

func openedBundle(ctx context.Context, input Source, options Options, report bool) (sourceView, *qcowView, Manifest, error) {
	if input.SHA256 != "" {
		return sourceView{}, nil, Manifest{}, fmt.Errorf("%w: input SHA256 is only a VHDX export option", ErrFormat)
	}
	if report {
		options.report(StageInspect, 0, 1)
	}
	source, err := openSource(ctx, input, qcowMaxFileSize)
	if err != nil {
		return sourceView{}, nil, Manifest{}, err
	}
	view, err := openQCOW(ctx, source.ReaderAt, source.size)
	var manifest Manifest
	if err == nil {
		manifest, err = readManifest(view, view.size)
	}
	if err == nil {
		members := manifest.members()
		readers := make([]io.ReaderAt, len(members))
		for index, member := range members {
			readers[index] = io.NewSectionReader(view, member.Offset, member.Size)
		}
		err = inspectMembers(readers, members, true)
	}
	if err == nil && report {
		options.report(StageInspect, 1, 1)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		source.close()
		return sourceView{}, nil, Manifest{}, err
	}
	return source, view, manifest, nil
}

// Preview checks the container and VHDX structures without hashing all payload bytes.
func Preview(ctx context.Context, input Source, options Options) (Manifest, error) {
	source, _, manifest, err := openedBundle(ctx, input, options, true)
	if err == nil {
		err = source.close()
	}
	return manifest, err
}

func sameManifest(left, right Manifest) bool {
	if (left.V1 == nil) != (right.V1 == nil) || (left.Release == nil) != (right.Release == nil) {
		return false
	}
	if left.V1 != nil && *left.V1 != *right.V1 {
		return false
	}
	if left.Release != nil && !left.Release.Equal(*right.Release) {
		return false
	}
	left.V1, right.V1 = nil, nil
	left.Release, right.Release = nil, nil
	return left == right
}

// ExtractTo requires the same manifest returned by Preview. V0 and present V1
// are always fully hashed, even with io.Discard. Writers are caller-owned,
// may contain partial output on error, and are never closed, synced or published.
func ExtractTo(ctx context.Context, input Source, expected Manifest, targetV0, targetV1 io.Writer, options Options) error {
	if targetV0 == nil || (expected.V1 == nil) != (targetV1 == nil) {
		return fmt.Errorf("%w: writer count differs from expected slots", ErrFormat)
	}
	return extractTo(ctx, input, &expected, []io.Writer{targetV0, targetV1}, options, StageExtract)
}

func extractTo(ctx context.Context, input Source, expected *Manifest, writers []io.Writer, options Options, stage Stage) error {
	source, view, manifest, err := openedBundle(ctx, input, options, stage != StageVerify)
	if err != nil {
		return err
	}
	defer source.close()
	if expected != nil && !sameManifest(*expected, manifest) {
		return fmt.Errorf("%w: preview manifest changed", ErrIntegrity)
	}
	return transferMembers(ctx, view, manifest, writers, options, stage)
}

func transferMembers(ctx context.Context, view *qcowView, manifest Manifest, writers []io.Writer, options Options, stage Stage) error {
	members := manifest.members()
	var total, done int64
	for _, member := range members {
		total += member.Size
	}
	options.report(stage, 0, total)
	for index, member := range members {
		reader := io.NewSectionReader(view, member.Offset, member.Size)
		if _, err := transfer(ctx, reader, member.Size, member.SHA256, writers[index], func(count int64) {
			options.report(stage, done+count, total)
		}); err != nil {
			return fmt.Errorf("%s: %w", member.Slot, err)
		}
		done += member.Size
	}
	return ctx.Err()
}

// Extract writes verified images into a new staging directory, never overwriting
// an existing path. The caller owns installation and publication of that stage.
func Extract(ctx context.Context, input Source, stagingDir string, options Options) (Manifest, error) {
	var empty Manifest
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if err := absent(stagingDir); err != nil {
		return empty, err
	}
	source, view, manifest, err := openedBundle(ctx, input, options, true)
	if err != nil {
		return empty, err
	}
	defer source.close()
	if err := os.Mkdir(stagingDir, 0700); err != nil {
		return empty, err
	}
	var files []*os.File
	committed := false
	defer func() {
		for _, file := range files {
			_ = file.Close()
			if !committed {
				_ = os.Remove(file.Name())
			}
		}
		if !committed {
			_ = os.Remove(stagingDir)
		}
	}()
	var writers []io.Writer
	for index := range manifest.members() {
		path := filepath.Join(stagingDir, [2]string{V0Filename, V1Filename}[index])
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return empty, err
		}
		files = append(files, file)
		writers = append(writers, file)
	}
	if err := transferMembers(ctx, view, manifest, writers, options, StageExtract); err != nil {
		return empty, err
	}
	for _, file := range files {
		if err := errors.Join(file.Sync(), file.Close()); err != nil {
			return empty, err
		}
	}
	if err := errors.Join(syncDir(stagingDir), syncDir(filepath.Dir(stagingDir)), ctx.Err()); err != nil {
		return empty, err
	}
	committed = true
	return manifest, nil
}
