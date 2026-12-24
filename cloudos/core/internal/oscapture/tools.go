package oscapture

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

type limitedOutput struct {
	bytes.Buffer
	limit    int
	overflow bool
}

func (out *limitedOutput) Write(data []byte) (int, error) {
	count := min(len(data), out.limit-out.Len())
	out.overflow = out.overflow || count != len(data)
	_, _ = out.Buffer.Write(data[:count])
	return len(data), nil
}

func systemCommand(ctx context.Context, tool string, arguments ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, tool, arguments...)
	command.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	command.WaitDelay = 2 * time.Second
	return command
}

func runTool(ctx context.Context, tool string, arguments ...string) error {
	_, err := toolOutput(ctx, 16<<10, tool, arguments...)
	return err
}

func toolOutput(ctx context.Context, limit int, tool string, arguments ...string) ([]byte, error) {
	stdout, stderr := &limitedOutput{limit: limit}, &limitedOutput{limit: 2048}
	command := systemCommand(ctx, tool, arguments...)
	command.Stdout, command.Stderr = stdout, stderr
	if err := command.Run(); err != nil {
		return nil, fmt.Errorf("%s: %w: %s", tool, errors.Join(ctx.Err(), err), strings.TrimSpace(stderr.String()))
	}
	if stdout.overflow {
		return nil, fmt.Errorf("%s output exceeded the safety bound", tool)
	}
	return stdout.Bytes(), ctx.Err()
}
