package factorynative

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"clouddesktop/guestool/internal/baseline"
	"clouddesktop/guestool/internal/disklayout"
	"clouddesktop/guestool/internal/imagebundle"
	"clouddesktop/guestool/internal/imagerelease"
	"clouddesktop/guestool/internal/vhdx"
)

const (
	blankPolicyPath = "/etc/tci/lan-first-install.json"
	blankIntentPath = "/etc/tci/.lan-first-install.pending"
	blankAssetPath  = "/etc/tci/lan-first-install-boot"
	blankSeedPath   = "/etc/tci/native-vhdx.json"
)

type blankPolicy struct {
	target, template     profile
	managerHash, bcdHash string
}

type blankDistributionTarget struct {
	policy    blankPolicy
	state     identity
	serial    uint64
	freeBytes uint64
}

type blankPolicyDocument struct {
	SchemaVersion     int    `json:"schemaVersion"`
	SystemID          string `json:"systemId"`
	Name              string `json:"name"`
	MachineUUID       string `json:"machineUuid"`
	DiskGUID          string `json:"diskGuid"`
	ESPPartUUID       string `json:"espPartUuid"`
	CachePartUUID     string `json:"cachePartUuid"`
	TemplateDiskGUID  string `json:"templateDiskGuid"`
	TemplateESP       string `json:"templateEspPartUuid"`
	TemplateCache     string `json:"templateCachePartUuid"`
	BootManagerSHA256 string `json:"bootManagerSha256"`
	BCDTemplateSHA256 string `json:"bcdTemplateSha256"`
}

func loadBlankDistributionPolicy() (blankPolicy, error) {
	data, err := readLocalDistributionFile(blankPolicyPath, 8192)
	if err != nil {
		return blankPolicy{}, err
	}
	return parseBlankDistributionPolicy(data)
}

func parseBlankDistributionPolicy(data []byte) (blankPolicy, error) {
	var document blankPolicyDocument
	invalid := errors.New("invalid locally authorized first-install policy")
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil || decoder.Decode(new(any)) != io.EOF || document.SchemaVersion != 1 || !imagerelease.ValidSystemID(document.SystemID) {
		return blankPolicy{}, invalid
	}
	if !strictProvisionObject(data, 12) || !validSealGeneration(document.BootManagerSHA256) || !validSealGeneration(document.BCDTemplateSHA256) {
		return blankPolicy{}, invalid
	}
	policy := blankPolicy{target: profile{systemID: document.SystemID, name: document.Name}, managerHash: document.BootManagerSHA256, bcdHash: document.BCDTemplateSHA256}
	for _, field := range []struct {
		text string
		id   *vhdx.GUID
	}{{document.MachineUUID, &policy.target.machine}, {document.DiskGUID, &policy.target.disk}, {document.ESPPartUUID, &policy.target.esp},
		{document.CachePartUUID, &policy.target.cache}, {document.TemplateDiskGUID, &policy.template.disk},
		{document.TemplateESP, &policy.template.esp}, {document.TemplateCache, &policy.template.cache}} {
		id, err := vhdx.ParseGUID(field.text)
		if err != nil || id.IsZero() || allBytes(id[:], 0xff) || !strings.EqualFold(id.String(), field.text) {
			return blankPolicy{}, invalid
		}
		*field.id = id
	}
	if policy.template.disk == policy.template.esp || policy.template.disk == policy.template.cache || policy.template.esp == policy.template.cache {
		return blankPolicy{}, invalid
	}
	probe := policy.target
	probe.base[0], probe.blank[0] = 1, 2
	return policy, errors.Join(checkBlankTargetIdentity(policy.target), validateDistributionProfile(probe))
}

func checkBlankTargetIdentity(target profile) error {
	if target.disk == target.esp || target.disk == target.cache || target.esp == target.cache {
		return errors.New("first-install GPT identities must be distinct")
	}
	return nil
}

func encodeDistributionProfile(registered profile) ([]byte, error) {
	return json.Marshal(map[string]any{"schemaVersion": 1, "systemId": registered.systemID, "name": registered.name,
		"machineUuid": registered.machine.String(), "diskGuid": registered.disk.String(), "espPartUuid": registered.esp.String(),
		"cachePartUuid": registered.cache.String(), "baseSha256": hex.EncodeToString(registered.base[:]), "blankSha256": hex.EncodeToString(registered.blank[:])})
}

func validateDistributionProfile(registered profile) error {
	data, err := encodeDistributionProfile(registered)
	if err != nil {
		return err
	}
	actual, err := parseProfile(data)
	if err != nil || actual != registered {
		return errors.Join(errors.New("invalid local native enrollment"), err)
	}
	return nil
}

func readLocalDistributionFile(path string, size int64) ([]byte, error) {
	parent, err := openTrustedDir(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	fd, err := syscall.Openat(int(parent.Fd()), filepath.Base(path), syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !rootOwned(info, false) || info.Size() < 1 || info.Size() > size {
		return nil, errors.Join(errors.New("untrusted first-install local file"), err)
	}
	return fileBound(file, size)
}

func requireNoBlankIntent() error {
	if _, err := os.Lstat(blankIntentPath); !errors.Is(err, os.ErrNotExist) {
		return errors.New("unfinished or unreadable native first-install intent; preserve all files and inspect offline")
	}
	return nil
}

func identifyBlankDistribution(ctx context.Context, policy blankPolicy) (blankDistributionTarget, error) {
	return identifyBlankDistributionWithAssets(ctx, policy, true)
}

func identifyBlankDistributionWithAssets(ctx context.Context, policy blankPolicy, checkAssets bool) (blankDistributionTarget, error) {
	var target blankDistributionTarget
	if err := requireNoBlankIntent(); err != nil {
		return target, err
	}
	for _, path := range []string{profilePath, "/etc/tci/desktop-volume.json", "/var/lib/" + sealDir} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return target, fmt.Errorf("first install requires no prior Windows registration or seal (%s)", path)
		}
	}
	if err := checkMachine(policy.target); err != nil {
		return target, err
	}
	disk, err := findDisk(ctx, policy.target)
	if err != nil || !disk.installed {
		return target, errors.Join(errors.New("first install requires the running, installed CloudOS P3"), err)
	}
	if _, err := readBlankSeed(disk); err != nil {
		return target, err
	}
	if err := checkEFIFS(); err != nil {
		return target, err
	}
	boot, err := inspectFirmwareMode(linuxEFI{}, disk.table.parts[0], false)
	if err != nil || boot.next != nil || boot.cloud.name == "" || boot.cloud.num != le.Uint16(boot.current) || boot.windows.name != "" {
		return target, errors.Join(errors.New("first install needs CloudOS-first UEFI, no Windows entry and no BootNext"), err)
	}
	target = blankDistributionTarget{policy: policy, state: identity{disk: disk, firmware: boot}}
	cache := disk.parts[3]
	if err := requireIdleCache(cache); err != nil {
		return target, err
	}
	file, err := openBlock(cache.path, cache.dev, syscall.O_EXCL)
	if err != nil {
		return target, err
	}
	var sector [512]byte
	if err := errors.Join(readAt(file, sector[:], 0), file.Close()); err != nil {
		return target, err
	}
	target.serial = le.Uint64(sector[72:])
	if string(sector[3:11]) != "NTFS    " || le.Uint16(sector[510:]) != 0xaa55 || target.serial == 0 {
		return target, errors.New("invalid blank WINCACHE NTFS identity")
	}
	if err := target.checkESP(ctx); err != nil {
		return target, err
	}
	if checkAssets {
		if _, _, err := target.bootAssets(); err != nil {
			return target, err
		}
	}
	if err := target.mount(ctx, false, func(point string) error {
		var err error
		target.freeBytes, err = distributionFree(point)
		return err
	}); err != nil {
		return target, err
	}
	return target, nil
}

func readBlankSeed(disk diskTarget) (bool, error) {
	data, err := readLocalDistributionFile(blankSeedPath, 8192)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var seed struct {
		Protocol    int                 `json:"protocol"`
		Identity    disklayout.Identity `json:"identity"`
		CloudBoot   string              `json:"cloud_boot"`
		WindowsBoot string              `json:"windows_boot"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if !strictProvisionObject(data, 4) || decoder.Decode(&seed) != nil || seed.Protocol != 1 || seed.WindowsBoot != "" ||
		!readDiskID(disk.table.id, seed.Identity.DiskGUID) || !readDiskID(disk.table.parts[0].id, seed.Identity.ESPPARTUUID) ||
		!readDiskID(disk.table.parts[2].id, seed.Identity.CloudPARTUUID) || !readDiskID(disk.table.parts[3].id, seed.Identity.CachePARTUUID) {
		return false, errors.New("existing native registration is not an unused matching CloudOS installer seed")
	}
	return true, nil
}

func strictProvisionObject(data []byte, count int) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if opener, err := decoder.Token(); err != nil || opener != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool, count)
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		name = strings.ToLower(name)
		if err != nil || !ok || seen[name] {
			return false
		}
		seen[name] = true
		var raw json.RawMessage
		if decoder.Decode(&raw) != nil || bytes.Equal(raw, []byte("null")) {
			return false
		}
		if len(raw) != 0 && raw[0] == '{' && !strictProvisionObject(raw, 4) {
			return false
		}
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return false
	}
	_, err := decoder.Token()
	return err == io.EOF && len(seen) == count
}

func (blank blankDistributionTarget) status() DistributionState {
	target := blank.policy.target
	return DistributionState{SystemID: target.systemID, Empty: true, FreeBytes: blank.freeBytes,
		Token: distributionHash([]any{"cloudos/native-blank/v1", target.systemID, target.machine, target.disk, target.esp, target.cache, blank.serial, blank.state.firmware.cloud.data, blank.policy.managerHash, blank.policy.bcdHash})}
}

func (blank blankDistributionTarget) mount(ctx context.Context, write bool, use func(string) error) error {
	host := linuxHost{blank.policy.target}
	flags, err := host.checkOuter(ctx, blank.state, logMaxBytes)
	if err != nil {
		return err
	}
	if err := withCacheMount(ctx, blank.state.disk.parts[3], write, func(point string) error {
		if err := requireBlankWindowsArea(point); err != nil {
			return err
		}
		return use(point)
	}); err != nil {
		return err
	}
	after, err := host.checkOuter(ctx, blank.state, logMaxBytes)
	if err != nil || flags != after {
		return errors.Join(errors.New("blank WINCACHE did not unmount cleanly"), err)
	}
	return nil
}

func requireBlankWindowsArea(point string) error {
	root, err := os.OpenRoot(point)
	if err != nil {
		return err
	}
	defer root.Close()
	check := func(parent *os.Root, allowed map[string]bool) error {
		directory, err := parent.Open(".")
		if err != nil {
			return err
		}
		defer directory.Close()
		entries, err := directory.Readdirnames(len(allowed) + 1)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		for _, entry := range entries {
			if !allowed[entry] {
				return fmt.Errorf("first install refused unregistered WINCACHE entry %q", entry)
			}
		}
		return nil
	}
	if err := check(root, map[string]bool{"CloudOS": true, receiveScratchName: true}); err != nil {
		return err
	}
	for _, name := range []string{"CloudOS", receiveScratchName} {
		if _, err := root.Lstat(name); errors.Is(err, os.ErrNotExist) {
			continue
		}
		child, err := factoryDir(root, name)
		if err != nil {
			return err
		}
		defer child.Close()
		if err := noAlternateType(point, name, true); err != nil {
			return err
		}
		if name == receiveScratchName {
			continue
		}
		if err := check(child, map[string]bool{"Control": true}); err != nil {
			return err
		}
		if _, err := child.Lstat("Control"); errors.Is(err, os.ErrNotExist) {
			continue
		}
		control, err := factoryDir(child, "Control")
		if err != nil {
			return err
		}
		defer control.Close()
		if err := errors.Join(noAlternateType(point+"/CloudOS", "Control", true), check(control, nil)); err != nil {
			return err
		}
	}
	return nil
}

func (blank blankDistributionTarget) install(ctx context.Context, manifest imagebundle.Manifest) (DistributionReceipt, error) {
	var empty DistributionReceipt
	registered := blank.policy.target
	hash, err := hex.DecodeString(manifest.V0.SHA256)
	if err != nil {
		return empty, err
	}
	copy(registered.base[:], hash)
	manager, bcd, err := blank.bootAssets()
	if err != nil {
		return empty, err
	}
	if err := blank.verifyCandidates(ctx, manifest); err != nil {
		return empty, err
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if err := writeNewLocalFile(blankIntentPath, []byte(distributionManifestHash(manifest)+"\n")); err != nil {
		return empty, err
	}
	fail := func(err error) (DistributionReceipt, error) {
		return empty, errors.Join(errors.New("native first install is incomplete; preserve the local intent and disks; no receipt issued"), err)
	}
	if err := blank.installBase(ctx, manifest, &registered); err != nil {
		return fail(err)
	}
	if err := blank.installESP(ctx, manager, bcd); err != nil {
		return fail(err)
	}
	if err := blank.registerWindowsEFI(ctx); err != nil {
		return fail(err)
	}
	if present, err := readBlankSeed(blank.state.disk); err != nil {
		return fail(err)
	} else if present {
		if err := archiveBlankSeed(); err != nil {
			return fail(err)
		}
	}
	data, err := encodeDistributionProfile(registered)
	if err = errors.Join(err, validateDistributionProfile(registered)); err != nil {
		return fail(err)
	}
	if err := writeNewLocalFile(profilePath, data); err != nil {
		return fail(err)
	}
	host := linuxHost{registered}
	state, err := host.identify(ctx)
	if err != nil || !sameDisk(blank.state.disk, state.disk) || state.next != nil || state.cacheBusy {
		return fail(errors.Join(errors.New("local boot registration did not match the target"), err))
	}
	if err := host.inspectESP(ctx, state); err != nil {
		return fail(err)
	}
	generation, err := host.sealCache(ctx, state)
	if err != nil {
		return fail(err)
	}
	root, err := openSealDir(state.disk, false)
	if err != nil {
		return fail(err)
	}
	defer root.Close()
	seal, actual, err := readSeal(root)
	if err != nil || generation != actual || seal.CacheSerial != blank.serial {
		return fail(errors.Join(errors.New("cannot read back first-install seal"), err))
	}
	key, err := versionCatalogKey(root, true)
	if err != nil {
		return fail(err)
	}
	engine, err := baseline.Open(root, baseline.Binding{Installation: seal.Machine + ":" + seal.Disk, SealGeneration: generation}, key, registered.systemID)
	if err != nil {
		return fail(err)
	}
	store := versionStorage{host, state, seal}
	if err := store.initializeCatalog(ctx, true, engine.Initialize); err != nil {
		return fail(err)
	}
	catalog, err := engine.Load()
	if err != nil {
		return fail(err)
	}
	session := portableSession{store, engine, catalog}
	if manifest.V1 != nil {
		req, err := portableImportRequest(manifest)
		if err != nil {
			return fail(err)
		}
		if err := session.installCandidate(ctx, manifest, req, nil, func(mount versionMount, name string) error {
			return promoteDistributionCandidate(ctx, mount.point, manifest, *manifest.V1, name)
		}, nil); err != nil {
			return fail(err)
		}
	}
	receipt, err := session.distributionReceipt(ctx, manifest)
	if err != nil {
		return fail(err)
	}
	if err := removeLocalBlankIntent(); err != nil {
		return fail(err)
	}
	return receipt, nil
}

func writeNewLocalFile(path string, data []byte) error {
	dir, err := openTrustedDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	fd, err := syscall.Openat(int(dir.Fd()), filepath.Base(path), syscall.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_CREAT|syscall.O_EXCL, 0600)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), path)
	return errors.Join(writeAll(file, data), file.Sync(), file.Close(), dir.Sync())
}

func removeLocalBlankIntent() error {
	dir, err := openTrustedDir(filepath.Dir(blankIntentPath))
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := syscall.Unlinkat(int(dir.Fd()), filepath.Base(blankIntentPath)); err != nil {
		return err
	}
	return dir.Sync()
}

func archiveBlankSeed() error {
	data, err := readLocalDistributionFile(blankSeedPath, 8192)
	if err != nil {
		return err
	}
	if err := writeNewLocalFile(blankSeedPath+".pre-lan", data); err != nil {
		return err
	}
	dir, err := openTrustedDir(filepath.Dir(blankSeedPath))
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := syscall.Unlinkat(int(dir.Fd()), filepath.Base(blankSeedPath)); err != nil {
		return err
	}
	return dir.Sync()
}
