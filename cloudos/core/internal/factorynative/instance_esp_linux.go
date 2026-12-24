package factorynative

import (
	"context"
	"errors"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func withInstanceESP(ctx context.Context, state identity, target InstanceBCDTarget, write bool, use func(*os.Root) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	registered, _, err := target.binding()
	if err != nil {
		return err
	}
	if err := validateOuter(registered, state.disk.table); err != nil {
		return err
	}
	current, err := findDisk(ctx, registered)
	if err != nil {
		return err
	}
	if !sameDisk(current, state.disk) {
		return errors.New("factory disk identity changed before ESP mount")
	}
	return withOfflineESP(ctx, current.parts[0], write, use)
}

func deployInstanceESP(ctx context.Context, state identity, target InstanceBCDTarget, instance systemcatalog.Instance, bcd []byte) error {
	return withInstanceESP(ctx, state, target, true, func(root *os.Root) error { return deployInstanceESPRoot(ctx, root, target, instance, bcd) })
}

func verifyInstanceESP(ctx context.Context, state identity, target InstanceBCDTarget, instance systemcatalog.Instance) error {
	return withInstanceESP(ctx, state, target, false, func(root *os.Root) error { return verifyInstanceESPRoot(root, target, instance) })
}

const espReadFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

func singleESPLink(_ *os.File, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1
}

func syncESPDirectory(dir *os.Root) error { return syncFactoryDir(dir) }

func renameESPNoReplace(pool, dir *os.Root, stage, name string) error {
	var renameat2 uintptr
	switch runtime.GOARCH {
	case "amd64":
		renameat2 = 316
	case "arm64", "riscv64", "loong64":
		renameat2 = 276
	default:
		return errors.ErrUnsupported
	}
	from, err := syscall.BytePtrFromString(stage)
	if err != nil {
		return err
	}
	to, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	parent, err := pool.Open(".")
	if err != nil {
		return err
	}
	defer parent.Close()
	dest, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer dest.Close()
	for {
		_, _, errno := syscall.Syscall6(renameat2, parent.Fd(), uintptr(unsafe.Pointer(from)), dest.Fd(), uintptr(unsafe.Pointer(to)), 1, 0)
		switch errno {
		case 0:
			return nil
		case syscall.EINTR:
			continue
		default:
			return &os.LinkError{Op: "renameat2 noreplace", Old: stage, New: name, Err: errno}
		}
	}
}
