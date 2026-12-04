package layerstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
)

type PublishedImage struct {
	Path         string
	Version      string
	VirtualBytes uint64
	Versions     []string
}

func NativeVersions(ctx context.Context, request Request) ([]string, error) {
	request.NewVersion = ""
	if request.Role == "" {
		request.Role = "guest"
	}
	if err := validateRequest("list", request); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := openSystem(request.SystemsDir, request.SystemID)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	unlock, err := lockStore(root, true)
	if err != nil {
		return nil, err
	}
	defer unlock()
	repo := repository{root: root}
	legacy, err := repo.versions()
	if err != nil {
		return nil, err
	}
	index, err := repo.nativeIndex(legacy)
	if err != nil {
		return nil, err
	}
	return append(slices.Clone(legacy), index.names()...), nil
}

func WithPublishedImage(ctx context.Context, request Request, use func(PublishedImage) error) error {
	return withPublishedImage(ctx, request, execQEMU, use)
}

func withPublishedImage(ctx context.Context, request Request, qemu qemuRunner, use func(PublishedImage) error) (retErr error) {
	if request.Role == "" {
		request.Role = "guest"
	}
	if err := validateRequest("list", request); err != nil {
		return err
	}
	if use == nil {
		return errors.New("no published image consumer")
	}
	root, err := openSystem(request.SystemsDir, request.SystemID)
	if err != nil {
		return err
	}
	defer root.Close()
	unlock, err := lockStore(root, true)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, unlock()) }()
	repo := repository{root: root, qemu: qemu}
	versions, err := repo.versions()
	if err != nil {
		return err
	}
	index, err := repo.nativeIndex(versions)
	if err != nil {
		return err
	}
	version := request.Version
	if version == "" {
		version = index.Default
		if version == "" {
			version = versions[len(versions)-1]
		}
	}
	size, err := repo.header(baseName, "", 0)
	if err != nil {
		return err
	}
	checks, err := repo.nativeChain(versions, index, version, size)
	if err != nil {
		return err
	}
	image := checks[len(checks)-1]
	if err := repo.check(ctx, checks...); err != nil {
		return err
	}
	path := filepath.Join(root.Name(), image)
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return errors.New("published image changed during inspection")
	}
	return use(PublishedImage{Path: path, Version: version, VirtualBytes: size, Versions: append(slices.Clone(versions), index.names()...)})
}
