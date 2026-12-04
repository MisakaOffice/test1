package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

type Tool string

const (
	ToolQemuImg    Tool = "qemu-img"
	ToolLsblk      Tool = "lsblk"
	ToolParted     Tool = "parted"
	ToolEfibootmgr Tool = "efibootmgr"
	ToolMount      Tool = "mount"
	ToolUmount     Tool = "umount"
	ToolDiskpart   Tool = "diskpart"
	ToolBcdboot    Tool = "bcdboot"
	ToolFindmnt    Tool = "findmnt"
	ToolPartprobe  Tool = "partprobe"
	ToolUdevadm    Tool = "udevadm"
	ToolSync       Tool = "sync"
	ToolSystemctl  Tool = "systemctl"
)

type CommandResult struct {
	Tool      Tool
	Arguments []string
	ExitCode  int
	Stdout    string
	Stderr    string
	Duration  time.Duration
}

type CommandRunner struct {
	command func(context.Context, string, ...string) *exec.Cmd
}

func NewCommandRunner() *CommandRunner {
	return &CommandRunner{command: exec.CommandContext}
}

func (runner *CommandRunner) Run(ctx context.Context, tool Tool, arguments ...string) (result CommandResult, err error) {
	result = CommandResult{Tool: tool, Arguments: append([]string(nil), arguments...), ExitCode: -1}
	started := time.Now()
	defer func() { result.Duration = time.Since(started) }()

	executable, err := executableForTool(tool)
	if err != nil {
		return result, err
	}
	for _, argument := range arguments {
		if strings.ContainsAny(argument, "\x00\r\n;&|`$()<>") {
			return result, fmt.Errorf("%w: tool %q argument contains a forbidden shell character", ErrInvalidArgument, tool)
		}
	}

	command := runner.command(ctx, executable, arguments...)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err = command.Run()
	result.Stdout = stdout.String()
	result.Stderr = stderr.String()
	result.Duration = time.Since(started)
	if err == nil {
		result.ExitCode = 0
		return result, nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return result, fmt.Errorf("%w: tool %q after %s: %w", ErrCommandTimeout, tool, result.Duration, ctx.Err())
	}
	var exitError *exec.ExitError
	if errors.As(err, &exitError) {
		result.ExitCode = exitError.ExitCode()
		return result, fmt.Errorf("%w: tool %q exit code %d: %w", ErrCommandFailed, tool, result.ExitCode, err)
	}
	return result, fmt.Errorf("run tool %q: %w", tool, err)
}

func executableFor(tool Tool) string {
	switch tool {
	case ToolQemuImg:
		return "qemu-img"
	case ToolLsblk:
		return "lsblk"
	case ToolParted:
		return "parted"
	case ToolEfibootmgr:
		return "efibootmgr"
	case ToolMount:
		return "mount"
	case ToolUmount:
		return "umount"
	case ToolDiskpart:
		return "diskpart"
	case ToolBcdboot:
		return "bcdboot"
	case ToolFindmnt:
		return "findmnt"
	case ToolPartprobe:
		return "partprobe"
	case ToolUdevadm:
		return "udevadm"
	case ToolSync:
		return "sync"
	case ToolSystemctl:
		return "systemctl"
	default:
		return ""
	}
}

func executableForTool(tool Tool) (string, error) {
	executable := executableFor(tool)
	if executable == "" {
		return "", fmt.Errorf("%w: %q", ErrUnknownTool, tool)
	}
	return executable, nil
}
