package factorynative

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"syscall"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/linuxboot"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

const (
	linuxBootMemoName  = ".boot-verified"
	linuxBootMemoLimit = 64
)

// linuxBootMemo stores a random key followed by keyed MACs of published Linux
// files whose full SHA-256 matched. Each MAC binds the pool, file name,
// registered digest and the observed inode, size, mtime and ctime, so any
// write or replacement forces a full hash again. The device number is left
// out because ntfs-3g mounts get a new anonymous device on every boot. A
// missing or corrupt memo only costs time.
type linuxBootMemo struct {
	root  *os.Root
	pool  string
	key   []byte
	macs  [][]byte
	added bool
}

func openLinuxBootMemo(root *os.Root, pool string) *linuxBootMemo {
	memo := &linuxBootMemo{root: root, pool: pool}
	if file, err := root.OpenFile(linuxBootMemoName, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0); err == nil {
		info, statErr := file.Stat()
		if statErr == nil && rootOwned(info, false) && info.Mode().Perm() == 0600 {
			size := info.Size()
			if size >= sha256.Size && size%sha256.Size == 0 && size <= (1+linuxBootMemoLimit)*sha256.Size {
				if raw, err := fileBound(file, size); err == nil && int64(len(raw)) == size {
					memo.key = raw[:sha256.Size]
					for offset := sha256.Size; offset < len(raw); offset += sha256.Size {
						memo.macs = append(memo.macs, raw[offset:offset+sha256.Size])
					}
				}
			}
		}
		file.Close()
	}
	if memo.key == nil {
		memo.key = make([]byte, sha256.Size)
		if _, err := rand.Read(memo.key); err != nil {
			return nil
		}
	}
	return memo
}

func (memo *linuxBootMemo) mac(name string, receipt linuxboot.FileReceipt, info os.FileInfo) []byte {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	message, err := json.Marshal([]any{"cloudos/linux-boot-verified/v1", memo.pool, name, receipt.Size, receipt.SHA256, stat.Ino, info.Size(), info.ModTime().UnixNano(), stat.Ctim.Nano()})
	if err != nil {
		return nil
	}
	mac := hmac.New(sha256.New, memo.key)
	mac.Write(message)
	return mac.Sum(nil)
}

func (memo *linuxBootMemo) has(mac []byte) bool {
	for _, known := range memo.macs {
		if hmac.Equal(known, mac) {
			return true
		}
	}
	return false
}

func (memo *linuxBootMemo) Known(name string, receipt linuxboot.FileReceipt, info os.FileInfo) bool {
	mac := memo.mac(name, receipt, info)
	return mac != nil && memo.has(mac)
}

func (memo *linuxBootMemo) Remember(name string, receipt linuxboot.FileReceipt, before, after os.FileInfo) {
	mac := memo.mac(name, receipt, after)
	if mac == nil || !hmac.Equal(mac, memo.mac(name, receipt, before)) || memo.has(mac) {
		return
	}
	memo.macs = append([][]byte{mac}, memo.macs...)
	if len(memo.macs) > linuxBootMemoLimit {
		memo.macs = memo.macs[:linuxBootMemoLimit]
	}
	memo.added = true
}

func (memo *linuxBootMemo) save() error {
	if memo == nil || !memo.added {
		return nil
	}
	content := bytes.Join(append([][]byte{memo.key}, memo.macs...), nil)
	tmp := linuxBootMemoName + "-" + rand.Text()
	out, err := memo.root.OpenFile(tmp, os.O_WRONLY|os.O_EXCL|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer memo.root.Remove(tmp)
	if err := errors.Join(writeAll(out, content), out.Sync(), out.Close()); err != nil {
		return err
	}
	if err := memo.root.Rename(tmp, linuxBootMemoName); err != nil {
		return err
	}
	memo.added = false
	return syncFactoryDir(memo.root)
}

// RememberImportedLinuxFiles records published files of the given slots whose
// SHA-256 was just checked by an import or LAN install, so the first boot
// after import does not hash them again. Callers must hold the pool lock and
// only pass slots whose every member was hashed in the same operation. An
// empty slot list means every slot of the instance.
func RememberImportedLinuxFiles(root, cacheRoot *os.Root, part, fsid, id string, slots ...string) error {
	entry, err := linuxstore.Get(root, id)
	if err != nil {
		return err
	}
	var instance *os.Root
	if entry.CachePARTUUID != "" {
		if cacheRoot == nil {
			return errors.New("missing WINCACHE root for Linux boot memo")
		}
		instance, err = factoryDir(cacheRoot, cachelayout.LinuxDir(id))
		if err != nil {
			return err
		}
		defer instance.Close()
	}
	memo := openLinuxBootMemo(root, part+"/"+fsid)
	if memo == nil {
		return errors.New("Linux boot memo unavailable")
	}
	for _, asset := range entry.Members {
		slot := strings.ToLower(asset.Slot)
		if len(slots) > 0 && !containsSlot(slots, slot) {
			continue
		}
		targetRoot, relative := root, id+"/"+slot+"/"+asset.Kind
		if entry.CachePARTUUID != "" && asset.Kind == "root.ext4" {
			targetRoot, relative = instance, slot+"/"+asset.Kind
		}
		file, err := targetRoot.OpenFile(relative, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		info, err := file.Stat()
		file.Close()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() != asset.Size {
			return errors.New("imported Linux file does not match its receipt")
		}
		receipt := linuxboot.FileReceipt{Size: asset.Size, SHA256: asset.SHA256}
		memo.Remember("/cloudos-linux/"+id+"/"+slot+"/"+asset.Kind, receipt, info, info)
	}
	return memo.save()
}

func containsSlot(slots []string, slot string) bool {
	for _, candidate := range slots {
		if strings.EqualFold(candidate, slot) {
			return true
		}
	}
	return false
}
