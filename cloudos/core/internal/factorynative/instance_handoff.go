package factorynative

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/vhdx"
)

type PendingWindowsInstanceBoot struct {
	SchemaVersion int    `json:"schemaVersion"`
	InstanceID    string `json:"instanceId"`
	Token         string `json:"token"`
	FirmwareEntry string `json:"firmwareEntry"`
	Mode          string `json:"mode"`
	TargetSlot    string `json:"targetSlot,omitempty"`
}

const pendingWindowsBootFile = "pending-win-boot.json"

var windowsBootEntry = regexp.MustCompile(`^Boot[0-9A-F]{4}$`)

func (rec PendingWindowsInstanceBoot) valid() bool {
	return rec.SchemaVersion == 1 && p3InstanceID.MatchString(rec.InstanceID) && strings.Trim(rec.InstanceID, "0") != "" &&
		p3InstanceID.MatchString(rec.Token) && strings.Trim(rec.Token, "0") != "" && windowsBootEntry.MatchString(rec.FirmwareEntry) &&
		(rec.Mode == "persist" && rec.TargetSlot == "" || rec.Mode == "restore" && (rec.TargetSlot == "" || rec.TargetSlot == "V0" || rec.TargetSlot == "V1"))
}

func writePendingWindowsBoot(controlDir string, rec PendingWindowsInstanceBoot) error {
	rec.SchemaVersion = 1
	if !rec.valid() {
		return errors.New("无效的 Windows 启动回执")
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(controlDir, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(controlDir)
	if err != nil {
		return err
	}
	defer root.Close()
	tmp := ".pending-win-boot-" + rec.Token + ".tmp"
	file, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = file.Write(raw)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := renameESPNoReplace(root, root, tmp, pendingWindowsBootFile); err != nil {
		return err
	}
	return syncCompositionDir(root)
}

func readPendingWindowsBoot(controlDir string) (*PendingWindowsInstanceBoot, error) {
	name := filepath.Join(controlDir, pendingWindowsBootFile)
	before, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > 4096 {
		return nil, errors.New("无效的 Windows 启动回执文件")
	}
	file, err := os.OpenFile(name, os.O_RDONLY|espReadFlags, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !sameSnapshot(before, info) || !singleESPLink(file, info) {
		return nil, errors.New("Windows 启动回执已改变或存在其他链接")
	}
	var rec PendingWindowsInstanceBoot
	decoder := json.NewDecoder(io.LimitReader(file, 4097))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&rec) != nil || decoder.Decode(new(any)) != io.EOF || !rec.valid() {
		return nil, errors.New("损坏的 Windows 实例待返回启动记录")
	}
	return &rec, nil
}

func clearPendingWindowsBoot(controlDir string) error {
	root, err := os.OpenRoot(controlDir)
	if err != nil {
		return err
	}
	defer root.Close()
	err = root.Remove(pendingWindowsBootFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return errors.Join(err, syncCompositionDir(root))
}

// verifyReturnedActiveVHDX validates that the returned active differencing disk
// still chains exclusively to the instance's selected parent slot. An
// unreplayed VHDX log is accepted because Windows replays it when the leaf is
// attached again after an unclean shutdown.
func verifyReturnedActiveVHDX(slot string) func(io.ReaderAt) error {
	parentName := baseName
	if slot == "V1" {
		parentName = imagebundle.V1Filename
	}
	return func(reader io.ReaderAt) error {
		sr, ok := reader.(*io.SectionReader)
		if !ok {
			return errors.New("expected bounded section reader for active VHDX")
		}
		info, err := readEnvelope(sr, sr.Size())
		if err != nil {
			return fmt.Errorf("核验返回工作盘 VHDX 失败: %w", err)
		}
		if !info.HasParent || info.Parent == nil || len(info.Parent.Entries) != 2 {
			return errors.New("返回的工作盘不再是受控单父盘差分映像")
		}
		rel := info.Parent.Entries[vhdx.ParentKeyRelativePath]
		if rel != `.\`+parentName && rel != parentName {
			return fmt.Errorf("返回的工作盘父路径 %q 与预期还原点 %s 不匹配", rel, parentName)
		}
		return nil
	}
}

// resetInstanceActiveLeaf recreates a clean empty differencing active.vhdx chained to the instance's selected parent slot.
func resetInstanceActiveLeaf(ctx context.Context, instanceBackingDir, slot string) error {
	return writeInstanceActiveLeaf(ctx, instanceBackingDir, slot, nil)
}

func writeInstanceActiveLeaf(ctx context.Context, instanceBackingDir, slot string, expected os.FileInfo) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if slot != "V0" && slot != "V1" {
		return errors.New("无效的 Windows 还原点")
	}
	parentName := baseName
	if slot == "V1" {
		parentName = imagebundle.V1Filename
	}
	parentPath := filepath.Join(instanceBackingDir, parentName)
	parent, err := vhdx.Inspect(parentPath)
	if err != nil {
		return err
	}
	if parent.HasPendingLog() {
		return errors.New("parent VHDX has an unreplayed log")
	}
	file, err := os.CreateTemp("", "cloudos-active-reset-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := writeBlankInstanceLeaf(ctx, file, parent, parentName); err != nil {
		return err
	}
	if err := vhdx.VerifyChild(parentPath, file.Name()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	activePath := filepath.Join(instanceBackingDir, activeName)
	flags := os.O_RDWR | espReadFlags
	if expected == nil {
		expected, err = os.Lstat(activePath)
		if errors.Is(err, os.ErrNotExist) {
			flags |= os.O_CREATE | os.O_EXCL
		} else if err != nil {
			return err
		}
	}
	active, err := os.OpenFile(activePath, flags, 0600)
	if err != nil {
		return err
	}
	defer active.Close()
	info, err := active.Stat()
	if err != nil || !info.Mode().IsRegular() || !singleESPLink(active, info) || expected != nil && !sameSnapshot(expected, info) {
		return errors.New("Windows 工作盘身份已改变")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	size, err := io.Copy(active, file)
	if err != nil {
		return err
	}
	if err := active.Truncate(size); err != nil {
		return err
	}
	if err := active.Sync(); err != nil {
		return err
	}
	return vhdx.VerifyChild(parentPath, activePath)
}

func writeBlankInstanceLeaf(ctx context.Context, file *os.File, parent *vhdx.Info, parentName string) error {
	opts := vhdx.CreateOptions{
		VirtualDiskSize:    parent.VirtualDiskSize,
		LogicalSectorSize:  parent.LogicalSectorSize,
		PhysicalSectorSize: parent.PhysicalSectorSize,
		VirtualDiskID:      parent.VirtualDiskID,
		Parent: &vhdx.ParentSpec{
			DataWriteGUID: parent.DataWriteGUID,
			RelativePath:  `.\` + parentName,
		},
	}
	return vhdx.WriteDifferencing(ctx, file, opts, slices.Values([]uint64{}), func(uint64, []byte) (bool, error) {
		return false, errors.New("unexpected block in empty differencing child")
	})
}
