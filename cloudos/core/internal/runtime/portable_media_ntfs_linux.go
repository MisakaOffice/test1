package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	portableNTFSInfo  = "/usr/bin/ntfsinfo"
	portableNTFSProbe = "/usr/bin/ntfs-3g.probe"
	portableNTFSMount = "/sbin/mount.ntfs"
)

func checkPortableFilesystemBeforeMount(ctx context.Context, filesystem string, source *os.File) error {
	if filesystem != "ntfs" {
		return nil
	}
	for _, tool := range []string{portableNTFSInfo, portableNTFSProbe, portableNTFSMount} {
		if _, err := exec.LookPath(tool); err != nil {
			return &Error{Code: "portable-media-ntfs-tool-missing", Operation: "check NTFS export prerequisites", Err: fmt.Errorf("缺少 %s（ntfs-3g），请使用 exFAT 或安装目标依赖: %w", tool, err)}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	path := linuxImportMediaSourcePath(source)
	flags := &portableToolOutput{limit: 128 << 10}
	info := portableSystemCommand(ctx, portableNTFSInfo, "--mft", path)
	info.Stdout = flags
	if err := info.Run(); err != nil {
		return portableNTFSRefusal(errors.Join(err, ctx.Err()))
	}
	if flags.overflow {
		return portableNTFSRefusal(errors.New("NTFS volume metadata output is too large"))
	}
	if err := checkPortableNTFSFlags(flags.String()); err != nil {
		return portableNTFSRefusal(err)
	}
	if err := portableSystemCommand(ctx, portableNTFSProbe, "--readonly", path).Run(); err != nil {
		return portableNTFSRefusal(errors.Join(err, ctx.Err()))
	}
	return ctx.Err()
}

func portableNTFSRefusal(err error) error {
	return &Error{Code: "portable-media-ntfs-unsafe", Operation: "check NTFS before writable mount", Err: fmt.Errorf("NTFS 卷可能未干净卸载、仍处于休眠或无法验证；请在 Windows 完全关机并安全弹出后重试（不会自动修复）: %w", err)}
}

func probePortableNTFSWritable(ctx context.Context, source *os.File) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := portableSystemCommand(ctx, portableNTFSProbe, "--readwrite", linuxImportMediaSourcePath(source)).Run(); err != nil {
		return portableNTFSRefusal(errors.Join(err, ctx.Err()))
	}
	return ctx.Err()
}

func checkPortableNTFSFlags(output string) error {
	var count int
	for line := range strings.SplitSeq(output, "\n") {
		if value, found := strings.CutPrefix(strings.TrimSpace(line), "Volume Flags:"); found {
			count++
			fields := strings.Fields(value)
			if len(fields) != 1 || len(fields[0]) != 6 || !strings.HasPrefix(fields[0], "0x") {
				return errors.New("NTFS flags were missing, dirty or not recognized")
			}
			flags, err := strconv.ParseUint(fields[0][2:], 16, 16)
			if err != nil || flags != 0 {
				return fmt.Errorf("NTFS volume flags are unsafe: %s", fields[0])
			}
		}
	}
	if count != 1 {
		return errors.New("could not establish one set of NTFS volume flags")
	}
	return nil
}

type portableToolOutput struct {
	bytes.Buffer
	limit    int
	overflow bool
}

func (output *portableToolOutput) Write(data []byte) (int, error) {
	count := min(len(data), output.limit-output.Len())
	output.overflow = output.overflow || count < len(data)
	_, _ = output.Buffer.Write(data[:count])
	return len(data), nil
}

type portableNTFSDriver struct {
	process *os.Process
	done    chan error
	exited  bool
}

func mountPortableNTFS(ctx context.Context, source *os.File, target string) (*portableNTFSDriver, error) {
	const options = "rw,no_detach,norecover,nosuid,nodev,noexec,uid=0,gid=0,umask=0077,windows_names"
	command := portableSystemCommand(context.Background(), portableNTFSMount, "-o", options, linuxImportMediaSourcePath(source), target)
	if err := command.Start(); err != nil {
		return nil, err
	}
	driver := &portableNTFSDriver{process: command.Process, done: make(chan error, 1)}
	go func() { driver.done <- command.Wait() }()
	wait, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	poll := time.NewTicker(50 * time.Millisecond)
	defer poll.Stop()
	for {
		var found bool
		err := visitLinuxImportMediaMounts(func(mount importMediaMountInfo) (bool, error) {
			found = mount.target == target
			return found, nil
		})
		if err != nil || found {
			return driver, err
		}
		select {
		case err := <-driver.done:
			driver.exited = true
			return driver, errors.Join(errors.New("NTFS driver exited before mount"), err)
		case <-wait.Done():
			return driver, wait.Err()
		case <-poll.C:
		}
	}
}

func (driver *portableNTFSDriver) finish() error {
	if driver.exited {
		return nil
	}
	select {
	case err := <-driver.done:
		if err != nil {
			return fmt.Errorf("NTFS 驱动未确认干净卸载，请勿直接拔出: %w", err)
		}
		return nil
	case <-time.After(5 * time.Second):
		_ = driver.process.Kill()
		return errors.New("NTFS 驱动未确认干净卸载，请勿直接拔出")
	}
}

func portableSystemCommand(ctx context.Context, tool string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, tool, args...)
	command.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	return command
}
