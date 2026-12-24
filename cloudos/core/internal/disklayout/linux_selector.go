package disklayout

import (
	"bytes"
	"errors"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
)

const linuxSelectorPath = "EFI/debian/cloudos-linux.env"

func verifyVisibleLinuxSelector(esp *os.Root, env *os.File) error {
	locked, err := env.Stat()
	if err != nil {
		return err
	}
	visible, err := esp.Lstat(linuxSelectorPath)
	if err != nil || !visible.Mode().IsRegular() || !os.SameFile(locked, visible) {
		return errors.Join(errors.New("locked Linux selector was replaced"), err)
	}
	return nil
}

func verifyIdleLinuxSelector(esp *os.Root, env *os.File) error {
	if err := verifyVisibleLinuxSelector(esp, env); err != nil {
		return err
	}
	buf := make([]byte, 1025)
	count, err := env.ReadAt(buf, 0)
	if !errors.Is(err, io.EOF) || !bytes.Equal(buf[:count], emptyLinuxEnv()) {
		return errors.New("selector is occupied or changed")
	}
	return nil
}

type readOnlyDisk struct{ disk io.ReaderAt }

func (reader readOnlyDisk) ReadAt(data []byte, offset int64) (int, error) {
	return reader.disk.ReadAt(data, offset)
}

func verifyInstalledESP(table []mountEntry, number string, mountID uint64, writable bool) error {
	mounted, err := exactMount(table, nativeMounts.ESP, number)
	if err != nil || mounted.Filesystem != "vfat" || mountID == 0 || mounted.ID != mountID {
		return errors.New("registered ESP is not mounted at the installed location")
	}
	if writable && (!safeWritableOptions(mounted.VFSOptions) || !safeWritableOptions(mounted.FSOptions)) {
		return errors.New("registered ESP is not writable")
	}
	for _, entry := range table {
		if strings.HasPrefix(entry.Target, nativeMounts.ESP+"/") {
			return errors.New("unexpected nested mount under registered ESP")
		}
	}
	return nil
}

func matchLinuxReturn(state installFirmware, registered string, esp blockDevice, sector uint64) error {
	if !installBootNumber.MatchString(registered) || (sector != 512 && sector != 4096) || !validGUID(esp.PartGUID) || esp.Start512 == 0 || esp.Start512 > math.MaxUint64/512 || (esp.Start512*512)%sector != 0 || esp.SizeBytes == 0 || esp.SizeBytes%sector != 0 {
		return errors.New("invalid installed CloudOS boot registration or ESP extent")
	}
	code, err := strconv.ParseUint(registered, 16, 16)
	if err != nil || code != uint64(state.current) || len(state.order) == 0 || state.order[0] != state.current {
		return errors.New("current and default firmware option must both be the registered CloudOS option")
	}
	plan := Plan{}
	plan.Partitions[0] = Partition{OffsetBytes: esp.Start512 * 512, SizeBytes: esp.SizeBytes}
	want := cloudInstallBootOption(plan, sector, esp.PartGUID)
	if !bytes.Equal(want, state.entries[state.current]) {
		return errors.New("installed firmware option is not bound to this ESP and shim")
	}
	for key, data := range state.entries {
		if key != state.current && bytes.Equal(data, want) {
			return errors.New("duplicate installed firmware option")
		}
	}
	return nil
}
