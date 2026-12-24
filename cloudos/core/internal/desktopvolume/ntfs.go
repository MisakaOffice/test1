package desktopvolume

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

func checkNTFSClean(run func(string, ...string) ([]byte, error), readPrefix func(int, ...string) ([]byte, error)) error {
	if _, err := run("ntfs-3g.probe", "--readonly"); err != nil {
		return fmt.Errorf("C: 的 NTFS 只读探测未通过，请由管理员检查；未改动磁盘：%w", err)
	}
	data, err := run("ntfsinfo", "--mft")
	if err != nil {
		return fmt.Errorf("无法核验 C: 的 NTFS 卷标志，请由管理员检查：%w", err)
	}
	flags := 0
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "Volume Flags:"); ok {
			flags++
			fields := strings.Fields(value)
			if len(fields) == 0 || len(fields[0]) != 6 || !strings.HasPrefix(fields[0], "0x") {
				return errors.New("无法核验 C: 的 NTFS 卷标志，请由管理员检查")
			}
			value, err := strconv.ParseUint(fields[0][2:], 16, 16)
			if err != nil {
				return errors.New("无法核验 C: 的 NTFS 卷标志，请由管理员检查")
			}
			if value&1 != 0 {
				return fmt.Errorf("C: 的 NTFS 脏标志已置位（0x%04x）。请在 Windows 内正常重启；若仍提示脏标志，请由管理员检查卷状态", value)
			}
			if value != 0 || len(fields) != 1 {
				return fmt.Errorf("C: 的 NTFS 报告了不支持的卷标志（0x%04x），不能确认快照安全，请由管理员检查", value)
			}
		}
	}
	if flags != 1 {
		return errors.New("无法核验 C: 的 NTFS 卷标志，请由管理员检查")
	}
	root, err := run("ntfsls", "--all", "--system", "--path", "/")
	if err != nil {
		return fmt.Errorf("无法核验 C: 是否存在休眠文件，请由管理员检查：%w", err)
	}
	for _, entry := range strings.Split(string(root), "\n") {
		if strings.EqualFold(entry, "hiberfil.sys") {
			header, err := readPrefix(4096, "/hiberfil.sys")
			if err != nil {
				return fmt.Errorf("无法读取休眠文件头，不能判断 Windows 的关机状态：%w", err)
			}
			if len(header) != 4096 {
				return errors.New("无法确认休眠文件头：数据不完整，请由管理员检查")
			}
			if strings.EqualFold(string(header[:4]), "hibr") {
				return errors.New("C: 检测到 Windows 休眠会话，可能来自休眠或快速启动。请进入 Windows，保存工作后从开始菜单选择“重启”，不要在 VMware 中重置")
			}
			if !allBytes(header, 0) {
				return errors.New("无法确认休眠文件头已失效，未创建快照。请从 Windows 内正常重启；若仍出现，请由管理员检查")
			}
			break
		}
	}
	log, err := readPrefix(64<<10, "--inode", "2")
	if err != nil {
		return fmt.Errorf("无法读取或完整核验 C: 的 NTFS 事务日志（$LogFile），不能据此判断 Windows 是否正常关机：%w", err)
	}
	return classifyJournal(log)
}

func verifyEmptyJournal(input io.Reader, limit int64) error {
	buffer := make([]byte, 64<<10)
	for limit >= 0 {
		count, err := io.ReadFull(input, buffer[:min(int64(len(buffer)), limit+1)])
		limit -= int64(count)
		if limit < 0 || !allBytes(buffer[:count], 0xff) {
			return errors.New("NTFS journal contains unexpected data or exceeds the inspection limit")
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return errors.New("NTFS journal inspection limit exceeded")
}

func allBytes(data []byte, value byte) bool {
	for _, actual := range data {
		if actual != value {
			return false
		}
	}
	return true
}
