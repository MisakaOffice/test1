package factorynative

import (
	"context"
	"errors"
	"os"
	"syscall"
)

func (host linuxHost) inspectESP(ctx context.Context, state identity) (result error) {
	return host.withVerifiedBCD(ctx, state, func([]byte) error { return nil })
}

func (host linuxHost) withVerifiedBCD(ctx context.Context, state identity, use func([]byte) error) (result error) {
	part := state.disk.parts[0]
	if err := probeFS(ctx, part.path, "vfat", ""); err != nil {
		return err
	}
	point, err := os.MkdirTemp("/run", "cloudos-factory-esp-")
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, os.Remove(point)) }()
	if err := syscall.Mount(part.path, point, "vfat", syscall.MS_RDONLY|syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC|syscall.MS_NOATIME, ""); err != nil {
		return err
	}
	defer func() { result = errors.Join(result, syscall.Unmount(point, 0)) }()
	mounts, err := readMounts(mountInfoPath)
	if err != nil {
		return err
	}
	var verified bool
	for _, mount := range mounts {
		if mount.target == point && mount.dev == part.dev && mount.source == part.path && mount.kind == "vfat" && mount.root == "/" && mount.hasOptions("ro", "nosuid", "nodev", "noexec") {
			verified = true
		}
	}
	if !verified {
		return errors.New("ESP mount does not match the verified read-only partition")
	}
	root, err := os.OpenRoot(point)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, root.Close()) }()
	dir := root
	for _, name := range []string{"EFI", "Microsoft", "Boot"} {
		child, err := factoryDir(dir, name)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, child.Close()) }()
		dir = child
	}
	manager, err := readESPFile(dir, "bootmgfw.efi")
	if err != nil {
		return err
	}
	if err := checkMicrosoftEFI(manager); err != nil {
		return err
	}
	data, err := readESPFile(dir, "BCD")
	if err != nil {
		return err
	}
	hive, err := openHive(data)
	if err != nil {
		return err
	}
	if err := checkBCD(host.registered, hive.readElement); err != nil {
		return err
	}
	return use(data)
}

func readESPFile(root *os.Root, name string) ([]byte, error) {
	file, _, err := openRegular(root, name, 16*mib)
	if err != nil {
		return nil, err
	}
	data, readErr := fileBound(file, 16*mib)
	return data, errors.Join(readErr, file.Close())
}
