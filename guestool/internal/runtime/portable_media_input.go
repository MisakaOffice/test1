package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
)

const portableMaxIndexBytes = 96 << 10

var (
	errPortableInvalidIndex = errors.New("invalid portable split index")
	portableDigestPattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	portableSetPattern      = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

type portableIndex struct {
	Version   int            `json:"version"`
	Committed bool           `json:"committed"`
	Set       string         `json:"set"`
	SizeBytes int64          `json:"sizeBytes"`
	SHA256    string         `json:"sha256"`
	Parts     []portablePart `json:"parts"`
}

type portablePart struct {
	Name      string `json:"name"`
	SizeBytes int64  `json:"sizeBytes"`
	SHA256    string `json:"sha256"`
}

func portablePartName(indexName, set string, number int) string {
	return fmt.Sprintf("%s.cloudos.part-%s-%03d", strings.TrimSuffix(indexName, portableIndexSuffix), set, number)
}

func readPortableIndex(volume importMediaVolume, name string) (portableIndex, error) {
	file, info, err := openPortableInputFile(volume, name, portableMaxIndexBytes)
	if err != nil {
		return portableIndex{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, portableMaxIndexBytes+1))
	if err != nil {
		return portableIndex{}, err
	}
	var index portableIndex
	if int64(len(data)) != info.Size() || len(data) > portableMaxIndexBytes || decodePortableIndex(data, &index) != nil ||
		index.Version != 1 || !index.Committed || !portableSetPattern.MatchString(index.Set) || !portableDigestPattern.MatchString(index.SHA256) ||
		len(index.Parts) < 2 || len(index.Parts) > portableMaxParts || index.SizeBytes <= 0 || index.SizeBytes > portableMaxBytes {
		return portableIndex{}, errPortableInvalidIndex
	}
	var total int64
	for position, part := range index.Parts {
		if part.Name != portablePartName(name, index.Set, position+1) || part.SizeBytes <= 0 || part.SizeBytes > portablePartLimit ||
			!portableDigestPattern.MatchString(part.SHA256) {
			return portableIndex{}, errPortableInvalidIndex
		}
		total += part.SizeBytes
	}
	if total != index.SizeBytes {
		return portableIndex{}, errPortableInvalidIndex
	}
	return index, nil
}

func decodePortableIndex(data []byte, index *portableIndex) error {
	scanner := json.NewDecoder(bytes.NewReader(data))
	if err := scanPortableJSON(scanner, 0); err != nil {
		return err
	}
	if _, err := scanner.Token(); err != io.EOF {
		return errPortableInvalidIndex
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(index)
}

func scanPortableJSON(scanner *json.Decoder, depth int) error {
	if depth > 3 {
		return errPortableInvalidIndex
	}
	token, err := scanner.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('{'):
		seen := make(map[string]bool)
		for scanner.More() {
			token, err := scanner.Token()
			key, ok := token.(string)
			if err != nil || !ok || seen[strings.ToLower(key)] {
				return errPortableInvalidIndex
			}
			seen[strings.ToLower(key)] = true
			if err := scanPortableJSON(scanner, depth+1); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for scanner.More() {
			if err := scanPortableJSON(scanner, depth+1); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = scanner.Token()
	return err
}

func openPortableInputFile(volume importMediaVolume, name string, limit int64) (*os.File, os.FileInfo, error) {
	file, err := volume.openImage(name)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err == nil && (!info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit) {
		err = fmt.Errorf("%w: invalid file type or length for %s", errPortableInvalidIndex, name)
	}
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

type portableInputPart struct {
	name string
	file *os.File
	info os.FileInfo
	end  int64
}

type portableReaderAt struct {
	ctx   context.Context
	parts []portableInputPart
	size  int64
}

func (view *portableReaderAt) ReadAt(output []byte, offset int64) (int, error) {
	if err := view.ctx.Err(); err != nil {
		return 0, err
	}
	if offset < 0 {
		return 0, errors.New("negative portable image offset")
	}
	if len(output) == 0 {
		return 0, nil
	}
	if offset >= view.size {
		return 0, io.EOF
	}
	position := sort.Search(len(view.parts), func(position int) bool { return view.parts[position].end > offset })
	var done int
	for _, part := range view.parts[position:] {
		if err := view.ctx.Err(); err != nil {
			return done, err
		}
		length := min(int64(len(output)-done), part.end-offset)
		read, err := part.file.ReadAt(output[done:done+int(length)], offset-(part.end-part.info.Size()))
		done += read
		offset += int64(read)
		if err != nil && !errors.Is(err, io.EOF) {
			return done, err
		}
		if int64(read) != length {
			return done, io.ErrUnexpectedEOF
		}
		if done == len(output) {
			return done, view.ctx.Err()
		}
	}
	return done, io.EOF
}

func usePortableInput(ctx context.Context, volume importMediaVolume, name string, callback func(io.ReaderAt, int64) error) error {
	return readPortableInput(ctx, volume, name, true, callback)
}

func usePortablePreviewInput(ctx context.Context, volume importMediaVolume, name string, callback func(io.ReaderAt, int64) error) error {
	return readPortableInput(ctx, volume, name, false, callback)
}

func readPortableInput(ctx context.Context, volume importMediaVolume, name string, fullVerification bool, callback func(io.ReaderAt, int64) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	view := portableReaderAt{ctx: ctx}
	defer func() {
		for _, part := range view.parts {
			part.file.Close()
		}
	}()
	if strings.HasSuffix(name, portableIndexSuffix) {
		if err := loadPortableParts(ctx, volume, name, &view, fullVerification); err != nil {
			return portableMediaError("portable-media-invalid-split", "verify portable image", name, err)
		}
	} else {
		file, info, err := openPortableInputFile(volume, name, portableMaxBytes)
		if err != nil {
			return portableMediaError("portable-media-read-failed", "read portable image", name, err)
		}
		view.size = info.Size()
		view.parts = append(view.parts, portableInputPart{name: name, file: file, info: info, end: view.size})
	}
	if err := verifyPortableInputFiles(ctx, volume, view.parts); err != nil {
		return err
	}
	if err := callback(&view, view.size); err != nil {
		return err
	}
	return verifyPortableInputFiles(ctx, volume, view.parts)
}

func verifyPortableInputFiles(ctx context.Context, volume importMediaVolume, parts []portableInputPart) error {
	directory, err := volume.openDirectory("")
	if err != nil {
		return err
	}
	defer directory.Close()
	for _, part := range parts {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := unchangedPortableFile(part.file, part.info); err != nil {
			return err
		}
		current, err := volume.inspectChild(directory, part.name)
		if err != nil || !os.SameFile(current, part.info) {
			return fmt.Errorf("portable file %s was removed or replaced: %w", part.name, errors.Join(err, errImportMediaUnsafePath))
		}
	}
	return ctx.Err()
}

func loadPortableParts(ctx context.Context, volume importMediaVolume, name string, view *portableReaderAt, fullVerification bool) error {
	index, err := readPortableIndex(volume, name)
	if err != nil {
		return err
	}
	whole := sha256.New()
	for _, entry := range index.Parts {
		if err := ctx.Err(); err != nil {
			return err
		}
		file, info, err := openPortableInputFile(volume, entry.Name, entry.SizeBytes)
		if err != nil {
			return fmt.Errorf("open part %s: %w", entry.Name, err)
		}
		view.size += info.Size()
		view.parts = append(view.parts, portableInputPart{name: entry.Name, file: file, info: info, end: view.size})
		if info.Size() != entry.SizeBytes {
			return fmt.Errorf("part %s has the wrong length", entry.Name)
		}
		if !fullVerification {
			continue
		}
		digest, err := copyImportMediaStream(ctx, whole, file, info.Size())
		if err != nil {
			return err
		}
		if digest != entry.SHA256 {
			return fmt.Errorf("part %s has the wrong SHA-256", entry.Name)
		}
	}
	if fullVerification && hex.EncodeToString(whole.Sum(nil)) != index.SHA256 {
		return errors.New("assembled image has the wrong SHA-256")
	}
	return nil
}

func unchangedPortableFile(file *os.File, before os.FileInfo) error {
	current, err := file.Stat()
	if err != nil {
		return err
	}
	if current.Size() != before.Size() || !current.ModTime().Equal(before.ModTime()) {
		return fmt.Errorf("portable image file %s changed while in use", file.Name())
	}
	return nil
}
