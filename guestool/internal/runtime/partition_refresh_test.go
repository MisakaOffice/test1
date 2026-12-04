package runtime

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

type partitionRefreshRunner struct {
	calls       []string
	failTool    string
	discoveries int
	readyAt     int
}

func (runner *partitionRefreshRunner) Run(_ context.Context, tool Tool, args ...string) (CommandResult, error) {
	runner.calls = append(runner.calls, strings.Join(append([]string{string(tool)}, args...), " "))
	if string(tool) == runner.failTool {
		return CommandResult{}, fmt.Errorf("%s failed", tool)
	}
	if tool == ToolLsblk {
		runner.discoveries++
		partType := ""
		if runner.readyAt > 0 && runner.discoveries >= runner.readyAt {
			partType = espPartitionType
		}
		return CommandResult{Stdout: fmt.Sprintf(`{"blockdevices":[{"path":"/dev/sda","type":"disk","children":[{"path":"/dev/sda1","type":"part","parttype":%q}]}]}`, partType)}, nil
	}
	return CommandResult{}, nil
}

func TestWriteWaitsForPartitionMetadataAndPropagatesFailures(t *testing.T) {
	sequence := []string{"qemu-img convert -p -O raw disk.qcow2 /dev/sda", "sync", "partprobe /dev/sda", "udevadm settle --timeout=15"}
	for _, test := range []struct{ name, failTool, wantCode string }{
		{"ready", "", ""}, {"sync", "sync", "disk-sync-failed"}, {"probe", "partprobe", "partition-reread-failed"}, {"settle", "udevadm", "partition-settle-failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			runner := &partitionRefreshRunner{failTool: test.failTool}
			err := writeImageToDisk(context.Background(), runner, "disk.qcow2", "/dev/sda", "materialize")
			if test.wantCode == "" {
				if err != nil || !reflect.DeepEqual(runner.calls, sequence) {
					t.Fatalf("calls=%v, err=%v", runner.calls, err)
				}
				return
			}
			var failure *Error
			if !errors.As(err, &failure) || failure.Code != test.wantCode || !strings.HasPrefix(runner.calls[len(runner.calls)-1], test.failTool) {
				t.Fatalf("calls=%v, err=%v, want stop at %s", runner.calls, err, test.wantCode)
			}
		})
	}
}

func TestFindESPRetriesWhenUdevHasNotPublishedPartitionType(t *testing.T) {
	runner := &partitionRefreshRunner{readyAt: 2}
	part, err := findESP(context.Background(), runner, "/dev/sda")
	if err != nil || part.Path != "/dev/sda1" || runner.discoveries != 2 {
		t.Fatalf("part=%+v, calls=%v, err=%v", part, runner.calls, err)
	}
}

func TestFindESPStopsWaitingWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := findESP(ctx, &partitionRefreshRunner{}, "/dev/sda")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want deadline", err)
	}
}
