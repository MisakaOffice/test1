package layerboot

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const probeDirectory = `\TCI\DEMO`

func TestLayerBootUEFI(t *testing.T) {
	if os.Getenv("CLOUDOS_LAYERBOOT_UEFI") != "1" {
		t.Skip("set CLOUDOS_LAYERBOOT_UEFI=1 to run the disposable QEMU/OVMF probe")
	}
	tools := requireTools(t, "qemu-img", "qemu-io", "qemu-system-x86_64", "clang", "ld.lld")
	workspace, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	assets := os.Getenv("CLOUDOS_LAYERBOOT_ASSETS")
	if assets == "" {
		assets = filepath.Join(workspace, "cloudos", "tests", "layerboot")
	} else if assets, err = filepath.Abs(assets); err != nil {
		t.Fatal(err)
	}
	loaderPath := fixtureInputPath(t, "CLOUDOS_LAYERBOOT_EFI", filepath.Join(workspace, "cloudos", "firmware", "uefi", "build", "CloudOSLayer.efi"))
	code := fixtureInput(t, "CLOUDOS_LAYERBOOT_OVMF_CODE", "/usr/share/OVMF/OVMF_CODE_4M.fd")
	vars := fixtureInput(t, "CLOUDOS_LAYERBOOT_OVMF_VARS", "/usr/share/OVMF/OVMF_VARS_4M.fd")
	qemuData := os.Getenv("CLOUDOS_LAYERBOOT_QEMU_DATA")
	if qemuData != "" {
		qemuData, err = filepath.Abs(qemuData)
		if err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(qemuData); err != nil || !info.IsDir() {
			t.Fatalf("CLOUDOS_LAYERBOOT_QEMU_DATA is not a directory: %s: %v", qemuData, err)
		}
	}
	temp := t.TempDir()
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	probeID := hex.EncodeToString(nonce)
	launcher := compileProbeEFI(t, temp, assets, tools, "launcher", probeID)
	probe := compileProbeEFI(t, temp, assets, tools, "probe", probeID)
	loader := readFixture(t, loaderPath, 8<<20)
	t.Logf("CloudOSLayer.efi SHA-256 %x", sha256.Sum256(loader))
	fixture := qcowFixture{dir: filepath.Join(temp, "systems", systemID), img: tools["qemu-img"], io: tools["qemu-io"]}
	if err := os.MkdirAll(fixture.dir, 0700); err != nil {
		t.Fatal(err)
	}
	inner, err := makeProbeDisk(probePartition{espType, innerVolume, []diskFile{{`EFI\BOOT\BOOTX64.EFI`, probe}}})
	if err != nil {
		t.Fatal(err)
	}
	markers := [3][]byte{}
	for index := range markers {
		markers[index] = make([]byte, sectorSize)
		copy(markers[index], fmt.Sprintf("L%d:%s", index, probeID))
	}
	copy(inner[partitionLBA*sectorSize+markerOffsets[0]:], markers[0])
	writeFixture(t, filepath.Join(fixture.dir, "inner.img"), inner)
	command(t, fixture.dir, fixture.img, "convert", "-f", "raw", "-O", "qcow2", "inner.img", baseline)
	var cli, active, other string
	if os.Getenv("CLOUDOS_LAYERBOOT_STAGE") == "1" {
		cli = runtimeBinary(t, temp)
		systems := filepath.Dir(fixture.dir)
		active = activeChain(t, fixture, callLayer(t, cli, systems, "layer-prepare", initial, "guest"), initial, "guest")[0]
		other = activeChain(t, fixture, callLayer(t, cli, systems, "layer-prepare", initial, "user"), initial, "user")[0]
	} else {
		l1 := "version.qcow2"
		active, other = "active.qcow2", "other.qcow2"
		command(t, fixture.dir, fixture.img, "create", "-f", "qcow2", "-F", "qcow2", "-b", baseline, l1)
		for _, basename := range []string{active, other} {
			command(t, fixture.dir, fixture.img, "create", "-f", "qcow2", "-F", "qcow2", "-b", l1, basename)
		}
	}
	chain, otherChain := fixture.chain(t, active), fixture.chain(t, other)
	if len(chain) != 3 || len(otherChain) != 3 || chain[0] == otherChain[0] || chain[2] != baseline || !slices.Equal(chain[1:], otherChain[1:]) {
		t.Fatalf("need two distinct L2s over the same L1/L0: %q, %q", chain, otherChain)
	}
	for _, layer := range []struct {
		basename string
		index    int
	}{{chain[1], 1}, {active, 2}} {
		pattern := fmt.Sprintf("marker%d.bin", layer.index)
		writeFixture(t, filepath.Join(fixture.dir, pattern), markers[layer.index])
		fixture.chain(t, layer.basename)
		command(t, fixture.dir, fixture.io, "-f", "qcow2", "-c", fmt.Sprintf("write -q -s %s %d %d", pattern, partitionLBA*sectorSize+markerOffsets[layer.index], sectorSize), layer.basename)
	}
	var images []diskFile
	for _, name := range append(chain, other) {
		images = append(images, diskFile{`TCI\DEMO\` + name, readFixture(t, filepath.Join(fixture.dir, name), 4<<20)})
	}
	config := func(volume diskGUID, image string) []byte {
		return []byte(fmt.Sprintf("protocol=1\nvolume=%s\ndir=%s\nimage=%s\n", volume, probeDirectory, image))
	}
	positiveConfig := config(outerVolume, active)
	if cli != "" {
		loader, positiveConfig = stageProbe(t, cli, filepath.Dir(fixture.dir), filepath.Join(temp, "handoff"), loaderPath, loader, positiveConfig)
	}
	for _, trial := range []struct {
		name           string
		config         []byte
		wantRejection  string
		wantMissingTop bool
	}{
		{"chain", positiveConfig, "", false},
		{"wrong_volume", config(unknownVolume, active), "0x800000000000000e", false},
		{"esp_as_volume", config(outerESP, active), "0x800000000000000f", false},
		{"missing_image", config(outerVolume, "absent.qcow2"), "0x800000000000000e", false},
		{"wrong_image", config(outerVolume, other), "0x8000000000000021", true},
	} {
		t.Run(trial.name, func(t *testing.T) {
			bootDir := t.TempDir()
			esp := []diskFile{{`EFI\BOOT\BOOTX64.EFI`, launcher}, {`EFI\CloudOS\CloudOSLayer.efi`, loader}, {`EFI\CloudOS\layerboot.cfg`, trial.config}}
			outer, err := makeProbeDisk(probePartition{espType, outerESP, esp}, probePartition{dataType, outerVolume, images})
			if err != nil {
				t.Fatal(err)
			}
			writeFixture(t, filepath.Join(bootDir, "outer.img"), outer)
			command(t, bootDir, fixture.img, "convert", "-f", "raw", "-O", "qcow2", "outer.img", "outer.qcow2")
			if len((qcowFixture{dir: bootDir, img: fixture.img}).chain(t, "outer.qcow2")) != 1 {
				t.Fatal("outer drive must not have a backing file")
			}
			writeFixture(t, filepath.Join(bootDir, "code.fd"), code)
			writeFixture(t, filepath.Join(bootDir, "vars.fd"), vars)
			before := fileSHA(t, filepath.Join(bootDir, "outer.qcow2"))
			serial, exit := bootProbe(t, bootDir, tools["qemu-system-x86_64"], qemuData)
			if fileSHA(t, filepath.Join(bootDir, "outer.qcow2")) != before {
				t.Fatal("read-only outer qcow2 changed during QEMU run")
			}
			if err := checkProbeSerial(serial, exit, probeID, trial.wantRejection, trial.wantMissingTop); err != nil {
				t.Fatalf("%v\n%s", err, serial)
			}
			for _, line := range strings.Split(serial, "\n") {
				if strings.HasPrefix(line, "CLOUDOS_LAYERBOOT_") || strings.HasPrefix(line, "CloudOSLayer: ") {
					t.Log(strings.TrimSuffix(line, "\r"))
				}
			}
		})
	}
}

func fixtureInput(t *testing.T, setting, fallback string) []byte {
	t.Helper()
	return readFixture(t, fixtureInputPath(t, setting, fallback), 8<<20)
}

func fixtureInputPath(t *testing.T, setting, fallback string) string {
	t.Helper()
	path := os.Getenv(setting)
	if path == "" {
		path = fallback
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			t.Skipf("missing %s (%s); set %s to a trusted local file", filepath.Base(path), path, setting)
		}
	}
	path, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func readFixture(t *testing.T, path string, limit int64) []byte {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
		t.Fatalf("expected a regular fixture file of 1–%d bytes: %s: %v", limit, path, err)
	}
	contents, err := os.ReadFile(path)
	if err != nil || int64(len(contents)) != info.Size() {
		t.Fatalf("cannot read fixture %s: %v", path, err)
	}
	return contents
}

func writeFixture(t *testing.T, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(name, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func compileProbeEFI(t *testing.T, temp, assets string, tools map[string]string, name, nonce string) []byte {
	t.Helper()
	obj, efi := name+".obj", name+".efi"
	command(t, temp, tools["clang"], "--target=x86_64-pc-windows-msvc", "-std=c17", "-Os", "-ffreestanding", "-fno-stack-protector", "-mno-red-zone",
		"-Wall", "-Wextra", "-Werror", `-DPROBE_NONCE="`+nonce+`"`, "-c", filepath.Join(assets, name+".c"), "-o", obj)
	command(t, temp, tools["ld.lld"], "-flavor", "link", "/nologo", "/nodefaultlib", "/machine:x64", "/fixed:no", "/subsystem:efi_application", "/entry:efi_main", "/out:"+efi, obj)
	return readFixture(t, filepath.Join(temp, efi), 1<<20)
}

func stageProbe(t *testing.T, cli, systems, out, loaderPath string, loader, expectedConfig []byte) ([]byte, []byte) {
	t.Helper()
	output := command(t, systems, cli, "layer-stage", "--systems-dir", systems, "--system-id", systemID, "--version", initial, "--role", "guest",
		"--output-dir", out, "--loader", loaderPath, "--volume", outerVolume.String(), "--volume-dir", probeDirectory)
	var reply struct {
		Protocol int    `json:"protocol"`
		OK       bool   `json:"ok"`
		Command  string `json:"command"`
		Result   struct {
			Status       string `json:"status"`
			BootNext     *bool  `json:"boot_next"`
			WindowsReady *bool  `json:"windows_ready"`
		} `json:"result"`
	}
	if err := json.Unmarshal(output, &reply); err != nil || reply.Protocol != 1 || !reply.OK || reply.Command != "layer-stage" || reply.Result.Status != "staged" ||
		reply.Result.BootNext == nil || *reply.Result.BootNext || reply.Result.WindowsReady == nil || *reply.Result.WindowsReady {
		t.Fatalf("layer-stage did not report an offline-only bundle: %v\n%s", err, output)
	}
	bundle := filepath.Join(out, "EFI", "CloudOS")
	stagedLoader := readFixture(t, filepath.Join(bundle, "CloudOSLayer.efi"), 8<<20)
	config := readFixture(t, filepath.Join(bundle, "layerboot.cfg"), 4096)
	if !bytes.Equal(config, expectedConfig) || !bytes.Equal(stagedLoader, loader) {
		t.Fatalf("layer-stage bundle bytes do not match the selected chain and loader: %q", config)
	}
	t.Log("using layer-stage's exact offline EFI bundle bytes")
	return stagedLoader, config
}

func bootProbe(t *testing.T, dir, qemu, data string) (string, int) {
	t.Helper()
	args := []string{"-no-user-config", "-nodefaults", "-machine", "q35,accel=tcg", "-smp", "1", "-m", "192M",
		"-display", "none", "-monitor", "none", "-serial", "stdio", "-nic", "none", "-no-reboot",
		"-device", "isa-debug-exit,iobase=0x501,iosize=4",
		"-drive", "if=pflash,unit=0,format=raw,readonly=on,file=code.fd",
		"-drive", "if=pflash,unit=1,format=raw,file=vars.fd",
		"-drive", "if=none,id=fixture,format=qcow2,readonly=on,file=outer.qcow2",
		"-device", "virtio-blk-pci,drive=fixture,bootindex=1,romfile="}
	if data != "" {
		args = append(args, "-L", data)
	}
	serial, stderr, err := runTool(60*time.Second, dir, qemu, args...)
	if err == nil {
		return string(serial), 0
	}
	var exited *exec.ExitError
	if !errors.As(err, &exited) || (exited.ExitCode() != 33 && exited.ExitCode() != 35) {
		t.Fatalf("probe QEMU failed (60s deadline): %v\n%s\n%s", err, stderr, serial)
	}
	return string(serial), exited.ExitCode()
}
