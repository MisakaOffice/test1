package nativegate

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"clouddesktop/guestool/internal/userdisk"
	"clouddesktop/guestool/internal/vhdhandoff"
	"clouddesktop/guestool/internal/vhdxprep"
)

func ReadFile(path string, limit int64) ([]byte, error) {
	file, err := openFile(path, limit)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("file grew beyond limit")
	}
	return data, err
}

func openFile(path string, limit int64) (*os.File, error) {
	if err := CheckDirectory(filepath.Dir(path)); err != nil {
		return nil, err
	}
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > limit {
		return nil, fmt.Errorf("not a bounded regular file: %s", filepath.Base(path))
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) {
		file.Close()
		return nil, errors.New("file identity changed while opening")
	}
	return file, nil
}

func CheckDirectory(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("directory is not an absolute clean path")
	}
	for current := path; ; current = filepath.Dir(current) {
		st, err := os.Lstat(current)
		if err != nil {
			return err
		}
		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return errors.New("linked or invalid directory: " + current)
		}
		if current == filepath.Dir(current) {
			return nil
		}
	}
}

func StrictJSON(data []byte, out any) error {
	tokens := json.NewDecoder(bytes.NewReader(data))
	var scan func(int) error
	scan = func(depth int) error {
		if depth > 16 {
			return errors.New("metadata exceeds nesting limit")
		}
		token, err := tokens.Token()
		if err != nil {
			return err
		}
		switch token {
		case json.Delim('{'):
			seen := map[string]bool{}
			for tokens.More() {
				raw, err := tokens.Token()
				if err != nil {
					return err
				}
				key, ok := raw.(string)
				if !ok || seen[strings.ToLower(key)] {
					return errors.New("duplicate metadata key")
				}
				seen[strings.ToLower(key)] = true
				if err := scan(depth + 1); err != nil {
					return err
				}
			}
			_, err = tokens.Token()
			return err
		case json.Delim('['):
			for tokens.More() {
				if err := scan(depth + 1); err != nil {
					return err
				}
			}
			_, err = tokens.Token()
			return err
		}
		return nil
	}
	if err := scan(0); err != nil {
		return err
	}
	if _, err := tokens.Token(); err != io.EOF {
		return errors.New("unexpected trailing JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(out)
}

func VerifyReceipt(esp, cache, espID, cacheID string) error {
	data, err := ReadFile(filepath.Join(cache, "Control", "boot-receipt.json"), 8192)
	if err != nil {
		return fmt.Errorf("WinPE boot receipt: %w", err)
	}
	var receipt vhdxprep.Receipt
	if err := StrictJSON(data, &receipt); err != nil {
		return err
	}
	if receipt.Protocol != 1 || !receipt.Ready || receipt.ESPPartUUID != espID || receipt.CachePartUUID != cacheID || !vhdhandoff.ValidUUID(espID) || !vhdhandoff.ValidUUID(cacheID) || receipt.ActivePath != vhdxprep.ActivePath || receipt.BootSelection != "default" || len(receipt.LoaderID) != 38 || receipt.LoaderID[0] != '{' || receipt.LoaderID[37] != '}' || !vhdhandoff.ValidUUID(receipt.LoaderID[1:37]) {
		return errors.New("WinPE receipt does not identify this ESP, WINCACHE and default active VHDX loader")
	}
	for name, expected := range map[string]string{"BCD": receipt.BCDSHA256, "bootmgfw.efi": receipt.BootmgfwSHA} {
		contents, err := ReadFile(filepath.Join(esp, "EFI", "Microsoft", "Boot", name), 64<<20)
		if err != nil {
			return err
		}
		if len(contents) == 0 || fmt.Sprintf("%x", sha256.Sum256(contents)) != expected {
			return fmt.Errorf("%s does not match the WinPE readback; revalidate offline", name)
		}
	}
	return nil
}

func SyncDir(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func ReplacePending(cache string, data []byte) error {
	if len(data) > vhdhandoff.MaxBytes {
		return errors.New("handoff is too large")
	}
	if err := CheckDirectory(cache); err != nil {
		return err
	}
	dir := filepath.Join(cache, "Control")
	if err := CheckDirectory(dir); err != nil {
		if len(data) == 0 && os.IsNotExist(err) {
			return nil
		}
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	existing, err := root.Lstat(vhdhandoff.PendingName)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if existing != nil && !existing.Mode().IsRegular() {
		return errors.New("unexpected object at pending handoff path")
	}
	if len(data) == 0 {
		if existing == nil {
			return nil
		}
		if err := root.Remove(vhdhandoff.PendingName); err != nil {
			return err
		}
		return SyncDir(dir)
	}
	name := ".pending-" + rand.Text()
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(name)
	if err := userdisk.ProtectNTFSHostFile(file); err != nil {
		return errors.Join(fmt.Errorf("protect pending handoff ACL: %w", err), file.Close())
	}
	_, err = file.Write(data)
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err = root.Rename(name, vhdhandoff.PendingName); err != nil {
		return err
	}
	return SyncDir(dir)
}
