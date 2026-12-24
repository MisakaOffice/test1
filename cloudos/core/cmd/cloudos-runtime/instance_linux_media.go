package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/linuxbundle"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

type linuxMediaPool struct {
	root, tickets *os.Root
	poolDir       string
	part, fsid    string
	available     int64
	cache         *linuxstore.CachePool
}
type linuxPoolUse func(context.Context, bool, func(linuxMediaPool) error) error

func linuxUpdatePreview(root *os.Root, id string, info linuxbundle.Info) (map[string]any, error) {
	if err := linuxstore.CheckIncrementalParent(root, id, info.Manifest); err != nil {
		return nil, err
	}
	var size int64
	for _, member := range info.Manifest.Members[3:] {
		size += member.Size
	}
	return map[string]any{"manifestSha256": info.HexDigest(), "sourceSystem": info.Manifest.Release.SystemID,
		"revision": info.Manifest.Release.Revision, "slot": "V1", "bytes": size}, nil
}

func withLinuxMediaInstance(ctx context.Context, id string, use func(*os.Root, linuxstore.Row) error) error {
	return withInstalledLinuxMedia(ctx, false, func(pool linuxMediaPool) error {
		row, err := linuxstore.Get(pool.root, id)
		if err != nil {
			return err
		}
		if row.PoolPARTUUID != pool.part || row.FSUUID != pool.fsid || (row.CachePARTUUID != "" && (pool.cache == nil || pool.cache.PARTUUID != row.CachePARTUUID)) {
			return errors.New("Linux 实例与本机存储池登记不符")
		}
		if row.HasPendingTx || row.Draft != nil {
			return errors.New("请先处理 Linux 未决事务或更新草稿")
		}
		return use(pool.root, row)
	})
}

func linuxMediaAvailable(blocks, available, unit uint64) (int64, error) {
	const reserve = 12 << 30
	if blocks == 0 || unit == 0 || available > blocks || blocks > math.MaxInt64/unit {
		return 0, errors.New("Linux 池返回了无效的容量")
	}
	return max(int64(0), int64(available*unit)-reserve), nil
}

type linuxTicket struct {
	Token, Binding string
	Expires        int64
}

const pendingLinuxTicket = "pending.json"

func issueLinuxTicket(root *os.Root, binding string) (string, error) {
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(nonce[:])
	data, err := json.Marshal(linuxTicket{token, binding, time.Now().Add(15 * time.Minute).Unix()})
	if err != nil {
		return "", err
	}
	const temporary = "new.json"
	if err = root.Remove(temporary); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer root.Remove(temporary)
	_, err = file.Write(data)
	if err = errors.Join(err, file.Close()); err != nil {
		return "", err
	}
	if err = root.Rename(temporary, pendingLinuxTicket); err != nil {
		return "", err
	}
	return token, nil
}

func consumeLinuxTicket(root *os.Root, token, binding string) error {
	rejected := errors.New("确认已过期或映像、名称、目标池已变化，请重新预览")
	file, err := root.Open(pendingLinuxTicket)
	if err != nil {
		return rejected
	}
	data, err := io.ReadAll(io.LimitReader(file, 1025))
	err = errors.Join(err, file.Close())
	var ticket linuxTicket
	if err != nil || len(data) > 1024 || json.Unmarshal(data, &ticket) != nil || ticket.Token != token || ticket.Binding != binding || time.Now().Unix() >= ticket.Expires {
		return rejected
	}
	return root.Remove(pendingLinuxTicket)
}

func linuxMedia(ctx context.Context, op, device, file, name, token string, reader io.ReaderAt, size int64, withPool linuxPoolUse) (any, bool, error) {
	matched, err := linuxbundle.Recognize(ctx, reader, size)
	if err != nil || !matched {
		return nil, matched, err
	}
	info, err := linuxbundle.Preview(ctx, reader, size)
	if err != nil {
		return nil, true, err
	}
	if (op != "pool-preview" && op != "pool-add") || name == "" || !utf8.ValidString(name) || strings.TrimSpace(name) != name || utf8.RuneCountInString(name) > 64 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return nil, true, errors.New("无效的 Linux 系统导入请求")
	}
	if op == "pool-add" {
		if raw, err := hex.DecodeString(token); err != nil || len(raw) != 32 {
			return nil, true, errors.New("请先预览并确认导入")
		}
	}
	var total, p3Needed, cacheNeeded int64
	for _, member := range info.Manifest.Members {
		total += member.Size
		if member.Kind == "root.ext4" {
			cacheNeeded += member.Size
		} else {
			p3Needed += member.Size
		}
	}
	var result any
	err = withPool(ctx, op == "pool-add", func(pool linuxMediaPool) error {
		if pool.cache != nil {
			if pool.available < p3Needed || pool.cache.Available < cacheNeeded {
				return errors.New("P3 引导区或 WINCACHE 映像池空间不足：保留安全余量后无法导入")
			}
		} else if pool.available < total {
			return errors.New("Linux 池空间不足：保留系统安全余量后无法导入")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		cachePart := ""
		if pool.cache != nil {
			cachePart = pool.cache.PARTUUID
		}
		data, err := json.Marshal([]any{"cloudos/linux-import/v1", device, file, name, size, info.HexDigest(), pool.part, pool.fsid, cachePart})
		if err != nil {
			return err
		}
		hash := sha256.Sum256(data)
		binding := hex.EncodeToString(hash[:])
		if op == "pool-preview" {
			ticket, err := issueLinuxTicket(pool.tickets, binding)
			if err != nil {
				return err
			}
			slot := "V0"
			if len(info.Manifest.Members) == 6 {
				slot = "V1"
			}
			result = map[string]any{"token": ticket, "sourceSystem": info.Manifest.Release.SystemID, "slot": slot, "bytes": total, "bootNote": "仅导入已确认的 Linux 映像，不启动、不设置引导；启动须另行预检和审批。"}
			return nil
		}
		if err := consumeLinuxTicket(pool.tickets, token, binding); err != nil {
			return err
		}
		row, err := linuxstore.ImportWithCache(ctx, pool.root, pool.poolDir, pool.part, pool.fsid, name, reader, size, info.Digest, pool.available, pool.cache)
		if err != nil {
			return err
		}
		var cacheRoot *os.Root
		if pool.cache != nil {
			cacheRoot = pool.cache.Root
		}
		_ = factorynative.RememberImportedLinuxFiles(pool.root, cacheRoot, pool.part, pool.fsid, row.InstanceID)
		result = map[string]string{"instanceId": row.InstanceID, "name": row.Name}
		return nil
	})
	return result, true, err
}
