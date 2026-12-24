package agent

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

func plainPath(path string, directory bool) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !localPath(path) {
		return false
	}
	for {
		info, err := os.Lstat(path)
		if err != nil || linked(info) || info.IsDir() != directory || !directory && !info.Mode().IsRegular() {
			return false
		}
		parent := filepath.Dir(path)
		if parent == path {
			return true
		}
		directory = true
		path = parent
	}
}

func openState(path string) (*os.Root, error) {
	if !plainPath(path, true) || filepath.Dir(path) == path {
		return nil, errPrivate
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, errPrivate
	}
	dir, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, errPrivate
	}
	defer dir.Close()
	if !protected(dir, true) {
		root.Close()
		return nil, errPrivate
	}
	return root, nil
}

func readPrivate(root *os.Root, name string) ([]byte, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, os.ErrNotExist
	}
	if err != nil || !info.Mode().IsRegular() || linked(info) || info.Size() > stateLimit {
		return nil, errPrivate
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, errPrivate
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) || !protected(file, false) {
		return nil, errPrivate
	}
	data, err := io.ReadAll(io.LimitReader(file, stateLimit+1))
	if err != nil || len(data) > stateLimit {
		return nil, errState
	}
	return data, nil
}

func writePrivate(root *os.Root, name string, data []byte) error {
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return errPrivate
	}
	if !protected(file, false) {
		file.Close()
		root.Remove(name)
		return errPrivate
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err != nil || closeErr != nil {
		root.Remove(name)
		return errState
	}
	return nil
}
