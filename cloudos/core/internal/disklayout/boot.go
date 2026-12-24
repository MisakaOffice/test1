package disklayout

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"debug/pe"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
)

const debianShimPath = "usr/lib/shim/shimx64.efi.signed"
const debianGRUBPath = "usr/lib/grub/x86_64-efi-signed/grubx64.efi.signed"
const BootLoaderPath = `\EFI\debian\shimx64.efi`
const defaultBootSelectorPath = "usr/local/libexec/cloudos-defaultboot.efi"
const defaultBootSelectorReceipt = defaultBootSelectorPath + ".sha256"

func emptyLinuxEnv() []byte {
	const head = "# GRUB Environment Block\nnext_entry=\n"
	return []byte(head + strings.Repeat("#", 1024-len(head)))
}

var kernelVersionPattern = regexp.MustCompile(`^[0-9][0-9A-Za-z.+_-]{0,95}$`)

type debianBoot struct {
	version                 string
	shim, grub              []byte
	defaultBootSelector     []byte
	kernelSum, initramfsSum [32]byte
}

func loadDebianBoot(root *os.Root) (debianBoot, error) {
	osRelease, err := root.ReadFile("usr/lib/os-release")
	if err != nil || !slices.Contains(strings.Split(string(osRelease), "\n"), "ID=debian") {
		return debianBoot{}, errors.New("trusted Debian installation source required for the signed boot chain")
	}
	shim, err := readBootEFI(root, debianShimPath)
	if err != nil {
		return debianBoot{}, fmt.Errorf("official Debian shim-signed is required at %s: %w", debianShimPath, err)
	}
	grub, err := readBootEFI(root, debianGRUBPath)
	if err != nil {
		return debianBoot{}, fmt.Errorf("official Debian grub-efi-amd64-signed is required at %s: %w", debianGRUBPath, err)
	}
	dir, err := root.Open("boot")
	if err != nil {
		return debianBoot{}, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return debianBoot{}, err
	}
	slices.Sort(names)
	var version string
	var kernelSum [32]byte
	for _, name := range names {
		candidate, isKernel := strings.CutPrefix(name, "vmlinuz-")
		if !isKernel || !kernelVersionPattern.MatchString(candidate) || !regularSourceFile(root, "boot/initrd.img-"+candidate) {
			continue
		}
		kernel, err := readBootEFI(root, "boot/"+name)
		if err != nil {
			return debianBoot{}, fmt.Errorf("CloudOS kernel %s is not a signed x64 EFI binary: %w", name, err)
		}
		if version != "" {
			return debianBoot{}, errors.New("installation source must provide only one signed kernel with a matching initramfs")
		}
		version = candidate
		kernelSum = sha256.Sum256(kernel)
	}
	if version == "" {
		return debianBoot{}, errors.New("installation source is missing a signed Debian kernel and matching initramfs in /boot")
	}
	initramfsSum, err := hashInstallFile(root, "boot/initrd.img-"+version)
	if err != nil {
		return debianBoot{}, err
	}
	selector, err := readOptionalDefaultBootSelector(root)
	if err != nil {
		return debianBoot{}, err
	}
	return debianBoot{version: version, shim: shim, grub: grub, defaultBootSelector: selector, kernelSum: kernelSum, initramfsSum: initramfsSum}, nil
}

func readOptionalDefaultBootSelector(root *os.Root) ([]byte, error) {
	before, err := root.Lstat(defaultBootSelectorPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() < 512 || before.Size() > 8<<20 {
		return nil, errors.New("expected a bounded regular default boot EFI image")
	}
	data, err := root.ReadFile(defaultBootSelectorPath)
	if err != nil {
		return nil, err
	}
	receipt, err := root.ReadFile(defaultBootSelectorReceipt)
	if err != nil {
		return nil, fmt.Errorf("default boot selector receipt is required beside %s: %w", defaultBootSelectorPath, err)
	}
	want := strings.TrimSpace(string(receipt))
	if len(want) != 2*sha256.Size {
		return nil, errors.New("invalid default boot selector SHA-256 receipt")
	}
	decoded, err := hex.DecodeString(want)
	if err != nil || len(decoded) != sha256.Size {
		return nil, errors.New("invalid default boot selector SHA-256 receipt")
	}
	got := sha256.Sum256(data)
	if !slices.Equal(got[:], decoded) {
		return nil, errors.New("default boot selector SHA-256 mismatch")
	}
	if err := checkUnsignedEFIApplication(bytes.NewReader(data)); err != nil {
		return nil, err
	}
	return data, nil
}

func checkUnsignedEFIApplication(reader io.ReaderAt) error {
	image, err := pe.NewFile(reader)
	if err != nil {
		return err
	}
	header, ok := image.OptionalHeader.(*pe.OptionalHeader64)
	if !ok || image.Machine != pe.IMAGE_FILE_MACHINE_AMD64 || header.Subsystem != pe.IMAGE_SUBSYSTEM_EFI_APPLICATION {
		return errors.New("expected an x64 EFI application")
	}
	return nil
}

var installExecutables = [...]string{
	"usr/lib/systemd/systemd",
	"usr/local/libexec/cloudos-runtime",
	"usr/local/libexec/cloudos-systems",
	"usr/local/libexec/cloudos-fleet",
}

func verifyInstalledExecutables(source, installed *os.Root) error {
	names := installExecutables[:]
	const selector = "usr/local/libexec/cloudos-factory.efi"
	_, loaderErr := source.Lstat(selector)
	_, receiptErr := source.Lstat(selector + ".sha256")
	if !errors.Is(loaderErr, os.ErrNotExist) || !errors.Is(receiptErr, os.ErrNotExist) {
		names = append(names, selector, selector+".sha256", "usr/local/libexec/cloudos-factory-native")
	}
	if _, err := source.Lstat(defaultBootSelectorPath); !errors.Is(err, os.ErrNotExist) {
		names = append(names, defaultBootSelectorPath, defaultBootSelectorReceipt)
	}
	for _, name := range names {
		want, err := hashInstallFile(source, name)
		if err != nil {
			return err
		}
		if got, err := hashInstallFile(installed, name); err != nil || got != want {
			return errors.Join(fmt.Errorf("installed system file %s failed readback", name), err)
		}
	}
	return nil
}

func hashInstallFile(root *os.Root, name string) ([32]byte, error) {
	var sum [32]byte
	before, err := root.Lstat(name)
	if err != nil || !before.Mode().IsRegular() || before.Size() <= 0 {
		return sum, fmt.Errorf("expected a nonempty regular file: %s", name)
	}
	file, err := root.Open(name)
	if err != nil {
		return sum, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !os.SameFile(before, info) || before.Size() != info.Size() {
		return sum, fmt.Errorf("installation file changed during open: %s", name)
	}
	hash := sha256.New()
	count, err := io.CopyN(hash, file, info.Size())
	if err != nil || count != info.Size() {
		return sum, fmt.Errorf("verify installation file %s: %w", name, err)
	}
	return [32]byte(hash.Sum(nil)), nil
}

func regularSourceFile(root *os.Root, name string) bool {
	info, err := root.Lstat(name)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func readBootEFI(root *os.Root, name string) ([]byte, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() < 512 || before.Size() > 64<<20 {
		return nil, errors.New("expected a bounded regular EFI image")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !os.SameFile(before, info) || before.Size() != info.Size() {
		return nil, errors.New("boot artifact changed during open")
	}
	if err := checkEFISignatureTable(file, info.Size()); err != nil {
		return nil, err
	}
	data := make([]byte, info.Size())
	_, err = io.ReadFull(file, data)
	return data, err
}

func checkEFISignatureTable(reader io.ReaderAt, size int64) error {
	image, err := pe.NewFile(reader)
	if err != nil {
		return err
	}
	header, ok := image.OptionalHeader.(*pe.OptionalHeader64)
	if !ok || image.Machine != pe.IMAGE_FILE_MACHINE_AMD64 || header.Subsystem != pe.IMAGE_SUBSYSTEM_EFI_APPLICATION {
		return errors.New("expected an x64 EFI application")
	}
	const directoryIndex = pe.IMAGE_DIRECTORY_ENTRY_SECURITY
	cert := header.DataDirectory[directoryIndex]
	if size < 8 || header.NumberOfRvaAndSizes <= directoryIndex || cert.VirtualAddress < header.SizeOfHeaders || cert.VirtualAddress == 0 || cert.VirtualAddress%8 != 0 ||
		cert.Size <= 8 || uint64(cert.VirtualAddress)+uint64(cert.Size) > uint64(size) {
		return errors.New("missing or invalid EFI certificate table")
	}
	var record [8]byte
	if _, err := reader.ReadAt(record[:], int64(cert.VirtualAddress)); err != nil {
		return err
	}
	length := binary.LittleEndian.Uint32(record[:])
	if length <= 8 || length > cert.Size || binary.LittleEndian.Uint16(record[4:]) != 0x0200 || binary.LittleEndian.Uint16(record[6:]) != 2 {
		return errors.New("missing PKCS#7 EFI certificate record")
	}
	return nil
}

func (boot debianBoot) fingerprint() string {
	return fmt.Sprintf("%s:%x:%x:%x:%x", boot.version, sha256.Sum256(boot.shim), sha256.Sum256(boot.grub), boot.kernelSum, boot.initramfsSum)
}

func verifyBootPackageChecksum(root *os.Root, checksums []byte, name string) error {
	var want []byte
	for line := range strings.SplitSeq(string(checksums), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[1] != name {
			continue
		}
		decoded, err := hex.DecodeString(fields[0])
		if want != nil || err != nil || len(decoded) != md5.Size {
			return errors.New("ambiguous or malformed Debian package checksum")
		}
		want = decoded
	}
	if want == nil {
		return errors.New("file is not listed in the Debian package checksum inventory")
	}
	bytes, err := root.ReadFile(name)
	if err != nil {
		return err
	}
	actual := md5.Sum(bytes)
	if !slices.Equal(actual[:], want) {
		return errors.New("boot file differs from the Debian package checksum inventory")
	}
	return nil
}

func (boot debianBoot) stage(esp *os.Root, identity Identity) error {
	config, err := boot.config(identity)
	if err != nil {
		return err
	}
	if err := esp.MkdirAll("EFI/debian", 0700); err != nil {
		return err
	}
	for _, file := range []struct {
		name string
		data []byte
	}{
		{"EFI/debian/shimx64.efi", boot.shim},
		{"EFI/debian/grubx64.efi", boot.grub},
		{"EFI/debian/grub.cfg", []byte(config)},
		{"EFI/debian/cloudos-linux.env", emptyLinuxEnv()},
	} {
		out, err := esp.OpenFile(file.name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = out.Write(file.data)
		if err = errors.Join(err, out.Sync(), out.Close()); err != nil {
			return err
		}
	}
	if len(boot.defaultBootSelector) > 0 {
		if err := esp.MkdirAll("EFI/CloudOS", 0700); err != nil {
			return err
		}
		out, err := esp.OpenFile("EFI/CloudOS/defaultboot.efi", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = out.Write(boot.defaultBootSelector)
		if err = errors.Join(err, out.Sync(), out.Close()); err != nil {
			return err
		}
	}
	return nil
}

func (boot debianBoot) config(identity Identity) (string, error) {
	if !validRegistration(nativeMounts, identity) || !kernelVersionPattern.MatchString(boot.version) {
		return "", errors.New("invalid registered GPT identity or kernel filename for GRUB")
	}
	return fmt.Sprintf(`set quiet=1
if regexp --set=1:cloud_disk '^\(([^,]+),gpt1\)/EFI/debian$' "$prefix"; then
    set source_esp=""
    set source_cloud=""
    set candidate="${cloud_disk},gpt3"
    if probe --set=source_esp --part-uuid "(${cloud_disk},gpt1)"; then
        if [ "$source_esp" = "%[1]s" ]; then
            if probe --set=source_cloud --part-uuid "($candidate)"; then
                if [ "$source_cloud" = "%[2]s" ]; then
                    set root="$candidate"
                    set esp_root="(${cloud_disk},gpt1)"
                    set defaultboot_env="${esp_root}/EFI/CloudOS/defaultboot.env"
                    set defaultboot_conf="${esp_root}/EFI/CloudOS/defaultboot.conf"
                    set defaultboot_efi="${esp_root}/EFI/CloudOS/defaultboot.efi"
                    set defaultboot_skip=""
                    set skip=""
                    if [ -f "$defaultboot_env" ]; then
                        if load_env -f "$defaultboot_env" skip; then
                            if [ "$skip" = "1" ]; then
                                set defaultboot_skip="1"
                                set skip=""
                                save_env -f "$defaultboot_env" skip
                            fi
                        fi
                    fi
                    set linux_env="(${cloud_disk},gpt1)/EFI/debian/cloudos-linux.env"
                    set next_entry=""
                    if load_env -f "$linux_env" next_entry; then
                        if [ -n "$next_entry" ]; then
                            set linux_request="$next_entry"
                            set next_entry=""
                            if save_env -f "$linux_env" next_entry; then
                                set next_entry=unverified
                                if load_env -f "$linux_env" next_entry; then
                                    if [ -z "$next_entry" ]; then
                                        if regexp --set=1:linux_instance --set=2:linux_slot --set=3:linux_mode '^cloudos-linux-([0-9a-f]{32})-(v0|v1)-(restore|persist)$' "$linux_request"; then
                                            if [ "$linux_instance" != "00000000000000000000000000000000" ]; then
                                                if linux /cloudos-linux/${linux_instance}/${linux_slot}/kernel boot=cloudos root=cloudos cloudos.host=%[2]s cloudos.instance=$linux_instance cloudos.slot=$linux_slot cloudos.mode=$linux_mode ro; then
                                                    if initrd /cloudos-linux/${linux_instance}/${linux_slot}/initrd; then
                                                        boot
                                                    fi
                                                fi
                                            fi
                                        fi
                                    fi
                                fi
                            fi
                        fi
                    fi
                    if [ -z "$defaultboot_skip" ]; then
                        if [ -f "$defaultboot_conf" ]; then
                            if [ -f "$defaultboot_efi" ]; then
                                chainloader "$defaultboot_efi"
                                boot
                            fi
                        fi
                    fi
                    if linux /boot/vmlinuz-%[3]s root=PARTUUID=%[2]s ro; then
                        if initrd /boot/initrd.img-%[3]s; then
                            boot
                        fi
                    fi
                fi
            fi
        fi
    fi
fi
echo 'CloudOS: registered GPT root or boot files could not be verified'
halt
`, strings.ToLower(identity.ESPPARTUUID), strings.ToLower(identity.CloudPARTUUID), boot.version), nil
}
