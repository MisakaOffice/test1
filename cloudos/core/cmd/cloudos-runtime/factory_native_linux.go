package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"clouddesktop/cloudos/core/internal/desktop"
	"clouddesktop/cloudos/core/internal/nativegate"
	cloudosruntime "clouddesktop/cloudos/core/internal/runtime"
)

const factoryNativeStatusTimeout = 12 * time.Second
const factoryNativeHandoffTimeout = 15 * time.Minute
const factoryNativeCleanupGrace = 45 * time.Second
const factoryNativeRebootTimeout = 15 * time.Second

func readFactoryNativeProfile() (factoryNativeProfile, error) {
	if os.Geteuid() != 0 {
		return factoryNativeProfile{}, errors.New("出厂桌面登记仅允许本机 root 运行时读取")
	}
	data, err := readRegisteredConfigData(factoryNativeConfigPath)
	if err != nil {
		return factoryNativeProfile{}, fmt.Errorf("无法读取受保护的出厂桌面登记：%w", err)
	}
	return decodeFactoryNativeProfile(data)
}

func discoverFactoryNative() (*cloudosruntime.SystemRecord, error) {
	registration, err := selectDesktopRegistration(os.Lstat)
	if err != nil || registration != factoryNativeConfigPath {
		return nil, err
	}
	profile, err := readFactoryNativeProfile()
	if err != nil {
		return nil, err
	}
	record := profile.systemRecord()
	if name, err := readFactoryNativeName(profile.SystemID); err == nil && name != "" {
		record.Name = name
	}
	return &record, nil
}

func readFactoryNativeName(systemID string) (string, error) {
	data, err := readRegisteredConfigData(factoryNativeNamePath)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return decodeFactoryNativeName(data, systemID)
}

func renameFactoryNative(systemID, name string) (cloudosruntime.SystemRecord, error) {
	registration, err := selectDesktopRegistration(os.Lstat)
	if err != nil {
		return cloudosruntime.SystemRecord{}, err
	}
	if registration != factoryNativeConfigPath {
		return cloudosruntime.SystemRecord{}, errors.New("本机没有出厂桌面登记，不能重命名")
	}
	profile, err := readFactoryNativeProfile()
	if err != nil {
		return cloudosruntime.SystemRecord{}, err
	}
	if profile.SystemID != systemID {
		return cloudosruntime.SystemRecord{}, errors.New("所选系统与本机出厂桌面登记不符")
	}
	data, err := encodeFactoryNativeName(systemID, name)
	if err != nil {
		return cloudosruntime.SystemRecord{}, err
	}
	dir := filepath.Dir(factoryNativeNamePath)
	if err := nativegate.CheckDirectory(dir); err != nil {
		return cloudosruntime.SystemRecord{}, fmt.Errorf("出厂桌面登记目录不可用：%w", err)
	}
	temp, err := os.CreateTemp(dir, ".factory-native-name-*.tmp")
	if err != nil {
		return cloudosruntime.SystemRecord{}, err
	}
	defer os.Remove(temp.Name())
	if err := errors.Join(temp.Chmod(0600), writeAll(temp, data), temp.Sync(), temp.Close()); err != nil {
		return cloudosruntime.SystemRecord{}, err
	}
	if err := os.Rename(temp.Name(), factoryNativeNamePath); err != nil {
		return cloudosruntime.SystemRecord{}, err
	}
	if err := nativegate.SyncDir(dir); err != nil {
		return cloudosruntime.SystemRecord{}, err
	}
	record := profile.systemRecord()
	record.Name = name
	return record, nil
}

func writeAll(file *os.File, data []byte) error {
	_, err := file.Write(data)
	return err
}

func rejectFactoryCompatibility() error {
	if _, err := os.Lstat(factoryNativeConfigPath); !errors.Is(err, os.ErrNotExist) {
		return errors.New("出厂桌面登记存在或无法确认；禁止使用旧版 Windows 启动或磁盘操作")
	}
	if versioned, err := factoryBaselineState(factoryStatePath, os.Lstat); versioned || err != nil {
		return errors.New("映像还原点迁移记录存在或无法确认；禁止使用旧版 Windows 启动或磁盘操作")
	}
	return nil
}

func factoryDesktopStateDir(create bool) (string, error) {
	var rootFS syscall.Statfs_t
	if err := syscall.Statfs("/", &rootFS); err != nil || rootFS.Type != 0xef53 {
		return "", errors.New("出厂桌面需要持久安装的 CloudOS 根分区，不能在临时 Live 系统中切换")
	}
	var root, parent syscall.Stat_t
	if err := errors.Join(syscall.Stat("/", &root), syscall.Stat(factoryStateParent, &parent)); err != nil || root.Dev != parent.Dev {
		return "", errors.New("出厂桌面的模式目录不在 CloudOS 根分区")
	}
	return protectedDesktopStateDir(factoryStateParent, create, factoryStateName)
}

func factoryNativeDesktopInstalled(ctx context.Context, system string, req desktop.Request) (desktop.Reply, error) {
	profile, err := readFactoryNativeProfile()
	if err != nil {
		return desktop.Reply{}, err
	}
	if system != profile.SystemID {
		return desktop.Reply{}, errors.New("所选系统与本机出厂桌面登记不符")
	}
	dir, stateErr := factoryDesktopStateDir(false)
	versioned, markerErr := factoryBaselineState(dir, os.Lstat)
	stateErr = errors.Join(stateErr, markerErr)
	writePolicy := req.Action == "desktop-mode" && (req.Mode == "keep" || req.Snapshot == desktop.FactoryBaselineID)
	if stateErr == nil && !versioned && dir == "" && (writePolicy || req.Action == "desktop-start") {
		dir, stateErr = factoryDesktopStateDir(true)
	}
	if stateErr == nil && dir != "" {
		var lock *os.File
		lock, stateErr = lockDesktopDir(dir)
		if stateErr == nil {
			defer lock.Close()
			current, err := factoryBaselineState(dir, os.Lstat)
			if versioned && !current {
				stateErr = errors.New("映像还原点迁移记录已消失；禁止旧版启动")
			} else {
				versioned, stateErr = current, err
			}
		}
	}
	checkRegistration := func() error {
		registration, err := selectDesktopRegistration(os.Lstat)
		if err != nil {
			return err
		}
		if registration != factoryNativeConfigPath {
			return errors.New("出厂桌面登记已变更；未安排重启")
		}
		current, err := readFactoryNativeProfile()
		if err != nil {
			return err
		}
		if current != profile {
			return errors.New("出厂桌面登记已变更；未安排重启")
		}
		currentVersioned, err := factoryBaselineState(factoryStatePath, os.Lstat)
		if err != nil {
			return err
		}
		if currentVersioned != versioned {
			return errors.New("映像还原点迁移状态已变更；请重新检查，未安排重启")
		}
		return nil
	}
	var versionHelper *os.File
	defer func() {
		if versionHelper != nil {
			versionHelper.Close()
		}
	}()
	controller := desktop.FactoryController{
		Directory: dir, SystemID: system, Binding: profile.binding(), StateError: stateErr, Versioned: versioned,
		Reboot: func(ctx context.Context) error {
			if err := checkRegistration(); err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(ctx, factoryNativeRebootTimeout)
			defer cancel()
			return rebootDesktop(ctx)
		},
		RunHelper: func(ctx context.Context, verb string) error {
			return runFactoryNativeHelper(ctx, system, verb, checkRegistration, func(entry []byte) error {
				err := persistFactoryHandoff(dir, verb, entry)
				journalFactoryHandoff(entry)
				return err
			})
		},
		RunVersionHelper: func(ctx context.Context, verb string) ([]byte, error) {
			if err := checkRegistration(); err != nil {
				return nil, err
			}
			if versionHelper == nil {
				var err error
				versionHelper, err = openPinnedFactoryNativeHelper()
				if err != nil {
					return nil, err
				}
			}
			data, err := executeFactoryNativeHelper(ctx, versionHelper, verb)
			if err != nil || !factoryRebindsProfile(verb) {
				return data, err
			}
			current, err := readFactoryNativeProfile()
			if err != nil {
				return nil, fmt.Errorf("母盘已重写，但无法重新读取出厂桌面登记：%w", err)
			}
			if current.binding() != profile.binding() {
				if err := desktop.RebindFactoryPolicies(dir, system, profile.binding(), current.binding()); err != nil {
					return nil, fmt.Errorf("母盘已重写，但启动策略未能重新绑定：%w", err)
				}
				profile = current
			}
			return data, nil
		},
		PersistVersionHandoff: func(verb string, entry []byte) error {
			err := persistFactoryHandoff(dir, verb, entry)
			journalFactoryHandoff(entry)
			return err
		},
		TakeRepairHandoff: func() (bool, error) { return takeFactoryRepairHandoff(dir) },
	}
	return controller.Do(ctx, req)
}

type factoryHelperOutput struct {
	text      bytes.Buffer
	truncated bool
}

func (output *factoryHelperOutput) Write(data []byte) (int, error) {
	count := min(len(data), maxFactoryHelperOutput-output.text.Len())
	output.truncated = output.truncated || count < len(data)
	output.text.Write(data[:count])
	return len(data), nil
}

func openPinnedFactoryNativeHelper() (*os.File, error) {
	if err := trustDesktopDir("/usr/local/libexec"); err != nil {
		return nil, fmt.Errorf("出厂桌面 helper 目录不可用：%w", err)
	}
	return openFactoryNativeHelper(factoryNativeHelperPath)
}

func runFactoryNativeHelper(ctx context.Context, system, verb string, check func() error, audit func([]byte) error) error {
	helper, err := openPinnedFactoryNativeHelper()
	if err != nil {
		return err
	}
	defer helper.Close()
	data, err := runFactoryHelperProtocol(verb, func(command string) ([]byte, error) {
		if err := check(); err != nil {
			return nil, err
		}
		return executeFactoryNativeHelper(ctx, helper, command)
	})
	if err != nil {
		return err
	}
	return acceptFactoryHelperResult(system, verb, data, time.Now(), audit)
}

func openFactoryNativeHelper(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("出厂桌面 helper 不可用：%w", err)
	}
	st, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("无法验证出厂桌面 helper：%w", err)
	}
	stat, ok := st.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || stat.Nlink != 1 || !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 ||
		st.Mode().Perm()&0100 == 0 || st.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		file.Close()
		return nil, errors.New("出厂桌面 helper 须为 root 所有、不可被其他用户改写的普通可执行文件")
	}
	return file, nil
}

func executeFactoryNativeHelper(ctx context.Context, helper *os.File, verb string) ([]byte, error) {
	timeout := factoryNativeHandoffTimeout
	readOnly := verb == "status" || verb == "protocol" || verb == "baseline-status" || verb == "baseline-boot-status"
	if readOnly {
		timeout = factoryNativeStatusTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd, err := factoryNativeCommand(ctx, verb)
	if err != nil {
		return nil, err
	}
	cmd.Path = "/proc/self/fd/3"
	cmd.ExtraFiles = []*os.File{helper}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	if !readOnly {
		cmd.WaitDelay = factoryNativeCleanupGrace
	}
	var stdout, stderr factoryHelperOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("出厂桌面 helper %s 等待超时或已取消；未请求重启，请重新检查：%w", verb, ctx.Err())
		}
		message := strings.TrimSpace(strings.Map(func(char rune) rune {
			if unicode.IsControl(char) {
				return ' '
			}
			return char
		}, stderr.text.String()))
		var exitErr *exec.ExitError
		if message != "" && errors.As(err, &exitErr) {
			return nil, fmt.Errorf("出厂桌面 helper %s 未完成：%w：%.400s", verb, err, message)
		}
		return nil, fmt.Errorf("出厂桌面 helper %s 未完成：%w", verb, err)
	}
	if stdout.truncated {
		return nil, errors.New("出厂桌面 helper 回执超出大小限制；未请求重启，请联系管理员核对 BootNext")
	}
	return stdout.text.Bytes(), nil
}

func journalFactoryHandoff(entry []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unixgram", "/run/systemd/journal/socket")
	if err != nil {
		return
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err = conn.SetWriteDeadline(deadline); err == nil {
		message := append([]byte("SYSLOG_IDENTIFIER=cloudos-factory-native\nPRIORITY=6\nMESSAGE="), entry...)
		_, _ = conn.Write(append(message, '\n'))
	}
}
