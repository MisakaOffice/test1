package imagegrant

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

func grantRoot(create bool) (*os.Root, error) {
	if os.Geteuid() != 0 || os.Getuid() != 0 {
		return nil, errors.New("maintenance grants require root")
	}
	const directory = "cloudos-image-grants"
	fd, err := syscall.Open("/run", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer syscall.Close(fd)
	var st syscall.Stat_t
	var mount syscall.Statfs_t
	if err = errors.Join(syscall.Fstat(fd, &st), syscall.Fstatfs(fd, &mount)); err != nil || st.Uid != 0 || st.Mode&0022 != 0 || mount.Type != 0x01021994 {
		return nil, errors.New("expected a protected tmpfs /run")
	}
	if create {
		if err = syscall.Mkdirat(fd, directory, 0700); err != nil && !errors.Is(err, syscall.EEXIST) {
			return nil, err
		}
	}
	child, err := syscall.Openat(fd, directory, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer syscall.Close(child)
	var sub syscall.Stat_t
	if err = syscall.Fstat(child, &sub); err != nil || sub.Uid != 0 || sub.Dev != st.Dev || sub.Mode&07777 != 0700 {
		return nil, errors.New("invalid administrator grant directory")
	}
	return os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", child))
}

func Consume(system, action string) error {
	root, err := grantRoot(false)
	if err == nil {
		defer root.Close()
		err = consume(root, system, action, time.Now())
	}
	if err != nil {
		return fmt.Errorf("此操作需要管理员在本机授权（两分钟内单次有效）：cloudos-image-authorize %s %s：%w", system, action, err)
	}
	return nil
}

func Issue(system, action string) error {
	if os.Getenv("SUDO_USER") == "tci" {
		return errors.New("the kiosk cannot issue administrator grants")
	}
	root, err := grantRoot(true)
	if err != nil {
		return err
	}
	defer root.Close()
	return issue(root, system, action, time.Now())
}
