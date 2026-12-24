package disklayout

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

func (pool InstalledPool) WithLinuxSelector(ctx context.Context, writable bool, use func(*os.File) error) error {
	if pool.linuxSelector == nil || use == nil {
		return errors.New("selector requires a pinned CloudOS installation")
	}
	return pool.linuxSelector(ctx, writable, use)
}

func withInstalledSelector(ctx context.Context, root *os.Root, id Identity, disk blockDevice, mountID uint64, writable bool, use func(*os.Root, *os.File) error) error {
	data, err := root.ReadFile(registrationRelative)
	if err != nil {
		return err
	}
	parsed, err := parseStandaloneRegistration(data)
	if err != nil || parsed != id {
		return errors.New("standalone registration changed")
	}
	var reg struct {
		CloudBoot string `json:"cloud_boot"`
	}
	if err := json.Unmarshal(data, &reg); err != nil {
		return err
	}
	checkFirmware := func() error {
		state, err := inspectInstallFirmware()
		if err != nil {
			return err
		}
		return matchLinuxReturn(state, reg.CloudBoot, disk.Children[0], disk.SectorBytes)
	}
	if err := checkFirmware(); err != nil {
		return err
	}
	esp, err := os.OpenRoot(nativeMounts.ESP)
	if err != nil {
		return err
	}
	defer esp.Close()
	dir, err := esp.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	if actual, err := linuxFileMountID(dir); err != nil || actual != mountID {
		return errors.New("opened ESP does not match the registered mount")
	}
	checkMount := func() error {
		table, err := linuxInspector().mountTable(ctx)
		if err != nil {
			return err
		}
		return verifyInstalledESP(table, disk.Children[0].Number, mountID, writable)
	}
	if err := checkMount(); err != nil {
		return err
	}
	boot, err := loadDebianBoot(root)
	if err != nil {
		return err
	}
	cfg, err := boot.config(id)
	if err != nil {
		return err
	}
	files := map[string][]byte{"EFI/debian/grub.cfg": []byte(cfg), "EFI/debian/grubx64.efi": boot.grub, "EFI/debian/shimx64.efi": boot.shim}
	if len(boot.defaultBootSelector) > 0 {
		files["EFI/CloudOS/defaultboot.efi"] = boot.defaultBootSelector
	}
	check := func() error {
		if err := checkMount(); err != nil {
			return err
		}
		if err := verifyInstalledReturnFiles(esp, mountID, files); err != nil {
			return err
		}
		return checkFirmware()
	}
	return withLockedLinuxSelector(ctx, esp, mountID, writable, check, func(env *os.File) error {
		return use(esp, env)
	})
}

func verifyInstalledReturnFiles(esp *os.Root, expectedMount uint64, files map[string][]byte) error {
	for name, want := range files {
		file, err := esp.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		mountID, err := linuxFileMountID(file)
		if err != nil || mountID != expectedMount {
			file.Close()
			return errors.New("boot file is not on the registered ESP")
		}
		content, err := io.ReadAll(io.LimitReader(file, int64(len(want))+1))
		closeErr := file.Close()
		if err != nil || closeErr != nil || !bytes.Equal(content, want) {
			return fmt.Errorf("installed return file does not match expected contents: %s", name)
		}
	}
	return nil
}

func withLockedLinuxSelector(ctx context.Context, esp *os.Root, mountID uint64, writable bool, check func() error, use func(*os.File) error) error {
	mode := os.O_RDONLY
	if writable {
		mode = os.O_RDWR
	}
	env, err := esp.OpenFile(linuxSelectorPath, mode|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer env.Close()
	if actual, err := linuxFileMountID(env); err != nil || actual != mountID {
		return errors.New("selector file is not on registered ESP")
	}
	lock := syscall.LOCK_SH
	if writable {
		lock = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(env.Fd()), lock|syscall.LOCK_NB); err != nil {
		return err
	}
	if err := verifyIdleLinuxSelector(esp, env); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := use(env); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	return verifyVisibleLinuxSelector(esp, env)
}
