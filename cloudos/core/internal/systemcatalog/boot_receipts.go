package systemcatalog

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
)

const (
	bootReceiptFile  = "boot-verified.mac"
	bootReceiptLimit = 64
)

// bootReceipts are keyed MACs over a registered digest and the observed file
// identity, size, mtime and (on Linux) ctime recorded when a full SHA-256
// matched. Any write or replacement changes the MAC input and forces a full
// hash again; a missing or corrupt receipt file only costs time.
type bootReceipts [][]byte

func (store *store) bootReceipt(pool, id string, artifact Artifact, info os.FileInfo) []byte {
	message, _ := json.Marshal([]any{pool, id, artifact.Role, artifact.Name, artifact.SHA256, artifact.Bytes, artifact.FileID, artifact.Modified.UnixNano(), changeStamp(info)})
	mac := hmac.New(sha256.New, store.key)
	_, _ = mac.Write([]byte("cloudos-boot-verified-v1\x00"))
	_, _ = mac.Write(message)
	return mac.Sum(nil)
}

func (store *store) loadBootReceipts() bootReceipts {
	control := *store
	control.root = store.control
	content, err := control.readFile(bootReceiptFile, bootReceiptLimit*sha256.Size)
	if err != nil || len(content)%sha256.Size != 0 {
		return nil
	}
	receipts := make(bootReceipts, 0, len(content)/sha256.Size)
	for offset := 0; offset < len(content); offset += sha256.Size {
		receipts = append(receipts, content[offset:offset+sha256.Size])
	}
	return receipts
}

func (receipts bootReceipts) has(mac []byte) bool {
	for _, receipt := range receipts {
		if hmac.Equal(receipt, mac) {
			return true
		}
	}
	return false
}

func sameBootReceipts(first, second bootReceipts) bool {
	if len(first) != len(second) {
		return false
	}
	for _, receipt := range first {
		if !second.has(receipt) {
			return false
		}
	}
	return true
}

func (store *store) currentBootReceipts(state *state) bootReceipts {
	if state == nil || state.PoolID == "" {
		return nil
	}
	var current bootReceipts
	for id, instance := range state.Instances {
		for _, artifact := range instance.Artifacts {
			file, info, err := store.openRegular(filepath.Join(store.instanceDir(id), artifact.Name), os.O_RDONLY)
			if err != nil {
				continue
			}
			if artifact.checkHandle(file, info) == nil && changeStamp(info) >= 0 {
				current = append(current, store.bootReceipt(state.PoolID, id, artifact, info))
			}
			file.Close()
		}
	}
	return current
}

func (store *store) saveBootReceipts(state *state, previous, current bootReceipts) error {
	keep := store.currentBootReceipts(state)
	next := make(bootReceipts, 0, min(len(keep), bootReceiptLimit))
	for _, receipt := range current {
		if len(next) >= bootReceiptLimit {
			break
		}
		if keep.has(receipt) && !next.has(receipt) {
			next = append(next, receipt)
		}
	}
	for _, receipt := range previous {
		if len(next) >= bootReceiptLimit {
			break
		}
		if keep.has(receipt) && !next.has(receipt) {
			next = append(next, receipt)
		}
	}
	if len(next) == 0 || sameBootReceipts(previous, next) {
		return nil
	}
	return store.replace(bootReceiptFile, bytes.Join(next, nil))
}

// recordBootReceipts is called only after the caller fully hashed the named
// roles against the inventory while holding the catalog write lock.
func (store *store) recordBootReceipts(state *state, id string, roles ...Role) {
	instance, ok := state.Instances[id]
	if !ok || state.PoolID == "" {
		return
	}
	var current [][]byte
	for _, artifact := range instance.Artifacts {
		if len(roles) != 0 && !slices.Contains(roles, artifact.Role) {
			continue
		}
		file, info, err := store.openRegular(filepath.Join(store.instanceDir(id), artifact.Name), os.O_RDONLY)
		if err != nil {
			continue
		}
		if artifact.checkHandle(file, info) == nil && changeStamp(info) >= 0 {
			current = append(current, store.bootReceipt(state.PoolID, id, artifact, info))
		}
		file.Close()
	}
	_ = store.saveBootReceipts(state, store.loadBootReceipts(), current)
}
