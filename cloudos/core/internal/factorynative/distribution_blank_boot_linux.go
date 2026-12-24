package factorynative

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func (blank blankDistributionTarget) bootAssets() ([]byte, []byte, error) {
	manager, err := readLocalDistributionFile(filepath.Join(blankAssetPath, "bootmgfw.efi"), 16*mib)
	if err != nil {
		return nil, nil, err
	}
	if err := checkMicrosoftEFI(manager); err != nil {
		return nil, nil, err
	}
	template, err := readLocalDistributionFile(filepath.Join(blankAssetPath, "BCD"), 16*mib)
	if err != nil {
		return nil, nil, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(manager)) != blank.policy.managerHash || fmt.Sprintf("%x", sha256.Sum256(template)) != blank.policy.bcdHash {
		return nil, nil, errors.New("local boot assets do not match the provisioned SHA-256 pins")
	}
	template, origin, err := distributionTemplate(template)
	if err != nil || origin != blank.policy.template {
		return nil, nil, errors.Join(errors.New("unexpected local BCD template identity"), err)
	}
	bcd, err := localizeBCD(template, origin, blank.policy.target)
	return manager, bcd, err
}

func (blank blankDistributionTarget) mountESP(ctx context.Context, write bool, use func(*os.Root) error) (result error) {
	return withOfflineESP(ctx, blank.state.disk.parts[0], write, use)
}

func withOfflineESP(ctx context.Context, part blockPartition, write bool, use func(*os.Root) error) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, source := range []string{mountInfoPath, "/proc/1/mountinfo"} {
		mounts, err := readMounts(source)
		if err != nil || mountedPartition(mounts, part) {
			return errors.Join(errors.New("first-install ESP must be offline and unmounted"), err)
		}
	}
	if err := probeFS(ctx, part.path, "vfat", ""); err != nil {
		return err
	}
	point, err := os.MkdirTemp("/run", "cloudos-first-esp-")
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, os.Remove(point)) }()
	flags := uintptr(syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC | syscall.MS_NOATIME | syscall.MS_SYNCHRONOUS)
	mode := "rw"
	if !write {
		flags |= syscall.MS_RDONLY
		mode = "ro"
	}
	if err := syscall.Mount(part.path, point, "vfat", flags, "umask=0077"); err != nil {
		return err
	}
	defer func() { result = errors.Join(result, syscall.Unmount(point, 0)) }()
	mounts, err := readMounts(mountInfoPath)
	if err != nil {
		return err
	}
	for _, mount := range mounts {
		if mount.target != point || mount.source != part.path || mount.dev != part.dev || mount.kind != "vfat" || mount.root != "/" || !mount.hasOptions(mode, "nosuid", "nodev", "noexec") {
			continue
		}
		root, err := os.OpenRoot(point)
		if err != nil {
			return err
		}
		return errors.Join(use(root), root.Close())
	}
	return errors.New("first-install ESP is not the verified vfat mount")
}

func (blank blankDistributionTarget) checkESP(ctx context.Context) error {
	return blank.mountESP(ctx, false, func(root *os.Root) error {
		efi, err := factoryDir(root, "EFI")
		if err != nil {
			return err
		}
		defer efi.Close()
		if _, err := efi.Lstat("Microsoft"); !errors.Is(err, os.ErrNotExist) {
			return errors.New("ESP already has a Microsoft directory; no overwrite allowed")
		}
		loader := efiLoader(blank.state.firmware.cloud.data, blank.state.disk.table.parts[0])
		return checkESPCloudLoader(root, loader)
	})
}

func checkESPCloudLoader(root *os.Root, loader string) error {
	if len(loader) == 0 || loader[0] != '\\' {
		return errors.New("installed CloudOS EFI loader was not verified")
	}
	file, _, err := openRegular(root, filepath.ToSlash(string(bytes.ReplaceAll([]byte(loader[1:]), []byte{'\\'}, []byte{'/'}))), 16*mib)
	if err != nil {
		return err
	}
	return file.Close()
}

func (blank blankDistributionTarget) installESP(ctx context.Context, manager, bcd []byte) error {
	return blank.mountESP(ctx, true, func(root *os.Root) error {
		efi, err := factoryDir(root, "EFI")
		if err != nil {
			return err
		}
		defer efi.Close()
		if err := efi.Mkdir("Microsoft", 0700); err != nil {
			return err
		}
		micro, err := factoryDir(efi, "Microsoft")
		if err != nil {
			return err
		}
		defer micro.Close()
		if err := micro.Mkdir("Boot", 0700); err != nil {
			return err
		}
		boot, err := factoryDir(micro, "Boot")
		if err != nil {
			return err
		}
		defer boot.Close()
		for _, item := range []struct {
			name string
			data []byte
		}{{"bootmgfw.efi", manager}, {"BCD", bcd}} {
			file, err := boot.OpenFile(item.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
			if err != nil {
				return err
			}
			if err := errors.Join(writeAll(file, item.data), file.Sync(), file.Close()); err != nil {
				return err
			}
			actual, err := readESPFile(boot, item.name)
			if err != nil || sha256.Sum256(actual) != sha256.Sum256(item.data) {
				return errors.Join(errors.New("ESP boot asset readback changed"), err)
			}
		}
		return errors.Join(syncFactoryDir(boot), syncFactoryDir(micro), syncFactoryDir(efi))
	})
}

func windowsBootOption(esp partition) []byte {
	hd := []byte{4, 1, 42, 0}
	hd = le.AppendUint32(hd, esp.number)
	hd = le.AppendUint64(hd, esp.first)
	hd = le.AppendUint64(hd, esp.count)
	hd = append(hd, esp.id[:]...)
	hd = append(hd, 2, 2)
	loader := encodeEFI(windowsEFI + "\x00")
	path := append(hd, le.AppendUint16([]byte{4, 4}, uint16(4+len(loader)))...)
	path = append(path, loader...)
	path = append(path, 0x7f, 0xff, 4, 0)
	option := le.AppendUint16(le.AppendUint32(nil, 1), uint16(len(path)))
	option = append(option, encodeEFI("Windows Boot Manager\x00")...)
	return append(option, path...)
}

func (blank blankDistributionTarget) registerWindowsEFI(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	store := linuxEFI{}
	esp := blank.state.disk.table.parts[0]
	before, err := inspectFirmwareMode(store, esp, false)
	if err != nil || !sameBoot(before, blank.state.firmware) || before.next != nil || before.windows.name != "" {
		return errors.Join(errors.New("firmware changed before first-install EFI registration"), err)
	}
	names, err := store.names()
	if err != nil {
		return err
	}
	used := make(map[uint16]bool)
	for _, name := range names {
		if number, ok := bootNumber(name); ok {
			used[number] = true
		}
	}
	for offset := 0; offset < len(before.order); offset += 2 {
		used[le.Uint16(before.order[offset:])] = true
	}
	option := windowsBootOption(esp)
	for slot := range 1 << 16 {
		if used[uint16(slot)] {
			continue
		}
		name := fmt.Sprintf("Boot%04X", slot)
		file, err := os.OpenFile(filepath.Join(efiDirectory, name+globalEFI), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
		if err != nil {
			return err
		}
		data := append(le.AppendUint32(nil, 7), option...)
		count, writeErr := file.Write(data)
		if err := errors.Join(writeErr, file.Close()); err != nil || count != len(data) {
			return errors.Join(errors.New("could not write the fresh Windows UEFI entry"), err)
		}
		after, err := inspectFirmware(store, esp)
		if err != nil || after.windows.name != name || !bytes.Equal(after.windows.data, option) || after.next != nil ||
			!bytes.Equal(after.current, before.current) || !bytes.Equal(after.order, before.order) || !bytes.Equal(after.cloud.data, before.cloud.data) {
			return errors.Join(errors.New("Windows UEFI readback did not preserve CloudOS BootOrder/BootCurrent"), err)
		}
		return nil
	}
	return errors.New("no unused UEFI boot option; existing entries were preserved")
}
