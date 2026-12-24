package linuxstore

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/linuxbundle"
)

func LANHistory(root *os.Root, id, v0Digest, v1Digest string) (imagerelease.History, error) {
	if err := requireNoPendingTx(root, id); err != nil {
		return imagerelease.History{}, err
	}
	entry, err := loadReceipt(root, id)
	if err != nil {
		return imagerelease.History{}, err
	}
	return lanHistory(entry, v0Digest, v1Digest)
}

func lanHistory(entry receipt, v0, v1 string) (imagerelease.History, error) {
	release := entry.Manifest.Release
	if (len(entry.Manifest.Members) == 6) != (v1 != "") {
		return imagerelease.History{}, ErrLineageConflict
	}
	if v1 == "" {
		return imagerelease.New("linux-"+release.SystemID, v0, release.LineageID, v0)
	}
	if release.Revision > imagerelease.MaxRecords {
		return imagerelease.History{}, fmt.Errorf("%w: Linux LAN history limit", ErrLineageConflict)
	}
	ancestors := lanAncestors(entry, v1)
	initial := v1
	if len(ancestors) > 0 {
		initial = ancestors[0]
	}
	history, err := imagerelease.New("linux-"+release.SystemID, v0, release.LineageID, initial)
	if err != nil || len(ancestors) == 0 {
		return history, err
	}
	for _, digest := range ancestors[1:] {
		history, err = history.Append(digest)
		if err != nil {
			return imagerelease.History{}, err
		}
	}
	return history.Append(v1)
}

func lanAncestors(entry receipt, firstKnownV1 string) []string {
	revision := entry.Manifest.Release.Revision
	if len(entry.Ancestors) != 0 || revision == 1 {
		return entry.Ancestors
	}
	missing := make([]string, revision-1)
	for index := range missing {
		marker := fmt.Sprintf("cloudos/linux-lan/missing-ancestor/v1\x00%s/%d/%d", firstKnownV1, revision, index+1)
		digest := sha256.Sum256([]byte(marker))
		missing[index] = hex.EncodeToString(digest[:])
	}
	return missing
}

func wireDigest(ctx context.Context, root *os.Root, cache *CachePool, dir string, entry receipt, slot string) (string, error) {
	release := entry.Manifest.Release
	members := entry.Manifest.Members[:3]
	if slot == "V1" {
		members = entry.Manifest.Members[3:]
	} else {
		release.Revision = 1
	}
	members = append([]linuxbundle.Member(nil), members...)
	for index := range members {
		members[index].Stored, members[index].Codec = members[index].Size, "none"
	}
	body, err := json.Marshal(struct {
		Slot      string               `json:"slot"`
		SystemID  string               `json:"systemID"`
		LineageID string               `json:"lineageID"`
		Revision  uint64               `json:"revision"`
		Members   []linuxbundle.Member `json:"members"`
	}{slot, release.SystemID, release.LineageID, release.Revision, members})
	if err != nil || len(body) > 4096-12 || len(members) != 3 {
		return "", ErrLineageConflict
	}
	var header [4096]byte
	copy(header[:], "CLDLNXSL")
	binary.BigEndian.PutUint32(header[8:], uint32(len(body)))
	copy(header[12:], body)
	digest := sha256.New()
	digest.Write(header[:])
	var total int64
	for _, member := range members {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		file, err := openMember(root, entry, cache, dir, strings.ToLower(slot), member.Kind)
		if err != nil {
			return "", err
		}
		check := sha256.New()
		count, err := io.Copy(io.MultiWriter(check, digest), io.LimitReader(file, member.Size+1))
		file.Close()
		if err != nil {
			return "", err
		}
		if count != member.Size || hex.EncodeToString(check.Sum(nil)) != member.SHA256 {
			return "", fmt.Errorf("Linux LAN %s/%s digest mismatch", slot, member.Kind)
		}
		total += count
	}
	var padding [512]byte
	digest.Write(padding[:(-total)&511])
	return hex.EncodeToString(digest.Sum(nil)), ctx.Err()
}

func retainLANParent(ctx context.Context, root *os.Root, cache *CachePool, current receipt, next *receipt) error {
	if uint64(len(next.Ancestors))+1 == next.Manifest.Release.Revision {
		return nil
	}
	next.Ancestors = nil
	if current.Manifest.Release.Revision >= imagerelease.MaxRecords {
		return nil
	}
	slot := "V0"
	if len(current.Manifest.Members) == 6 {
		slot = "V1"
	} else if current.Manifest.Release.Revision != 1 {
		return nil
	}
	digest, err := wireDigest(ctx, root, cache, current.InstanceID, current, slot)
	if err != nil {
		return err
	}
	next.Ancestors = append(lanAncestors(current, digest), digest)
	return nil
}

func checkLANParent(ctx context.Context, root *os.Root, cache *CachePool, current receipt, incoming linuxbundle.Manifest, history imagerelease.History) error {
	head, ok := history.Latest()
	if !ok || history.Validate() != nil || head.Revision != incoming.Release.Revision ||
		!validLocalSuccessor(current, incoming, len(history.Records)-1) {
		return ErrLineageConflict
	}
	v0, err := wireDigest(ctx, root, cache, current.InstanceID, current, "V0")
	if err != nil {
		return err
	}
	if head.V0Digest != v0 || head.LineageID != incoming.Release.LineageID || head.SystemID != "linux-"+incoming.Release.SystemID {
		return ErrLineageConflict
	}
	if len(current.Manifest.Members) == 3 {
		return nil
	}
	v1, err := wireDigest(ctx, root, cache, current.InstanceID, current, "V1")
	if err != nil {
		return err
	}
	local, err := lanHistory(current, v0, v1)
	if err != nil || imagerelease.Compare(local, history).Relation != imagerelease.Behind {
		return ErrLineageConflict
	}
	return nil
}

func validLocalSuccessor(current receipt, child linuxbundle.Manifest, ancestors int) bool {
	prior, target := current.Manifest.Release, child.Release
	if len(child.Members) != 6 || target.SystemID != prior.SystemID || target.LineageID != prior.LineageID {
		return false
	}
	if len(current.Manifest.Members) == 6 && target.Revision <= prior.Revision {
		return false
	}
	if target.Revision != prior.Revision+1 && uint64(ancestors)+1 != target.Revision {
		return false
	}
	for index, member := range current.Manifest.Members[:3] {
		if member.Size != child.Members[index].Size || member.SHA256 != child.Members[index].SHA256 {
			return false
		}
	}
	return target.Revision == 1 && target.ParentSHA256 == "" || target.ParentSHA256 == current.Digest
}

func historyAncestors(history imagerelease.History) []string {
	var ancestors []string
	for index := 1; index < len(history.Records); index++ {
		ancestors = append(ancestors, history.Records[index-1].V1Digest)
	}
	return ancestors
}

func importLANHistory(ctx context.Context, root *os.Root, cache *CachePool, stage string, entry *receipt, history imagerelease.History) error {
	head, ok := history.Latest()
	if !ok || history.Validate() != nil || head.ParentID != entry.Manifest.Release.ParentSHA256 {
		return ErrLineageConflict
	}
	v0, err := wireDigest(ctx, root, cache, stage, *entry, "V0")
	if err != nil {
		return err
	}
	if v0 != head.V0Digest {
		return ErrLineageConflict
	}
	return acceptLANHead(ctx, root, cache, stage, entry, history)
}

func acceptLANHead(ctx context.Context, root *os.Root, cache *CachePool, stage string, entry *receipt, history imagerelease.History) error {
	head, ok := history.Latest()
	release := entry.Manifest.Release
	if !ok || head.SystemID != "linux-"+release.SystemID || head.LineageID != release.LineageID || head.Revision != release.Revision {
		return ErrLineageConflict
	}
	v1, err := wireDigest(ctx, root, cache, stage, *entry, "V1")
	if err != nil {
		return err
	}
	if v1 != head.V1Digest {
		return ErrLineageConflict
	}
	entry.Ancestors = historyAncestors(history)
	return nil
}
