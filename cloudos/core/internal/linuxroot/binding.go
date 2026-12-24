package linuxroot

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

func bindPersistentRoot(directory, generation string) error {
	name := filepath.Join(directory, "root-binding")
	info, err := os.Lstat(name)
	if err == nil {
		if !info.Mode().IsRegular() || info.Size() != int64(len(generation)) {
			return errors.New("invalid persistent root binding")
		}
		file, err := os.Open(name)
		if err != nil {
			return err
		}
		defer file.Close()
		actual, err := file.Stat()
		if err != nil || !os.SameFile(info, actual) {
			return errors.New("persistent root binding changed")
		}
		data, err := io.ReadAll(io.LimitReader(file, int64(len(generation))+1))
		if err != nil {
			return err
		}
		if string(data) != generation {
			return errors.New("published root changed; preserve the working layer and resolve its source before boot")
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == "lost+found" && entry.IsDir() {
			lfEntries, lfErr := os.ReadDir(filepath.Join(directory, "lost+found"))
			if lfErr == nil && len(lfEntries) == 0 {
				continue
			}
		}
		return errors.New("persistent layer has no published root binding; refusing automatic adoption")
	}
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(generation)
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}

// prepareEmptyDraftForBinding clears empty upper/work placeholder directories created by BeginDraft
// before the first armed draft boot writes root-binding. If root-binding already exists, or if any
// non-empty or unexpected entry is present, it leaves the directory untouched so bindPersistentRoot
// enforces normal root-binding verification or refusal.
func prepareEmptyDraftForBinding(directory string) error {
	if _, err := os.Lstat(filepath.Join(directory, "root-binding")); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}
	var toRemove []string
	for _, entry := range entries {
		name := entry.Name()
		if name == "lost+found" && entry.IsDir() {
			lfEntries, lfErr := os.ReadDir(filepath.Join(directory, "lost+found"))
			if lfErr == nil && len(lfEntries) == 0 {
				continue
			}
			return nil
		}
		if (name != "upper" && name != "work") || !entry.IsDir() {
			return nil
		}
		subPath := filepath.Join(directory, name)
		subEntries, err := os.ReadDir(subPath)
		if err != nil {
			return err
		}
		if len(subEntries) != 0 {
			return nil
		}
		toRemove = append(toRemove, subPath)
	}
	for _, subPath := range toRemove {
		if err := os.Remove(subPath); err != nil {
			return err
		}
	}
	return nil
}
