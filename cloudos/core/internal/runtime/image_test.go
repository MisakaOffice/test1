package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

type imageFakeRunner struct {
	calls         []imageFakeCall
	info          string
	check         string
	convertSource string
	runErr        error
}

type imageFakeCall struct {
	name string
	args []string
}

func (f *imageFakeRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, imageFakeCall{name: name, args: append([]string(nil), args...)})
	if f.runErr != nil {
		return nil, f.runErr
	}
	switch args[0] {
	case "info":
		return []byte(f.info), nil
	case "check":
		return []byte(f.check), nil
	case "convert":
		if err := copyImageFile(f.convertSource, args[len(args)-1]); err != nil {
			return nil, err
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("unexpected qemu-img command %q", args[0])
	}
}

func TestInspectQCOW2ChecksFormatAndHealth(t *testing.T) {
	runner := &imageFakeRunner{
		info:  `{"format":"qcow2","virtual-size":4294967296,"cluster-size":65536}`,
		check: `{"filename":"disk.qcow2","format":"qcow2","corrupt":false,"leaks":false,"fully-allocated":false}`,
	}
	restore := installImageCommandRunner(runner)
	defer restore()

	got, err := InspectQCOW2(context.Background(), `C:\images\disk.qcow2`)
	if err != nil {
		t.Fatalf("InspectQCOW2() error = %v", err)
	}
	if got.Format != "qcow2" || got.VirtualSize != 4294967296 {
		t.Fatalf("unexpected info: %#v", got)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("calls = %#v, want info and check", runner.calls)
	}
	wantInfo := []string{"info", "--output=json", `C:\images\disk.qcow2`}
	wantCheck := []string{"check", "--output=json", `C:\images\disk.qcow2`}
	assertArgs(t, runner.calls[0], "qemu-img", wantInfo)
	assertArgs(t, runner.calls[1], "qemu-img", wantCheck)
}

func TestInspectQCOW2RejectsInvalidFormatOrHealth(t *testing.T) {
	tests := []struct {
		name  string
		info  string
		check string
	}{
		{"format", `{"format":"raw"}`, `{"format":"raw","corrupt":false,"leaks":false}`},
		{"corrupt", `{"format":"qcow2"}`, `{"format":"qcow2","corrupt":true,"leaks":false}`},
		{"leaks", `{"format":"qcow2"}`, `{"format":"qcow2","corrupt":false,"leaks":true}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			restore := installImageCommandRunner(&imageFakeRunner{info: tt.info, check: tt.check})
			defer restore()
			_, err := InspectQCOW2(context.Background(), "input.qcow2")
			if err == nil {
				t.Fatal("InspectQCOW2() error = nil, want typed error")
			}
			var runtimeErr *Error
			if !errors.As(err, &runtimeErr) {
				t.Fatalf("error = %T %v, want *Error", err, err)
			}
		})
	}
}

func TestConvertQCOW2ToVHDXUsesFixedArgsAtomicOutputAndSHA256(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input.qcow2")
	output := filepath.Join(dir, "output.vhdx")
	source := filepath.Join(dir, "converted.vhdx")
	if err := os.WriteFile(input, []byte("qcow"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := vhdx.Create(source, vhdx.CreateOptions{VirtualDiskSize: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	expectedBytes, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(expectedBytes)
	runner := &imageFakeRunner{
		info:          `{"format":"qcow2","virtual-size":1048576}`,
		check:         `{"format":"qcow2","corrupt":false,"leaks":false}`,
		convertSource: source,
	}
	restore := installImageCommandRunner(runner)
	defer restore()

	result, err := ConvertQCOW2ToVHDX(context.Background(), input, output)
	if err != nil {
		t.Fatalf("ConvertQCOW2ToVHDX() error = %v", err)
	}
	if result.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("SHA256 = %q, want %q", result.SHA256, hex.EncodeToString(sum[:]))
	}
	if _, err := vhdx.Inspect(output); err != nil {
		t.Fatalf("output VHDX invalid: %v", err)
	}
	if len(runner.calls) != 3 {
		t.Fatalf("calls = %#v", runner.calls)
	}
	if runner.calls[2].name != "qemu-img" {
		t.Fatalf("convert tool = %q", runner.calls[2].name)
	}
	args := runner.calls[2].args
	if len(args) != 7 || args[0] != "convert" || args[1] != "-f" || args[2] != "qcow2" || args[3] != "-O" || args[4] != "vhdx" || args[5] != input {
		t.Fatalf("convert args = %#v", args)
	}
	if args[6] == output {
		t.Fatal("qemu-img wrote directly to final output")
	}
	if _, err := os.Stat(args[6]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary output remains: %v", err)
	}
}

func TestConvertQCOW2ToVHDXPreservesExistingOutputOnFailure(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input.qcow2")
	output := filepath.Join(dir, "output.vhdx")
	if err := os.WriteFile(input, []byte("qcow"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(output, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	restore := installImageCommandRunner(&imageFakeRunner{
		info:   `{"format":"qcow2"}`,
		check:  `{"format":"qcow2","corrupt":false,"leaks":false}`,
		runErr: errors.New("convert failed"),
	})
	defer restore()
	if _, err := ConvertQCOW2ToVHDX(context.Background(), input, output); err == nil {
		t.Fatal("ConvertQCOW2ToVHDX() error = nil")
	}
	data, err := os.ReadFile(output)
	if err != nil || string(data) != "old" {
		t.Fatalf("existing output changed: %q, %v", data, err)
	}
}

func assertArgs(t *testing.T, got imageFakeCall, name string, want []string) {
	t.Helper()
	if got.name != name || len(got.args) != len(want) {
		t.Fatalf("call = %#v, want %q %#v", got, name, want)
	}
	for i := range want {
		if got.args[i] != want[i] {
			t.Fatalf("call = %#v, want %q %#v", got, name, want)
		}
	}
}

func copyImageFile(source, target string) error {
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	return os.WriteFile(target, data, 0o644)
}
