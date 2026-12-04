package layerstore

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
)

type transaction struct {
	dir       *os.Root
	temps     []string
	installed []string
	committed bool
}

func (tx *transaction) temp() (*os.File, string, error) {
	name := ".layerstore-tmp-" + rand.Text()
	file, err := tx.dir.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		tx.temps = append(tx.temps, name)
	}
	return file, name, err
}

func assertAbsent(dir *os.Root, name string) error {
	if _, err := dir.Lstat(name); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return fmt.Errorf("refusing to overwrite %q", name)
}

func (tx *transaction) install(ctx context.Context, staged, final string, replace bool) error {
	file, err := tx.dir.OpenFile(staged, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	if replace {
		if _, err := regular(tx.dir, final); err != nil {
			return err
		}
	} else if err := assertAbsent(tx.dir, final); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := tx.dir.Rename(staged, final); err != nil {
		return err
	}
	if !replace {
		tx.installed = append(tx.installed, final)
	}
	return nil
}

func (tx *transaction) publishCatalog(ctx context.Context, versions []string) error {
	data, err := json.Marshal(catalog{Versions: versions})
	if err != nil {
		return err
	}
	if len(data) > maxCatalogSize {
		return errors.New("layer store catalog exceeds its size limit")
	}
	file, name, err := tx.temp()
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return tx.install(ctx, name, catalogName, len(versions) > 2)
}

func (tx *transaction) clean() error {
	var result error
	remove := func(name string) {
		if err := tx.dir.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			result = errors.Join(result, fmt.Errorf("clean up %q: %w", name, err))
		}
	}
	for _, name := range tx.temps {
		remove(name)
	}
	if !tx.committed {
		for index := len(tx.installed) - 1; index >= 0; index-- {
			remove(tx.installed[index])
		}
	}
	return result
}

type cancellableReader struct {
	ctx context.Context
	in  io.Reader
}

func (reader cancellableReader) Read(data []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.in.Read(data)
}

func copyImage(ctx context.Context, dir *os.Root, source string, output *os.File) (retErr error) {
	defer func() { retErr = errors.Join(retErr, output.Close()) }()
	input, err := openRegular(dir, source)
	if err != nil {
		return err
	}
	defer input.Close()
	_, err = io.Copy(output, cancellableReader{ctx: ctx, in: input})
	return err
}
