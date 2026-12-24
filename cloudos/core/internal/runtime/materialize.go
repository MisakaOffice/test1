package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const (
	ErrCodeNativeBootRequired = "native-boot-required"
	ErrCodeUninitialized      = "uninitialized"
	ErrCodeParentMismatch     = "parent-mismatch"
	ErrCodeRestoreFailed      = "restore-failed"
	ErrCodeValidation         = "validation-failed"
)

var (
	ErrParentMismatch = errors.New("vhdx parent linkage mismatch")
	ErrUninitialized  = errors.New("native boot state is uninitialized")
)

type RuntimeError struct {
	Code    string
	Message string
	Cause   error
}

type Error struct {
	Code      string
	Operation string
	Path      string
	Err       error
}

func (e *Error) Error() string {
	message := e.Operation
	if e.Path != "" {
		message += " " + e.Path
	}
	if e.Err != nil {
		message += ": " + e.Err.Error()
	}
	if e.Code != "" {
		message = e.Code + ": " + message
	}
	return message
}

func (e *Error) Unwrap() error { return e.Err }

type QCOW2Info struct {
	Format      string `json:"format"`
	VirtualSize uint64 `json:"virtual-size"`
	ClusterSize uint64 `json:"cluster-size"`
}

type VHDXResult struct {
	Path   string
	SHA256 string
}

type imageCommandRunner interface {
	Run(context.Context, string, ...string) ([]byte, error)
}

type defaultImageCommandRunner struct{}

func (defaultImageCommandRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	tool := Tool(name)
	result, err := NewCommandRunner().Run(ctx, tool, args...)
	return []byte(result.Stdout), err
}

var imageRunner imageCommandRunner = defaultImageCommandRunner{}

func installImageCommandRunner(runner imageCommandRunner) func() {
	previous := imageRunner
	imageRunner = runner
	return func() { imageRunner = previous }
}

func InspectQCOW2(ctx context.Context, path string) (QCOW2Info, error) {
	var info QCOW2Info
	infoBytes, err := imageRunner.Run(ctx, "qemu-img", "info", "--output=json", path)
	if err != nil {
		return info, &Error{Code: "command-failed", Operation: "inspect qcow2 info", Path: path, Err: err}
	}
	if err := json.Unmarshal(infoBytes, &info); err != nil {
		return info, &Error{Code: "invalid-info", Operation: "parse qcow2 info", Path: path, Err: err}
	}
	if info.Format != "qcow2" {
		return info, &Error{Code: "invalid-format", Operation: "inspect qcow2", Path: path, Err: fmt.Errorf("format %q is not qcow2", info.Format)}
	}
	checkBytes, err := imageRunner.Run(ctx, "qemu-img", "check", "--output=json", path)
	if err != nil {
		return info, &Error{Code: "command-failed", Operation: "check qcow2", Path: path, Err: err}
	}
	var check struct {
		Format  string `json:"format"`
		Corrupt bool   `json:"corrupt"`
		Leaks   bool   `json:"leaks"`
	}
	if err := json.Unmarshal(checkBytes, &check); err != nil {
		return info, &Error{Code: "invalid-check", Operation: "parse qcow2 check", Path: path, Err: err}
	}
	if check.Format != "" && check.Format != "qcow2" || check.Corrupt || check.Leaks {
		return info, &Error{Code: "invalid-image", Operation: "check qcow2", Path: path, Err: errors.New("format or health check failed")}
	}
	return info, nil
}

func ConvertQCOW2ToVHDX(ctx context.Context, input, output string) (VHDXResult, error) {
	var converted VHDXResult
	if filepath.Clean(input) == filepath.Clean(output) {
		return converted, &Error{Code: "invalid-output", Operation: "convert qcow2", Path: output, Err: errors.New("input and output paths must differ")}
	}
	if _, err := InspectQCOW2(ctx, input); err != nil {
		return converted, err
	}
	absOutput, err := filepath.Abs(output)
	if err != nil {
		return converted, &Error{Code: "invalid-output", Operation: "convert qcow2", Path: output, Err: err}
	}
	temporary, err := os.CreateTemp(filepath.Dir(absOutput), "."+filepath.Base(absOutput)+".tmp-*")
	if err != nil {
		return converted, &Error{Code: "create-temp", Operation: "convert qcow2", Path: output, Err: err}
	}
	temporaryPath := temporary.Name()
	if err := temporary.Close(); err != nil {
		_ = os.Remove(temporaryPath)
		return converted, &Error{Code: "create-temp", Operation: "convert qcow2", Path: output, Err: err}
	}
	_ = os.Remove(temporaryPath)
	defer os.Remove(temporaryPath)
	if _, err := imageRunner.Run(ctx, "qemu-img", "convert", "-f", "qcow2", "-O", "vhdx", input, temporaryPath); err != nil {
		return converted, &Error{Code: "convert-failed", Operation: "convert qcow2", Path: input, Err: err}
	}
	if _, err := VerifyVHDX(ctx, temporaryPath); err != nil {
		return converted, &Error{Code: "invalid-output", Operation: "verify vhdx", Path: temporaryPath, Err: err}
	}
	digest, err := sha256File(temporaryPath)
	if err != nil {
		return converted, &Error{Code: "hash-failed", Operation: "hash vhdx", Path: temporaryPath, Err: err}
	}
	if err := os.Rename(temporaryPath, absOutput); err != nil {
		return converted, &Error{Code: "rename-failed", Operation: "install vhdx", Path: output, Err: err}
	}
	return VHDXResult{Path: output, SHA256: digest}, nil
}

func sha256File(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (e *RuntimeError) Error() string {
	if e.Message == "" {
		return e.Code
	}
	return e.Code + ": " + e.Message
}

func (e *RuntimeError) Unwrap() error { return e.Cause }

func runtimeError(code, message string, cause error) error {
	return &RuntimeError{Code: code, Message: message, Cause: cause}
}

type BootState struct {
	BasePath       string `json:"base_path"`
	ChildPath      string `json:"child_path"`
	ChildEmptyPath string `json:"child_empty_path"`
	BaseDataGUID   string `json:"base_data_write_guid"`
	ChildDataGUID  string `json:"child_data_write_guid"`
	UpdatedAt      string `json:"updated_at"`
}

func marshalBootState(state BootState) ([]byte, error) {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal boot state: %w", err)
	}
	return append(data, '\n'), nil
}

func copyFileAtomic(source, destination string) error {
	temporary, err := os.CreateTemp(filepath.Dir(destination), "."+filepath.Base(destination)+".tmp-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	removeTemporary := true
	defer func() {
		if removeTemporary {
			_ = os.Remove(temporaryPath)
		}
	}()
	if err := copyFileTo(source, temporary); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, destination); err != nil {
		return err
	}
	removeTemporary = false
	return nil
}

func runtimeCopyFile(destination, source string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if err := copyFileTo(source, output); err != nil {
		_ = output.Close()
		return err
	}
	return output.Close()
}

func copyFileTo(source string, output io.Writer) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	_, err = io.Copy(output, input)
	return err
}

func writeFileAtomic(destination string, data []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(destination), "."+filepath.Base(destination)+".tmp-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	removeTemporary := true
	defer func() {
		if removeTemporary {
			_ = os.Remove(temporaryPath)
		}
	}()
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, destination); err != nil {
		return err
	}
	removeTemporary = false
	return nil
}
