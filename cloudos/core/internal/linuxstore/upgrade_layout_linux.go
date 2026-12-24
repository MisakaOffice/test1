package linuxstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/linuxbundle"
	"clouddesktop/cloudos/core/internal/linuximage"
)

func UpgradeLayoutInitrd(ctx context.Context, p3Mount, instanceID, rootHelperPath, shutdownHelperPath string) (Row, error) {
	if err := ctx.Err(); err != nil {
		return Row{}, err
	}
	if !validID(instanceID) || !filepath.IsAbs(p3Mount) || filepath.Clean(p3Mount) == "/" {
		return Row{}, errors.New("expected an offline P3 mount and a registered Linux instance ID")
	}
	resolved, err := filepath.EvalSymlinks(p3Mount)
	if err != nil || resolved != filepath.Clean(p3Mount) {
		return Row{}, errors.New("invalid or linked offline P3 mount")
	}
	mount, err := os.OpenRoot(resolved)
	if err != nil {
		return Row{}, err
	}
	defer mount.Close()
	info, err := mount.Stat(".")
	if err != nil {
		return Row{}, err
	}
	device := info.Sys().(*syscall.Stat_t).Dev
	if err := checkLayoutPath(mount, "cloudos-linux", os.ModeDir|0700, device); err != nil {
		return Row{}, err
	}
	pool, err := mount.OpenRoot("cloudos-linux")
	if err != nil {
		return Row{}, err
	}
	defer pool.Close()
	parent, err := pool.Open(".")
	if err != nil {
		return Row{}, err
	}
	defer parent.Close()
	if err := syscall.Flock(int(parent.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return Row{}, fmt.Errorf("lock offline Linux pool: %w", err)
	}
	current, err := inspectLayout(pool, instanceID, device)
	if err != nil {
		return Row{}, err
	}
	helper, shutdown, err := linuximage.ReadWinCacheHelpers(rootHelperPath, shutdownHelperPath)
	if err != nil {
		return Row{}, err
	}
	backup := ".layout-backup-" + instanceID + "-" + current.Digest
	if err := pool.Mkdir(backup, 0700); err != nil {
		return Row{}, fmt.Errorf("reserve Linux layout backup: %w", err)
	}
	exchanged := false
	defer func() {
		if !exchanged {
			_ = pool.RemoveAll(backup)
		}
	}()
	stage, err := pool.OpenRoot(backup)
	if err != nil {
		return Row{}, err
	}
	defer stage.Close()
	if err := stage.Mkdir(instanceID, 0700); err != nil {
		return Row{}, err
	}
	next := current
	next.Manifest.Members = append([]linuxbundle.Member(nil), current.Manifest.Members...)
	for index := 0; index < len(next.Manifest.Members); index += 3 {
		slot := strings.ToLower(next.Manifest.Members[index].Slot)
		dir := instanceID + "/" + slot
		if err := stage.Mkdir(dir, 0700); err != nil {
			return Row{}, err
		}
		for _, member := range next.Manifest.Members[index : index+2] {
			name := dir + "/" + member.Kind
			measured, err := stageLayoutMember(ctx, pool, stage, name, member, helper, shutdown)
			if err != nil {
				return Row{}, fmt.Errorf("refresh %s: %w", name, err)
			}
			if member.Kind == "initrd" && member.SHA256 != measured.SHA256 {
				next.Manifest.Members[index+1] = measured
			}
		}
		if err := syncDirectory(stage, dir); err != nil {
			return Row{}, err
		}
	}
	digest, err := linuxbundle.ManifestDigest(next.Manifest)
	if err != nil {
		return Row{}, err
	}
	next.Digest = hex.EncodeToString(digest[:])
	if next.Digest == current.Digest {
		return current.row(), ctx.Err()
	}
	if next.Source == nil {
		next.Source = &current.Manifest
	}
	if err := writeReceiptAtomic(stage, instanceID, next); err != nil {
		return Row{}, err
	}
	staged, err := inspectLayoutInstance(stage, instanceID, device)
	if err != nil || staged.Digest != next.Digest {
		return Row{}, errors.Join(errors.New("invalid staged Linux receipt"), err)
	}
	container, err := stage.Open(".")
	if err != nil {
		return Row{}, err
	}
	defer container.Close()
	if err := errors.Join(container.Sync(), parent.Sync(), ctx.Err()); err != nil {
		return Row{}, err
	}
	if err := exchangeLayout(parent, container, instanceID); err != nil {
		return Row{}, err
	}
	exchanged = true
	if err := errors.Join(container.Sync(), parent.Sync()); err != nil {
		return Row{}, fmt.Errorf("Linux layout exchanged; verify durability and backup %s: %w", backup, err)
	}
	published, err := Get(pool, instanceID)
	if err != nil || published.BundleSHA256 != next.Digest {
		return Row{}, errors.Join(fmt.Errorf("Linux layout exchanged but read-back failed; inspect backup %s", backup), err)
	}
	return published, nil
}

func checkLayoutPath(root *os.Root, name string, mode os.FileMode, device uint64) error {
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if info.Mode() != mode || stat.Dev != device || stat.Uid != uint32(os.Geteuid()) || stat.Gid != uint32(os.Getegid()) || !info.IsDir() && stat.Nlink != 1 {
		return fmt.Errorf("unsafe Linux pool path: %s", name)
	}
	return nil
}

func inspectLayout(pool *os.Root, id string, device uint64) (receipt, error) {
	entry, err := inspectLayoutInstance(pool, id, device)
	if err != nil {
		return receipt{}, err
	}
	if err := checkLayoutPath(pool, ".pool.json", 0600, device); err != nil {
		return receipt{}, err
	}
	identity, err := pool.Open(".pool.json")
	if err != nil {
		return receipt{}, err
	}
	defer identity.Close()
	var registered struct {
		Protocol int `json:"protocol"`
		disklayout.LinuxPoolIdentity
	}
	raw, err := io.ReadAll(io.LimitReader(identity, 4097))
	if err != nil || len(raw) > 4096 || json.Unmarshal(raw, &registered) != nil || registered.Protocol != 1 ||
		!validPool(registered.DiskGUID, registered.CloudPARTUUID) || registered.CloudPARTUUID != entry.Part || registered.FSUUID != entry.FS {
		return receipt{}, errors.New("Linux pool registration does not match instance")
	}
	canonical, err := json.Marshal(registered)
	if err != nil || !bytes.Equal(raw, append(canonical, '\n')) {
		return receipt{}, errors.New("noncanonical Linux pool registration")
	}
	return entry, nil
}

func inspectLayoutInstance(pool *os.Root, id string, device uint64) (receipt, error) {
	if err := checkLayoutPath(pool, id, os.ModeDir|0700, device); err != nil {
		return receipt{}, err
	}
	if err := requireNoPendingTx(pool, id); err != nil {
		return receipt{}, err
	}
	if err := checkLayoutPath(pool, id+"/instance.json", 0600, device); err != nil {
		return receipt{}, err
	}
	entry, err := loadReceipt(pool, id)
	if err != nil {
		return receipt{}, err
	}
	if entry.Draft != nil {
		return receipt{}, ErrDraftActive
	}
	if entry.CachePart == "" {
		return receipt{}, errors.New("not a split WINCACHE Linux instance")
	}
	slots := len(entry.Manifest.Members) / 3
	for _, dir := range []string{id, id + "/v0", id + "/v1"}[:1+slots] {
		if err := checkLayoutPath(pool, dir, os.ModeDir|0700, device); err != nil {
			return receipt{}, err
		}
		file, err := pool.Open(dir)
		if err != nil {
			return receipt{}, err
		}
		entries, err := file.ReadDir(4)
		file.Close()
		want := 2
		if dir == id {
			want = 1 + slots
		}
		if err != nil || len(entries) != want {
			return receipt{}, fmt.Errorf("unexpected Linux pool contents at %s", dir)
		}
		if dir != id {
			for _, kind := range []string{"kernel", "initrd"} {
				if err := checkLayoutPath(pool, dir+"/"+kind, 0600, device); err != nil {
					return receipt{}, err
				}
			}
		}
	}
	return entry, nil
}

func stageLayoutMember(ctx context.Context, pool, stage *os.Root, name string, member linuxbundle.Member, helper, shutdown []byte) (linuxbundle.Member, error) {
	if err := ctx.Err(); err != nil {
		return linuxbundle.Member{}, err
	}
	input, err := pool.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return linuxbundle.Member{}, err
	}
	defer input.Close()
	original := sha256.New()
	count, err := io.Copy(original, io.LimitReader(input, member.Size+1))
	if err != nil || count != member.Size || hex.EncodeToString(original.Sum(nil)) != member.SHA256 {
		return linuxbundle.Member{}, errors.Join(errors.New("published boot asset digest mismatch"), err)
	}
	output, err := stage.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return linuxbundle.Member{}, err
	}
	computed := sha256.New()
	writer := io.MultiWriter(output, computed)
	if member.Kind == "initrd" {
		err = linuximage.RefreshWinCacheInitrd(writer, input, count, helper, shutdown)
	} else {
		_, err = io.CopyN(writer, io.NewSectionReader(input, 0, count), count)
	}
	if err := errors.Join(err, output.Sync(), output.Close(), ctx.Err()); err != nil {
		return linuxbundle.Member{}, err
	}
	measured, err := measureStagedMember(stage, member.Slot, member.Kind, name)
	if err != nil || measured.SHA256 != hex.EncodeToString(computed.Sum(nil)) || member.Kind == "kernel" && measured.SHA256 != member.SHA256 {
		return linuxbundle.Member{}, errors.Join(errors.New("Linux boot asset read-back mismatch"), err)
	}
	return measured, nil
}

func exchangeLayout(live, backup *os.File, id string) error {
	trap := map[string]uintptr{"amd64": 316, "arm64": 276}[runtime.GOARCH]
	if trap == 0 {
		return syscall.ENOSYS
	}
	name, err := syscall.BytePtrFromString(id)
	if err != nil {
		return err
	}
	const renameExchange = 2
	for {
		_, _, errno := syscall.Syscall6(trap, live.Fd(), uintptr(unsafe.Pointer(name)), backup.Fd(), uintptr(unsafe.Pointer(name)), renameExchange, 0)
		if errno == 0 {
			return nil
		}
		if errno != syscall.EINTR {
			return fmt.Errorf("atomic Linux instance exchange: %w", errno)
		}
	}
}
