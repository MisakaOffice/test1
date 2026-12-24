package runtime

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

func newTestRunner(command func(context.Context, string, ...string) *exec.Cmd) *CommandRunner {
	return &CommandRunner{command: command}
}

func TestToolExecutableAllowlist(t *testing.T) {
	expected := map[Tool]string{
		ToolQemuImg:    "qemu-img",
		ToolLsblk:      "lsblk",
		ToolParted:     "parted",
		ToolEfibootmgr: "efibootmgr",
		ToolMount:      "mount",
		ToolUmount:     "umount",
		ToolDiskpart:   "diskpart",
		ToolBcdboot:    "bcdboot",
	}

	for tool, executable := range expected {
		if got := executableFor(tool); got != executable {
			t.Errorf("executableFor(%q) = %q, want %q", tool, got, executable)
		}
	}
	if _, err := executableForTool(Tool("sh")); !errors.Is(err, ErrUnknownTool) {
		t.Fatalf("unknown tool error = %v, want ErrUnknownTool", err)
	}
}

func TestCommandRunnerRejectsShellInjectionCharacters(t *testing.T) {
	runner := NewCommandRunner()
	for _, argument := range []string{"; touch compromised", "$(touch compromised)", "line\nfeed", "carriage\rreturn", "nul\x00byte"} {
		_, err := runner.Run(context.Background(), ToolLsblk, argument)
		if !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("argument %q error = %v, want ErrInvalidArgument", argument, err)
		}
	}
}

func TestCommandRunnerRecordsOutputExitCodeAndDuration(t *testing.T) {
	runner := newTestRunner(func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if runtime.GOOS == "windows" {
			return exec.CommandContext(ctx, "cmd.exe", "/C", "echo stdout & echo stderr 1>&2 & exit /B 7")
		}
		return exec.CommandContext(ctx, "sh", "-c", "printf stdout; printf stderr >&2; exit 7")
	})

	result, err := runner.Run(context.Background(), ToolLsblk)
	if err == nil {
		t.Fatal("Run() error = nil, want non-zero exit error")
	}
	if !errors.Is(err, ErrCommandFailed) {
		t.Fatalf("Run() error = %v, want ErrCommandFailed", err)
	}
	if result.ExitCode != 7 || strings.TrimSpace(result.Stdout) != "stdout" || strings.TrimSpace(result.Stderr) != "stderr" {
		t.Fatalf("unexpected command result: %+v", result)
	}
	if result.Duration <= 0 {
		t.Fatalf("duration = %s, want positive duration", result.Duration)
	}
	if !strings.Contains(err.Error(), "exit code 7") {
		t.Fatalf("error = %q, want exit code detail", err)
	}
}

func TestCommandRunnerSupportsContextTimeout(t *testing.T) {
	runner := newTestRunner(func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if runtime.GOOS == "windows" {
			return exec.CommandContext(ctx, "cmd.exe", "/C", "ping 127.0.0.1 -n 6 >NUL")
		}
		return exec.CommandContext(ctx, "sh", "-c", "sleep 5")
	})

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	result, err := runner.Run(ctx, ToolLsblk)
	if !errors.Is(err, ErrCommandTimeout) {
		t.Fatalf("Run() error = %v, want ErrCommandTimeout", err)
	}
	if result.Duration < 40*time.Millisecond {
		t.Fatalf("duration = %s, want timeout duration to be recorded", result.Duration)
	}
}
