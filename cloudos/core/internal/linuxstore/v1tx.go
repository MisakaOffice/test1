package linuxstore

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/linuxbundle"
)

type v1Store struct {
	*os.Root
	dir, stage, live, backup, staged string
}

func v1Stores(root *os.Root, cache *CachePool, id, stage string) []v1Store {
	store := func(pool *os.Root, dir, staging string) v1Store {
		return v1Store{pool, dir, staging, path.Join(dir, "v1"), path.Join(dir, ".old-v1"), path.Join(staging, "v1")}
	}
	p3 := store(root, id, stage)
	if cache != nil {
		return []v1Store{store(cache.Root, cachelayout.LinuxDir(id), cacheDirectory(id, stage)), p3}
	}
	return []v1Store{p3}
}

func publishFault(step string) error {
	if PublishFaultHook != nil {
		return PublishFaultHook(step)
	}
	return nil
}

func commitV1(ctx context.Context, root *os.Root, cache *CachePool, current, next receipt, stage, consume string) (Row, error) {
	id := current.InstanceID
	if err := retainLANParent(ctx, root, cache, current, &next); err != nil {
		return Row{}, err
	}
	hadV1 := len(current.Manifest.Members) == 6
	stores := v1Stores(root, cache, id, stage)
	for _, store := range stores {
		if _, err := store.Lstat(store.backup); !errors.Is(err, os.ErrNotExist) {
			return Row{}, fmt.Errorf("unexpected V1 backup: %w", ErrPendingTx)
		}
		stat, err := store.Lstat(store.live)
		if hadV1 && (err != nil || !stat.IsDir()) || !hadV1 && !errors.Is(err, os.ErrNotExist) {
			return Row{}, errors.New("V1 directory does not match receipt")
		}
		if err := syncDirectory(store.Root, store.staged); err != nil {
			return Row{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return Row{}, err
	}
	tx := pendingTx{
		Kind: "publish-v1", InstanceID: id, StageDir: stage, ConsumePath: consume,
		TargetDigest: next.Digest, NextReceipt: &next,
	}
	if err := writeTx(root, id, tx); err != nil {
		return Row{}, err
	}
	if err := publishFault("after-tx-journal"); err != nil {
		return Row{}, err
	}
	for _, store := range stores {
		if hadV1 {
			if err := store.Rename(store.live, store.backup); err != nil {
				return Row{}, err
			}
			if err := syncDirectory(store.Root, store.dir); err != nil {
				return Row{}, err
			}
		}
		if store.Root != root {
			if err := publishFault("after-cache-backup-old-v1"); err != nil {
				return Row{}, err
			}
		}
	}
	if err := publishFault("after-backup-old-v1"); err != nil {
		return Row{}, err
	}
	for _, store := range stores {
		if err := store.Rename(store.staged, store.live); err != nil {
			return Row{}, err
		}
		if err := syncDirectory(store.Root, store.dir); err != nil {
			return Row{}, err
		}
		if err := syncDirectory(store.Root, store.stage); err != nil {
			return Row{}, err
		}
		if store.Root != root {
			if err := publishFault("after-cache-install-v1"); err != nil {
				return Row{}, err
			}
		}
	}
	if err := publishFault("after-install-v1"); err != nil {
		return Row{}, err
	}
	if err := verifySlotIntegrityWithCache(ctx, root, id, "v0", next, cache); err != nil {
		return Row{}, err
	}
	if err := verifySlotIntegrityWithCache(ctx, root, id, "v1", next, cache); err != nil {
		return Row{}, err
	}
	if err := ctx.Err(); err != nil {
		return Row{}, err
	}
	if err := writeReceiptAtomic(root, id, next); err != nil {
		return Row{}, err
	}
	if err := publishFault("after-receipt-commit"); err != nil {
		return Row{}, err
	}
	if err := cleanupV1(root, cache, tx, true); err != nil {
		return Row{}, err
	}
	return Get(root, id)
}

func validV1Tx(tx pendingTx, current receipt) bool {
	id := current.InstanceID
	next := tx.NextReceipt
	if tx.Kind != "publish-v1" || tx.InstanceID != id || next == nil || next.InstanceID != id ||
		next.Part != current.Part || next.FS != current.FS || next.CachePart != current.CachePart ||
		len(next.Manifest.Members) != 6 || next.Digest != tx.TargetDigest {
		return false
	}
	digest, err := linuxbundle.ManifestDigest(next.Manifest)
	if err != nil || hex.EncodeToString(digest[:]) != tx.TargetDigest {
		return false
	}
	if current.Digest != tx.TargetDigest && !validLocalSuccessor(current, next.Manifest, len(next.Ancestors)) {
		return false
	}
	prefix := ".inc-"
	if tx.ConsumePath != "" {
		switch tx.ConsumePath {
		case path.Join(id, "draft"), path.Join(id, "persistent", "v0"), path.Join(id, "persistent", "v1"):
		default:
			return false
		}
		prefix = ".publish-"
	}
	nonce, ok := strings.CutPrefix(tx.StageDir, prefix+id+"-")
	_, err = hex.DecodeString(nonce)
	return ok && len(nonce) == 16 && err == nil
}

func RecoverInstanceWithCache(ctx context.Context, root *os.Root, id string, cache *CachePool) error {
	current, err := loadReceipt(root, id)
	if err != nil {
		return err
	}
	if current.CachePart == "" {
		cache = nil
	} else if err := requireMatchingCache(current, cache); err != nil {
		return err
	}
	name := path.Join(id, txFileName)
	stat, err := root.Lstat(name)
	if err != nil || !stat.Mode().IsRegular() || stat.Size() > maxReceiptSize {
		return errors.New("invalid Linux transaction journal file")
	}
	file, err := root.Open(name)
	if err != nil {
		return err
	}
	var tx pendingTx
	decoder := json.NewDecoder(io.LimitReader(file, maxReceiptSize))
	decoder.DisallowUnknownFields()
	valid := decoder.Decode(&tx) == nil && decoder.Decode(new(any)) == io.EOF && validV1Tx(tx, current)
	file.Close()
	if !valid {
		return errors.New("corrupt Linux instance transaction journal; manual maintenance required")
	}
	committed := current.Digest == tx.TargetDigest
	if err := verifySlotIntegrityWithCache(ctx, root, id, "v0", current, cache); err != nil {
		return err
	}
	if !committed {
		for _, store := range v1Stores(root, cache, id, tx.StageDir) {
			stat, err := store.Lstat(store.backup)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if stat != nil && (!stat.IsDir() || len(current.Manifest.Members) != 6) {
				return errors.New("unexpected V1 backup during recovery")
			}
			if stat == nil && len(current.Manifest.Members) == 6 {
				continue
			}
			if err := store.RemoveAll(store.live); err != nil {
				return err
			}
			if stat != nil {
				if err := store.Rename(store.backup, store.live); err != nil {
					return err
				}
			}
		}
	}
	if len(current.Manifest.Members) == 6 {
		if err := verifySlotIntegrityWithCache(ctx, root, id, "v1", current, cache); err != nil {
			return err
		}
	}
	return cleanupV1(root, cache, tx, committed)
}

func cleanupV1(root *os.Root, cache *CachePool, tx pendingTx, committed bool) error {
	id := tx.InstanceID
	if committed && tx.ConsumePath != "" {
		if cache != nil {
			if err := removeCacheLayer(cache, id, tx.ConsumePath); err != nil {
				return err
			}
		}
		if cache == nil || tx.ConsumePath == path.Join(id, "draft") {
			if err := root.RemoveAll(tx.ConsumePath); err != nil {
				return err
			}
		}
	}
	for _, store := range v1Stores(root, cache, id, tx.StageDir) {
		if committed {
			if err := store.RemoveAll(store.backup); err != nil {
				return err
			}
		}
		if err := store.RemoveAll(store.stage); err != nil {
			return err
		}
		if err := syncDirectory(store.Root, store.dir); err != nil {
			return err
		}
		if err := syncDirectory(store.Root, "."); err != nil {
			return err
		}
	}
	if err := root.Remove(path.Join(id, txFileName)); err != nil {
		return err
	}
	return syncDirectory(root, id)
}
