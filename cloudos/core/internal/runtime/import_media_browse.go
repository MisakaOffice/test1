package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const (
	importMediaMaxPath    = 4095
	importMediaMaxEntries = 256
	importMediaMaxScanned = 4096
)

var (
	importMediaIDPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	errImportMediaUnsafePath = errors.New("path is not contained in the import media volume")
)

type ImportMediaEntry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	SizeBytes int64  `json:"sizeBytes"`
}

type ImportMediaListing struct {
	Entries   []ImportMediaEntry `json:"entries"`
	Truncated bool               `json:"truncated"`
}

func BrowseImportMedia(ctx context.Context, id, dir string) (ImportMediaListing, error) {
	var listing ImportMediaListing
	if !importMediaIDPattern.MatchString(id) || dir != "" && !validImportMediaPath(dir) {
		return listing, invalidImportMediaArgument("browse import media", "expected a device ID and a volume-relative directory")
	}
	err := withImportMediaVolume(ctx, id, func(volume importMediaVolume) error {
		var err error
		listing, err = browseImportMediaVolume(ctx, volume, dir)
		return err
	})
	return listing, err
}

func WithImportMediaFile(ctx context.Context, id, relative string, consume func(*os.File) error) error {
	if !importMediaIDPattern.MatchString(id) || !validImportMediaPath(relative) || !isImportMediaImage(relative) || consume == nil {
		return invalidImportMediaArgument("open import media image", "expected a device ID, a volume-relative QCOW image and a consumer")
	}
	return withImportMediaVolume(ctx, id, func(volume importMediaVolume) error {
		return consumeImportMediaFile(ctx, volume, relative, consume)
	})
}

func validImportMediaPath(relative string) bool {
	return len(relative) <= importMediaMaxPath && relative != "." && fs.ValidPath(relative) &&
		!strings.ContainsAny(relative, `\:`) && strings.IndexFunc(relative, unicode.IsControl) < 0
}

func isImportMediaImage(relative string) bool {
	extension := path.Ext(relative)
	return strings.EqualFold(extension, ".qcow") || strings.EqualFold(extension, ".qcow2")
}

func invalidImportMediaArgument(operation, message string) error {
	return &Error{Code: "invalid-request", Operation: operation, Err: fmt.Errorf("%w: %s", ErrInvalidArgument, message)}
}

func browseImportMediaVolume(ctx context.Context, volume importMediaVolume, dir string) (ImportMediaListing, error) {
	directory, err := volume.openDirectory(dir)
	if err != nil {
		return ImportMediaListing{}, &Error{Code: "import-media-directory-unavailable", Operation: "open import media directory", Path: dir, Err: err}
	}
	defer directory.Close()
	listing, err := readImportMediaListing(ctx, dir, directory.Readdirnames, func(name string) (os.FileInfo, error) {
		return volume.inspectChild(directory, name)
	})
	if err != nil {
		return ImportMediaListing{}, &Error{Code: "import-media-read-failed", Operation: "read import media directory", Path: dir, Err: err}
	}
	return listing, nil
}

func consumeImportMediaFile(ctx context.Context, volume importMediaVolume, relative string, consume func(*os.File) error) error {
	file, err := volume.openImage(relative)
	if err != nil {
		return &Error{Code: "import-media-image-unavailable", Operation: "open import media image", Path: relative, Err: err}
	}
	defer file.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	return consume(file)
}

func readImportMediaListing(ctx context.Context, dir string, readNames func(int) ([]string, error), inspect func(string) (os.FileInfo, error)) (ImportMediaListing, error) {
	listing := ImportMediaListing{Entries: make([]ImportMediaEntry, 0)}
	scanned := 0
scan:
	for {
		if err := ctx.Err(); err != nil {
			return ImportMediaListing{}, err
		}
		names, readErr := readNames(min(64, importMediaMaxScanned-scanned+1))
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return ImportMediaListing{}, readErr
		}
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return ImportMediaListing{}, err
			}
			if scanned == importMediaMaxScanned {
				listing.Truncated = true
				break scan
			}
			scanned++
			if !validImportMediaPath(name) || strings.Contains(name, "/") {
				continue
			}
			relative := path.Join(dir, name)
			if len(relative) > importMediaMaxPath {
				continue
			}
			info, err := inspect(name)
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errImportMediaUnsafePath) {
				continue
			}
			if err != nil {
				return ImportMediaListing{}, err
			}
			entry := ImportMediaEntry{Name: name, Path: relative}
			switch {
			case info.IsDir():
				entry.Kind = "directory"
			case info.Mode().IsRegular() && isImportMediaImage(name):
				entry.Kind = "image"
				entry.SizeBytes = info.Size()
			default:
				continue
			}
			if len(listing.Entries) == importMediaMaxEntries {
				listing.Truncated = true
				break scan
			}
			listing.Entries = append(listing.Entries, entry)
		}
		if errors.Is(readErr, io.EOF) || len(names) == 0 {
			break
		}
	}
	slices.SortFunc(listing.Entries, func(left, right ImportMediaEntry) int {
		if byKind := strings.Compare(left.Kind, right.Kind); byKind != 0 {
			return byKind
		}
		return strings.Compare(left.Name, right.Name)
	})
	return listing, nil
}
