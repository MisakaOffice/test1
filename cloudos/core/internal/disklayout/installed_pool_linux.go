package disklayout

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

type InstalledPool struct {
	Identity      Identity
	Cache         *os.File
	Control       *os.File
	linuxPool     func(context.Context, func(LinuxPoolIdentity, *os.File) error) error
	linuxSelector func(context.Context, bool, func(*os.File) error) error
	windowsESP    func(context.Context, bool, func(*os.Root, io.ReaderAt, uint64, uint64) error) error
}

func (pool InstalledPool) WithWindowsESP(ctx context.Context, writable bool, use func(root *os.Root, disk io.ReaderAt, size, sector uint64) error) error {
	if pool.windowsESP == nil || use == nil {
		return errors.New("Windows ESP requires a pinned CloudOS installation and callback")
	}
	return pool.windowsESP(ctx, writable, use)
}

func WithInstalledPool(ctx context.Context, use func(InstalledPool) error) (result error) {
	return withInstalledPool(ctx, false, use)
}

// WithReadOnlyCachePool pins an installation whose P4 fell back to a
// read-only NTFS mount. Only boot handoff metadata may be read through it.
func WithReadOnlyCachePool(ctx context.Context, use func(InstalledPool) error) error {
	return withInstalledPool(ctx, true, use)
}

func withInstalledPool(ctx context.Context, readOnly bool, use func(InstalledPool) error) (result error) {
	root, err := os.OpenRoot(nativeMounts.Cloud)
	if err != nil {
		return err
	}
	defer root.Close()
	rootID, err := linuxMountID(nativeMounts.Cloud)
	if err != nil {
		return err
	}
	identity, err := readStandaloneRegistration(root, rootID)
	if err != nil {
		return err
	}
	probe := linuxInspector()
	devices, err := probe.blockDevices(ctx)
	if err != nil {
		return err
	}
	disk, err := matchInstalledDisk(standalonePartitionInventory(devices, identity), identity, probe.block)
	if err != nil {
		return err
	}
	if !deviceName(disk.Name) || !deviceName(disk.Children[3].Name) {
		return errors.New("invalid registered block device name")
	}
	for _, partition := range disk.Children {
		if err := probe.partition(ctx, partition); err != nil {
			return err
		}
	}
	mounts, err := probe.mountTable(ctx)
	if err != nil {
		return err
	}
	cacheMount, err := verifyStandaloneMounts(mounts, disk, probe, rootID)
	if err := cacheMountState(err, readOnly); err != nil {
		return err
	}
	espMount, err := exactMount(mounts, nativeMounts.ESP, disk.Children[0].Number)
	if err != nil {
		return err
	}
	for _, directory := range []string{"var", "var/lib", "mnt"} {
		if err := verifyMountDirectory(root, directory); err != nil {
			return err
		}
	}
	control, err := pinInstalledPoolDirectory(root, "var/lib", rootID)
	if err != nil {
		return err
	}
	defer control.Close()
	cache, err := pinInstalledPoolDirectory(root, "mnt/cloudos-wincache", cacheMount.ID)
	if err != nil {
		return err
	}
	defer cache.Close()
	sequence, err := linuxLocalDiskSequence(disk.Number)
	if err != nil {
		return err
	}
	whole, err := os.OpenFile("/dev/"+disk.Name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer whole.Close()
	partition := disk.Children[3]
	volume, err := os.OpenFile("/dev/"+partition.Name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer volume.Close()
	verify := func() error {
		if err := verifyExpansionDevice(whole, disk, disk.SectorBytes, sequence); err != nil {
			return err
		}
		if err := verifyExpansionDevice(volume, partition, disk.SectorBytes, sequence); err != nil {
			return err
		}
		layout, err := readExpansionGPT(whole, disk.SizeBytes, disk.SectorBytes, identity)
		if err != nil {
			return err
		}
		if err := matchExpansionGeometry(disk, layout); err != nil {
			return err
		}
		if _, _, err := readExpansionNTFS(volume, disk.SectorBytes, partition.SizeBytes); err != nil {
			return err
		}
		table, err := probe.mountTable(ctx)
		if err != nil {
			return err
		}
		currentMount, err := verifyStandaloneMounts(table, disk, probe, rootID)
		if err := cacheMountState(err, readOnly); err != nil || currentMount != cacheMount {
			return errors.Join(errors.New("registered P4 mount changed"), err)
		}
		current, err := readStandaloneRegistration(root, rootID)
		if err != nil || current != identity {
			return errors.Join(errors.New("installed CloudOS registration changed"), err)
		}
		return ctx.Err()
	}
	if err := verify(); err != nil {
		return err
	}
	pool := InstalledPool{Identity: identity, Cache: cache, Control: control}
	pool.linuxSelector = func(ctx context.Context, writable bool, use func(*os.File) error) error {
		if err := verify(); err != nil {
			return err
		}
		return withInstalledSelector(ctx, root, identity, disk, espMount.ID, writable, func(_ *os.Root, env *os.File) error {
			return use(env)
		})
	}
	pool.windowsESP = func(ctx context.Context, writable bool, use func(*os.Root, io.ReaderAt, uint64, uint64) error) error {
		if err := verify(); err != nil {
			return err
		}
		return withInstalledSelector(ctx, root, identity, disk, espMount.ID, writable, func(esp *os.Root, env *os.File) error {
			if err := use(esp, readOnlyDisk{whole}, disk.SizeBytes, disk.SectorBytes); err != nil {
				return err
			}
			if err := verify(); err != nil {
				return err
			}
			if err := verifyIdleLinuxSelector(esp, env); err != nil {
				return err
			}
			return ctx.Err()
		})
	}
	pool.linuxPool = func(ctx context.Context, use func(LinuxPoolIdentity, *os.File) error) error {
		if err := verify(); err != nil {
			return err
		}
		return inspectLinuxPool(ctx, root, rootID, identity, disk, sequence, use)
	}
	if err := use(pool); err != nil {
		return err
	}
	return verify()
}

func pinInstalledPoolDirectory(root *os.Root, directory string, expectedMount uint64) (*os.File, error) {
	file, err := root.OpenFile(directory, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode().Perm()&0022 != 0 {
		return nil, errors.Join(fmt.Errorf("untrusted installed directory %q", directory), err, file.Close())
	}
	if mountID, err := linuxFileMountID(file); err != nil || mountID != expectedMount {
		return nil, errors.Join(fmt.Errorf("unexpected mount for installed directory %q", directory), err, file.Close())
	}
	return file, nil
}

func readStandaloneRegistration(root *os.Root, mountID uint64) (Identity, error) {
	for _, directory := range []string{".", "etc", "etc/tci", "var", "var/lib"} {
		if err := verifyMountDirectory(root, directory); err != nil {
			return Identity{}, err
		}
	}
	for _, conflicting := range []string{"etc/tci/factory-native.json", "etc/tci/desktop-volume.json", "etc/tci/.lan-first-install.pending"} {
		if _, err := root.Lstat(conflicting); !errors.Is(err, os.ErrNotExist) {
			return Identity{}, fmt.Errorf("existing or pending Windows registration: %s", conflicting)
		}
	}
	if err := requireEmptyFactoryStorage(root, mountID); err != nil {
		return Identity{}, err
	}
	file, err := root.OpenFile(registrationRelative, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Identity{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Identity{}, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || stat.Uid != 0 || stat.Nlink != 1 {
		return Identity{}, errors.New("native-vhdx registration is not a protected regular file")
	}
	if actual, err := linuxFileMountID(file); err != nil || actual != mountID {
		return Identity{}, errors.New("native-vhdx registration is not on the running P3")
	}
	const limit = 8 << 10
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit {
		return Identity{}, errors.Join(errors.New("invalid installed registration length"), err)
	}
	return parseStandaloneRegistration(data)
}

func requireEmptyFactoryStorage(root *os.Root, mountID uint64) error {
	const directory = "var/lib/cloudos-factory-native"
	file, err := pinInstalledPoolDirectory(root, directory, mountID)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot verify factory storage: %w", err)
	}
	defer file.Close()
	entries, err := file.Readdirnames(1)
	if len(entries) != 0 || err != io.EOF {
		return errors.New("factory storage is not empty; standalone import is blocked")
	}
	return nil
}
