package layerboot

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLayerBootNTFS(t *testing.T) {
	if os.Getenv("CLOUDOS_LAYERBOOT_NTFS") != "1" {
		t.Skip("set CLOUDOS_LAYERBOOT_NTFS=1 to run the disposable NTFS QEMU/OVMF acceptance")
	}
	tools := make(map[string]string)
	for _, name := range []string{"qemu-img", "qemu-io", "qemu-system-x86_64", "clang", "ld.lld"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatalf("NTFS acceptance requires %s on PATH: %v", name, err)
		}
		tools[name] = path
	}
	workspace, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	assets := ntfsSetting(t, "CLOUDOS_LAYERBOOT_ASSETS", filepath.Join(workspace, "cloudos", "tests", "layerboot"))
	loader := readFixture(t, ntfsSetting(t, "CLOUDOS_LAYERBOOT_EFI", filepath.Join(workspace, "cloudos", "firmware", "uefi", "build", "CloudOSLayer.efi")), 8*ntfsMiB)
	code := readFixture(t, ntfsSetting(t, "CLOUDOS_LAYERBOOT_OVMF_CODE", "/usr/share/OVMF/OVMF_CODE_4M.fd"), 8*ntfsMiB)
	vars := readFixture(t, ntfsSetting(t, "CLOUDOS_LAYERBOOT_OVMF_VARS", "/usr/share/OVMF/OVMF_VARS_4M.fd"), 8*ntfsMiB)
	qemuData := ""
	if os.Getenv("CLOUDOS_LAYERBOOT_QEMU_DATA") != "" {
		qemuData = ntfsSetting(t, "CLOUDOS_LAYERBOOT_QEMU_DATA", "")
		if info, err := os.Stat(qemuData); err != nil || !info.IsDir() {
			t.Fatalf("CLOUDOS_LAYERBOOT_QEMU_DATA is not a directory: %s: %v", qemuData, err)
		}
	}
	layout := loadNTFSLayout(t, ntfsSetting(t, "CLOUDOS_LAYERBOOT_NTFS_TEMPLATE", filepath.Join(assets, "ntfs", ntfsFixtureFile)))
	t.Logf("CloudOSLayer.efi SHA-256 %x; NTFS 3.1 fixture: %d bytes, 4096-byte clusters", sha256.Sum256(loader), ntfsVolumeSize)
	temp := t.TempDir()
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	probeID := hex.EncodeToString(nonce[:])
	launcher := compileProbeEFI(t, temp, assets, tools, "launcher", probeID)
	probe := compileProbeEFI(t, temp, assets, tools, "probe", probeID)
	images, high := buildNTFSChain(t, temp, tools, probe, probeID)
	volume := append([]ntfsSpan(nil), layout.spans...)
	for index, data := range images {
		volume = append(volume, ntfsFileSpans(t, layout.runs[index], 0, data)...)
	}
	highSpans := ntfsFileSpans(t, layout.runs[2], ntfsHighCluster-ntfsQCOWCluster, high)
	markerOffset := uint64(partitionLBA*sectorSize+markerOffsets[2]) % ntfsQCOWCluster
	marker := ntfsFileSpans(t, layout.runs[2], ntfsHighCluster+markerOffset, high[ntfsQCOWCluster+markerOffset:][:sectorSize])
	if len(marker) != 1 || !bytes.Equal(marker[0].data[:35], []byte("L2:"+probeID)) {
		t.Fatal("NTFS L2 high extent does not contain the probe marker")
	}
	volume = append(volume, highSpans...)
	t.Logf("L2 virtual sector byte %d maps to qcow2 file byte %d (>4 GiB), NTFS volume byte %d, outer virtual disk byte %d",
		partitionLBA*sectorSize+markerOffsets[2], ntfsHighCluster+markerOffset, marker[0].offset, ntfsFirstLBA*sectorSize+marker[0].offset)
	t.Log("NTFS sparse.qcow2 has a real $DATA sparse flag (0x8000) and hole after a valid qcow2 prefix")
	for _, trial := range []struct {
		name, image, reject string
		volume              diskGUID
	}{
		{"chain", ntfsNames[2], "", outerVolume},
		{"wrong_volume", ntfsNames[2], "0x800000000000000e", unknownVolume},
		{"esp_as_volume", ntfsNames[2], "0x800000000000000f", outerESP},
		{"sparse_file", ntfsNames[3], "0x8000000000000003", outerVolume},
	} {
		t.Run(trial.name, func(t *testing.T) {
			bootDir := t.TempDir()
			config := fmt.Sprintf("protocol=1\nvolume=%s\ndir=%s\nimage=%s\n", trial.volume, probeDirectory, trial.image)
			esp := []diskFile{{`EFI\BOOT\BOOTX64.EFI`, launcher}, {`EFI\CloudOS\CloudOSLayer.efi`, loader}, {`EFI\CloudOS\layerboot.cfg`, []byte(config)}}
			writeNTFSOuter(t, bootDir, tools, append(ntfsOuterGPT(t, esp), addNTFSOffset(volume)...))
			outer := filepath.Join(bootDir, "outer.qcow2")
			if info, err := os.Stat(outer); err != nil || info.Size() > 48*ntfsMiB {
				t.Fatalf("outer qcow2 must stay below 48 MiB: %v (%v)", info, err)
			} else {
				t.Logf("outer qcow2: %d physical file bytes for %d virtual disk bytes", info.Size(), ntfsDiskSize)
			}
			writeFixture(t, filepath.Join(bootDir, "code.fd"), code)
			writeFixture(t, filepath.Join(bootDir, "vars.fd"), vars)
			before := fileSHA(t, outer)
			serial, exit := bootProbe(t, bootDir, tools["qemu-system-x86_64"], qemuData)
			if after := fileSHA(t, outer); after != before {
				t.Fatalf("read-only outer qcow2 changed: %x → %x", before, after)
			}
			if err := checkProbeSerial(serial, exit, probeID, trial.reject, false); err != nil {
				t.Fatalf("%v\n%s", err, serial)
			}
			t.Logf("QEMU exit %d; unchanged outer SHA-256 %x", exit, before)
			for _, line := range strings.Split(serial, "\n") {
				if strings.HasPrefix(line, "CLOUDOS_LAYERBOOT_") || strings.HasPrefix(line, "CloudOSLayer: ") {
					t.Log(strings.TrimSuffix(line, "\r"))
				}
			}
		})
	}
}

func ntfsSetting(t *testing.T, name, fallback string) string {
	t.Helper()
	path := os.Getenv(name)
	if path == "" {
		path = fallback
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return absolute
}

func buildNTFSChain(t *testing.T, dir string, tools map[string]string, probe []byte, nonce string) ([len(ntfsNames)][]byte, []byte) {
	t.Helper()
	fixture := qcowFixture{dir: dir, img: tools["qemu-img"], io: tools["qemu-io"]}
	inner, err := makeProbeDisk(probePartition{espType, innerVolume, []diskFile{{`EFI\BOOT\BOOTX64.EFI`, probe}}})
	if err != nil {
		t.Fatal(err)
	}
	markers := [3][]byte{}
	for index := range markers {
		markers[index] = make([]byte, sectorSize)
		copy(markers[index], fmt.Sprintf("L%d:%s", index, nonce))
	}
	copy(inner[partitionLBA*sectorSize+markerOffsets[0]:], markers[0])
	writeFixture(t, filepath.Join(dir, "inner.img"), inner)
	command(t, dir, fixture.img, "convert", "-f", "raw", "-O", "qcow2", "-o", "cluster_size=65536", "inner.img", ntfsNames[0])
	for index := 1; index < len(ntfsNames)-1; index++ {
		command(t, dir, fixture.img, "create", "-f", "qcow2", "-o", "cluster_size=65536", "-F", "qcow2", "-b", ntfsNames[index-1], ntfsNames[index])
		fixture.chain(t, ntfsNames[index])
		pattern := fmt.Sprintf("marker-%d.bin", index)
		writeFixture(t, filepath.Join(dir, pattern), markers[index])
		command(t, dir, fixture.io, "-f", "qcow2", "-c", fmt.Sprintf("write -q -s %s %d %d", pattern, partitionLBA*sectorSize+markerOffsets[index], sectorSize), ntfsNames[index])
	}
	if chain := fixture.chain(t, ntfsNames[2]); !slices.Equal(chain, []string{ntfsNames[2], ntfsNames[1], ntfsNames[0]}) {
		t.Fatalf("not L2 → L1 → L0: %q", chain)
	}
	markerByte := partitionLBA*sectorSize + markerOffsets[2]
	var mapping []struct {
		Start  uint64 `json:"start"`
		Length uint64 `json:"length"`
		Depth  int    `json:"depth"`
		Offset uint64 `json:"offset"`
		Data   bool   `json:"data"`
	}
	output := command(t, dir, fixture.img, "map", "--output=json", "-f", "qcow2", ntfsNames[2])
	if err := json.Unmarshal(output, &mapping); err != nil {
		t.Fatalf("qcow2 map: %v\n%s", err, output)
	}
	limits := [...]int64{4 * ntfsMiB, ntfsMiB, ntfsMiB}
	var images [len(ntfsNames)][]byte
	for index, limit := range limits {
		image := readFixture(t, filepath.Join(dir, ntfsNames[index]), limit)
		if extra := len(image) % sectorSize; extra != 0 {
			image = append(image, make([]byte, sectorSize-extra)...)
		}
		images[index] = image
	}
	images[3] = bytes.Clone(images[2])
	for _, entry := range mapping {
		if entry.Depth == 0 && entry.Data && entry.Start <= uint64(markerByte) && uint64(markerByte)-entry.Start < entry.Length {
			oldOffset := entry.Offset + uint64(markerByte) - entry.Start - uint64(markerByte%ntfsQCOWCluster)
			high := relocateNTFSMarker(t, images[2], oldOffset, uint64(markerByte))
			if !bytes.Equal(high[ntfsQCOWCluster+markerByte%ntfsQCOWCluster:][:sectorSize], markers[2]) {
				t.Fatal("relocated L2 cluster did not contain its complete marker sector")
			}
			return images, high
		}
	}
	t.Fatalf("qemu-img did not find the top marker in L2: %s", output)
	return images, nil
}

func relocateNTFSMarker(t *testing.T, image []byte, oldOffset, guestOffset uint64) []byte {
	t.Helper()
	const (
		copied    = uint64(1) << 63
		mask      = uint64(0x00fffffffffffe00)
		perL2     = uint64(ntfsQCOWCluster / 8)
		perRef    = uint64(ntfsQCOWCluster / 2)
		newRef    = uint64(ntfsHighCluster - ntfsQCOWCluster)
		highIndex = uint64(ntfsHighCluster / ntfsQCOWCluster)
	)
	field := func(offset uint64, size uint64) []byte {
		if offset > uint64(len(image)) || size > uint64(len(image))-offset {
			t.Fatalf("qcow2 relocation field is out of bounds: %d + %d of %d", offset, size, len(image))
		}
		return image[offset : offset+size]
	}
	get := func(offset uint64) uint64 { return binary.BigEndian.Uint64(field(offset, 8)) }
	put := func(offset, value uint64) { binary.BigEndian.PutUint64(field(offset, 8), value) }
	if string(field(0, 4)) != "QFI\xfb" || binary.BigEndian.Uint32(field(4, 4)) != 3 ||
		binary.BigEndian.Uint32(field(20, 4)) != 16 || binary.BigEndian.Uint32(field(96, 4)) != 4 ||
		oldOffset%ntfsQCOWCluster != 0 || oldOffset/ntfsQCOWCluster >= perRef || newRef/ntfsQCOWCluster/perRef != highIndex/perRef {
		t.Fatal("expected qcow2 v3 with standard 64 KiB clusters, low source offset and 16-bit refcounts")
	}
	guestCluster := guestOffset / ntfsQCOWCluster
	l1 := get(40)
	l2 := get(l1+8*(guestCluster/perL2)) & mask
	entry := l2 + 8*(guestCluster%perL2)
	refTable := get(48)
	oldRef := get(refTable)
	oldCount := field(oldRef+2*(oldOffset/ntfsQCOWCluster), 2)
	newTableEntry := refTable + 8*(highIndex/perRef)
	if l2 == 0 || oldRef == 0 || get(entry) != copied|oldOffset || get(newTableEntry) != 0 || binary.BigEndian.Uint16(oldCount) != 1 {
		t.Fatal("unexpected qcow2 mapping or refcounts for fixture L2 extent")
	}
	high := make([]byte, 2*ntfsQCOWCluster)
	binary.BigEndian.PutUint16(high[2*((newRef/ntfsQCOWCluster)%perRef):], 1)
	binary.BigEndian.PutUint16(high[2*(highIndex%perRef):], 1)
	oldData := field(oldOffset, ntfsQCOWCluster)
	copy(high[ntfsQCOWCluster:], oldData)
	clear(oldData)
	clear(oldCount)
	put(entry, copied|ntfsHighCluster)
	put(newTableEntry, newRef)
	return high
}
