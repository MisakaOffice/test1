package linuximage

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/vhdx"
)

type Config struct {
	Output, QEMU, Firmware, Kernel, Userspace, Modules string
	Timeout                                            time.Duration
	InstanceModes                                      map[string]LayerMode
}

type Result struct {
	Scope             string `json:"scope"`
	HostPARTUUID      string `json:"hostPartuuid"`
	SharedRootUUID    string `json:"sharedRootUuid"`
	BaseSHA256        string `json:"baseSha256"`
	KernelSHA256      string `json:"kernelSha256"`
	InitramfsSHA256   string `json:"initramfsSha256"`
	WrongHostRejected bool   `json:"wrongHostRejected"`
	Boots             []Boot `json:"boots"`
}

type Boot struct {
	Instance  string    `json:"instance"`
	Mode      LayerMode `json:"mode"`
	Previous  string    `json:"previous"`
	Written   string    `json:"written"`
	SerialLog string    `json:"serialLog"`
}

type bootConfig struct {
	Phase, Instance, Token, Previous, Next, Host string
	Mode                                         LayerMode
}

func (config bootConfig) kernelArgs() (string, error) {
	args := "console=ttyS0 rdinit=/init panic=3 loglevel=4 qa.phase=" + config.Phase + " qa.instance=" + config.Instance + " qa.token=" + config.Token + " qa.host=" + config.Host + " qa.previous=" + config.Previous + " qa.next=" + config.Next
	if config.Phase == "boot" {
		if err := validateLayer(config.Instance, config.Mode); err != nil {
			return "", err
		}
		args += " qa.mode=" + string(config.Mode)
	}
	return args, nil
}

var shaLine = regexp.MustCompile(`^([0-9a-f]{64})  (/host/(?:lower\.ext4|instances/(?:alpha|beta)/root\.ext4))$`)

func checkEvidence(config bootConfig, serial []byte) error {
	log := strings.ReplaceAll(string(serial), "\r", "")
	resultLine := "LINUXIMAGE_OK " + config.Token + " " + config.Phase + " " + config.Instance
	if config.Phase == "deny" {
		resultLine = "LINUXIMAGE_DENIED " + config.Token + " host-PARTUUID-absent-or-ambiguous"
	}
	rootLine := "LINUXIMAGE_ROOT " + config.Instance + " mode=" + string(config.Mode) + " previous=" + config.Previous + " next=" + config.Next
	var resultCount, rootCount, resultAt, rootAt, shutdownAt int
	for index, line := range strings.Split(log, "\n") {
		if strings.HasPrefix(line, "LINUXIMAGE_FAIL") {
			return errors.New(line)
		}
		if strings.HasPrefix(line, "LINUXIMAGE_OK ") || strings.HasPrefix(line, "LINUXIMAGE_DENIED ") {
			if line != resultLine {
				return errors.New("unexpected guest completion token or phase")
			}
			resultCount, resultAt = resultCount+1, index
		}
		if strings.HasPrefix(line, "LINUXIMAGE_ROOT ") {
			if config.Phase != "boot" || line != rootLine {
				return errors.New("guest entered the wrong root instance or overlay state")
			}
			rootCount, rootAt = rootCount+1, index
		}
		if strings.HasSuffix(line, "reboot: Power down") {
			shutdownAt = index
		}
	}
	if resultCount != 1 || shutdownAt <= resultAt || config.Phase == "boot" && (rootCount != 1 || rootAt >= resultAt) {
		return errors.New("missing or ambiguous serial boot evidence")
	}
	return nil
}

func regularBytes(filename string, maxBytes int64) ([]byte, error) {
	info, err := os.Stat(filename)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxBytes {
		return nil, fmt.Errorf("expected bounded regular input file: %s", filename)
	}
	file, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(opened, info) || opened.Size() != info.Size() {
		return nil, fmt.Errorf("input changed while opening: %s", filename)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, errors.Join(err, fmt.Errorf("input changed while reading: %s", filename))
	}
	return data, nil
}

func gunzipRegular(filename string, maximum int64) ([]byte, error) {
	data, err := regularBytes(filename, maximum)
	if err != nil {
		return nil, err
	}
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	plain, err := io.ReadAll(io.LimitReader(reader, maximum+1))
	if err != nil || int64(len(plain)) > maximum {
		return nil, errors.Join(err, errors.New("compressed input exceeded bound"))
	}
	return plain, nil
}

func Run(ctx context.Context, config Config) (Result, error) {
	var result Result
	trace, err := bootTrace(config.InstanceModes)
	if err != nil {
		return result, err
	}
	if config.Output == "" || config.Userspace == "" || config.Modules == "" || config.Timeout < 5*time.Second || config.Timeout > 5*time.Minute {
		return result, errors.New("provide a new output directory, a matching fixture userspace/modules, and a boot timeout from 5s to 5m")
	}
	qemu, err := exec.LookPath(config.QEMU)
	if err != nil {
		return result, err
	}
	qemu, err = filepath.Abs(qemu)
	if err != nil {
		return result, err
	}
	kernel, err := regularBytes(config.Kernel, 64<<20)
	if err != nil {
		return result, err
	}
	if len(kernel) < 0x206 || string(kernel[0x202:0x206]) != "HdrS" || string(kernel[:2]) != "MZ" {
		return result, errors.New("fixture requires an EFI-capable x86 boot protocol kernel")
	}
	firmware, err := regularBytes(config.Firmware, 16<<20)
	if err != nil {
		return result, err
	}
	output, err := filepath.Abs(config.Output)
	if err != nil {
		return result, err
	}
	if err := os.Mkdir(output, 0700); err != nil {
		return result, fmt.Errorf("output directory must be new: %w", err)
	}
	for name, data := range map[string][]byte{"kernel": kernel, "ovmf.fd": firmware} {
		if err := os.WriteFile(filepath.Join(output, name), data, 0600); err != nil {
			return result, err
		}
	}
	initrd := filepath.Join(output, "initramfs.gz")
	if err := buildInitramfs(initrd, config.Userspace, config.Modules); err != nil {
		return result, err
	}
	initrdData, err := regularBytes(initrd, 64<<20)
	if err != nil {
		return result, err
	}
	identity, err := disklayout.WriteFixtureImage(ctx, filepath.Join(output, "fixture.img"), 512)
	if err != nil {
		return result, err
	}
	guid, err := vhdx.ParseGUID(identity.CloudPARTUUID)
	if err != nil {
		return result, err
	}
	host := hex.EncodeToString(guid[:])
	result = Result{Scope: "qa-only: x86-64 UEFI, ext4 repository, per-instance tmpfs or ext4-backed overlay; no desktop, distro or Secure Boot certification",
		HostPARTUUID: identity.CloudPARTUUID, SharedRootUUID: fixtureUUID,
		KernelSHA256: fmt.Sprintf("%x", sha256.Sum256(kernel)), InitramfsSHA256: fmt.Sprintf("%x", sha256.Sum256(initrdData))}
	prepared, err := boot(ctx, config.Timeout, qemu, output, "00-prepare", bootConfig{Phase: "prepare", Instance: "none", Host: host})
	if err != nil {
		return result, err
	}
	baseline, err := auditDigest(prepared)
	if err != nil {
		return result, fmt.Errorf("preparation: %w", err)
	}
	for index, item := range trace {
		name := fmt.Sprintf("%02d-boot-%s", index+1, item.Instance)
		if _, err := boot(ctx, config.Timeout, qemu, output, name, bootConfig{Phase: "boot", Instance: item.Instance, Mode: item.Mode, Host: host, Previous: item.Previous, Next: item.Written}); err != nil {
			return result, err
		}
		item.SerialLog = name + ".serial.log"
		result.Boots = append(result.Boots, item)
	}
	log, err := boot(ctx, config.Timeout, qemu, output, fmt.Sprintf("%02d-audit", len(trace)+1), bootConfig{Phase: "audit", Instance: "none", Host: host})
	if err != nil {
		return result, err
	}
	result.BaseSHA256, err = auditDigest(log)
	if err != nil {
		return result, err
	}
	if baseline != result.BaseSHA256 {
		return result, errors.New("audited baseline bytes differ from the initial fixture")
	}
	missing, err := vhdx.NewGUID()
	if err != nil {
		return result, err
	}
	if _, err := boot(ctx, config.Timeout, qemu, output, fmt.Sprintf("%02d-deny-wrong-host", len(trace)+2), bootConfig{Phase: "deny", Instance: "alpha", Host: hex.EncodeToString(missing[:])}); err != nil {
		return result, err
	}
	result.WrongHostRejected = true
	receipt, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return result, err
	}
	return result, os.WriteFile(filepath.Join(output, "result.json"), append(receipt, '\n'), 0600)
}

func auditDigest(log []byte) (string, error) {
	var digest string
	seen := make(map[string]bool)
	for line := range strings.SplitSeq(strings.ReplaceAll(string(log), "\r", ""), "\n") {
		parts := shaLine.FindStringSubmatch(line)
		if len(parts) == 0 {
			continue
		}
		if seen[parts[2]] || digest != "" && parts[1] != digest {
			return "", errors.New("root baseline bytes diverged")
		}
		digest, seen[parts[2]] = parts[1], true
	}
	if len(seen) != 3 {
		return "", errors.New("missing one or more baseline SHA-256 values")
	}
	return digest, nil
}

func boot(parent context.Context, timeout time.Duration, qemu, dir, name string, config bootConfig) ([]byte, error) {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, err
	}
	config.Token = hex.EncodeToString(token[:])
	args, err := config.kernelArgs()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	command := exec.CommandContext(ctx, qemu, "-machine", "q35,accel=tcg", "-m", "512", "-smp", "2", "-nodefaults", "-display", "none", "-monitor", "none", "-nic", "none", "-no-reboot",
		"-drive", "if=pflash,format=raw,readonly=on,file=ovmf.fd", "-kernel", "kernel", "-initrd", "initramfs.gz", "-append", args,
		"-drive", "if=none,id=fixture,format=raw,file=fixture.img", "-device", "virtio-blk-pci,drive=fixture", "-serial", "file:"+name+".serial.log")
	command.Dir = dir
	diagnostics, err := os.OpenFile(filepath.Join(dir, name+".qemu.log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	command.Stdout, command.Stderr = diagnostics, diagnostics
	if err := errors.Join(command.Run(), diagnostics.Close(), ctx.Err()); err != nil {
		return nil, fmt.Errorf("%s: %w; inspect serial and QEMU logs in %s", name, err, dir)
	}
	serial, err := regularBytes(filepath.Join(dir, name+".serial.log"), 4<<20)
	if err != nil {
		return nil, err
	}
	if err := checkEvidence(config, serial); err != nil {
		return nil, fmt.Errorf("%s: %w; inspect serial log in %s", name, err, dir)
	}
	return serial, nil
}
