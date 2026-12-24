package factorynative

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const toolTimeout = 20 * time.Second

type boundedOutput struct {
	bytes.Buffer
	limit    int
	overflow bool
}

func (output *boundedOutput) Write(data []byte) (int, error) {
	length := min(len(data), output.limit-output.Len())
	_, _ = output.Buffer.Write(data[:length])
	output.overflow = output.overflow || length != len(data)
	return len(data), nil
}

func systemCommand(ctx context.Context, tool string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, tool, args...)
	command.Env = []string{"LC_ALL=C.UTF-8", "LANG=C.UTF-8", "PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/"}
	command.Dir = "/"
	command.WaitDelay = 2 * time.Second
	return command
}

func runTool(ctx context.Context, tool string, limit int, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	command := systemCommand(ctx, tool, args...)
	stdout, stderr := &boundedOutput{limit: limit}, &boundedOutput{limit: 2048}
	command.Stdout, command.Stderr = stdout, stderr
	err := command.Run()
	if err != nil || ctx.Err() != nil || stdout.overflow || stderr.Len() != 0 {
		return nil, fmt.Errorf("%s %v: %v: %.600s", filepath.Base(tool), args, errors.Join(err, ctx.Err()), stderr.String())
	}
	return stdout.Bytes(), nil
}

func readBookwormNTFSLSVersion(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	command := systemCommand(ctx, "/usr/bin/ntfsls", "--version")
	stdout, stderr := &boundedOutput{limit: 4096}, &boundedOutput{limit: 1024}
	command.Stdout, command.Stderr = stdout, stderr
	code := 0
	if err := command.Run(); err != nil {
		var exited *exec.ExitError
		if !errors.As(err, &exited) {
			return err
		}
		code = exited.ExitCode()
	}
	return checkNTFSLSVersion(stdout.String(), stderr.String(), code, stdout.overflow || stderr.overflow, ctx.Err())
}

func readNTFSVersion(ctx context.Context, tool, argument, banner string) error {
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	command := systemCommand(ctx, tool, argument)
	stdout, stderr := &boundedOutput{limit: 8192}, &boundedOutput{limit: 8192}
	command.Stdout, command.Stderr = stdout, stderr
	if err := command.Run(); err != nil || ctx.Err() != nil || stdout.overflow || stderr.overflow {
		return fmt.Errorf("bounded version check for %s failed: %v %.300s", tool, errors.Join(err, ctx.Err()), stderr.String())
	}
	return checkNTFSVersion(tool, banner, stdout.String(), stderr.String())
}

func fileBound(file *os.File, bound int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(file, bound+1))
	if int64(len(data)) > bound {
		return nil, fmt.Errorf("%s exceeds %d bytes", file.Name(), bound)
	}
	return data, err
}

func readBound(path string, bound int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return fileBound(file, bound)
}

func readText(path string) (string, error) {
	data, err := readBound(path, 4096)
	return strings.TrimSpace(string(data)), err
}

func probeFS(ctx context.Context, path, kind, label string) error {
	data, err := runTool(ctx, "/usr/sbin/blkid", 16384, "-p", "-o", "export", path)
	if err != nil {
		return err
	}
	fields := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if _, found := fields[key]; !ok || found {
			return errors.New("ambiguous blkid result")
		}
		fields[key] = value
	}
	if fields["TYPE"] != kind || fields["USAGE"] != "filesystem" || label != "" && fields["LABEL"] != label || fields["PTTYPE"] != "" || fields["UUID"] == "" {
		return fmt.Errorf("%s is not the expected %s filesystem labelled %s", path, kind, label)
	}
	return nil
}
