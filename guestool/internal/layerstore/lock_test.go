package layerstore

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestProcessLockHelper(t *testing.T) {
	if os.Getenv("LAYERSTORE_LOCK_HELPER") != "1" {
		return
	}
	root, err := openSystem(os.Getenv("LAYERSTORE_TEST_DIR"), "school")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	unlock, err := lockStore(root, os.Getenv("LAYERSTORE_TEST_SHARED") == "1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unlock(); err != nil {
			t.Error(err)
		}
	}()
	fmt.Println("layerstore lock held")
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}

func TestLockIsCrossProcessAndReleasedAfterProcessExit(t *testing.T) {
	for _, mode := range []string{"shared", "exclusive"} {
		t.Run(mode, func(t *testing.T) {
			request, _ := seedStore(t, "school")
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			child := exec.CommandContext(ctx, executable, "-test.run=^TestProcessLockHelper$")
			child.Env = append(os.Environ(), "LAYERSTORE_LOCK_HELPER=1", "LAYERSTORE_TEST_DIR="+request.SystemsDir)
			if mode == "shared" {
				child.Env = append(child.Env, "LAYERSTORE_TEST_SHARED=1")
			}
			stdout, err := child.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdin, err := child.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer stdin.Close()
			child.Stderr = os.Stderr
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { child.Process.Kill(); child.Wait() }()
			line, err := bufio.NewReader(stdout).ReadString('\n')
			if err != nil || strings.TrimSpace(line) != "layerstore lock held" {
				t.Fatalf("child failed to take lock: %q, %v", line, err)
			}
			if _, err := run(ctx, "prepare", request, fakeQEMU); !errors.Is(err, ErrBusy) {
				t.Errorf("writer while other process has %s lock = %v", mode, err)
			}
			_, err = run(ctx, "list", request, fakeQEMU)
			if mode == "shared" && err != nil || mode == "exclusive" && !errors.Is(err, ErrBusy) {
				t.Errorf("reader while other process has %s lock = %v", mode, err)
			}
			if err := child.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			if err := child.Wait(); err == nil {
				t.Fatal("child did not exit abruptly")
			}
			if _, err := run(ctx, "prepare", request, fakeQEMU); err != nil {
				t.Fatalf("lock survived termination of its owner: %v", err)
			}
		})
	}
}
