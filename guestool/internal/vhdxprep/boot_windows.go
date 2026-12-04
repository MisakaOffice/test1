package vhdxprep

import (
	"bytes"
	"context"
	"debug/pe"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const (
	fallbackEFI = `\EFI\Boot\bootx64.efi`
	sourceEFI   = `\Windows\Boot\EFI\bootmgfw.efi`
	maxBootFile = 64 << 20
)

type outputBuffer struct{ contents bytes.Buffer }

func (buffer *outputBuffer) Write(data []byte) (int, error) {
	if buffer.contents.Len()+len(data) > 1<<20 {
		return 0, errors.New("Microsoft tool output exceeded size limit")
	}
	return buffer.contents.Write(data)
}

func decodeOutput(output []byte) (string, error) {
	if len(output) >= 2 && (le.Uint16(output) == 0xfeff || (output[0] != 0 && output[1] == 0)) {
		if le.Uint16(output) == 0xfeff {
			output = output[2:]
		}
		if len(output)%2 != 0 {
			return "", errors.New("malformed UTF-16 Microsoft tool output")
		}
		units := make([]uint16, len(output)/2)
		for index := range units {
			units[index] = le.Uint16(output[2*index:])
			if units[index] == 0 {
				return "", errors.New("embedded NUL in Microsoft tool output")
			}
		}
		return syscall.UTF16ToString(units), nil
	}
	if bytes.IndexByte(output, 0) != -1 {
		return "", errors.New("unrecognized Microsoft tool output encoding")
	}
	return string(output), nil
}

func (target *windowsTarget) systemTool(ctx context.Context, tool string, args ...string) (string, error) {
	switch tool {
	case "bcdboot.exe", "bcdedit.exe", "manage-bde.exe":
	default:
		return "", errors.New("unapproved System32 executable")
	}
	path := target.system + `\` + tool
	for _, name := range []string{target.system[:len(target.system)-len(`\System32`)], target.system, path} {
		flags, err := syscall.GetFileAttributes(utf16Ptr(name))
		if err != nil || flags&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 || (flags&syscall.FILE_ATTRIBUTE_DIRECTORY == 0) != (path == name) {
			return "", fmt.Errorf("missing or redirected WinPE %s; use trusted ADK WinPE System32: %v", name, err)
		}
	}
	handle, err := openHandle(path, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, syscall.OPEN_EXISTING, syscall.FILE_FLAG_OPEN_REPARSE_POINT)
	if err != nil {
		return "", err
	}
	defer syscall.CloseHandle(handle)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, path, args...)
	command.Dir = target.system
	windows := target.system[:len(target.system)-len(`\System32`)]
	command.Env = []string{"SystemRoot=" + windows, "windir=" + windows, "SystemDrive=" + windows[:2], "PATH=" + target.system,
		"TEMP=" + windows + `\Temp`, "TMP=" + windows + `\Temp`}
	var output outputBuffer
	command.Stdout, command.Stderr = &output, &output
	runErr := command.Run()
	text, decodeErr := decodeOutput(output.contents.Bytes())
	if err := errors.Join(runErr, decodeErr, ctx.Err()); err != nil {
		if len(text) > 2048 {
			text = text[:2048]
		}
		return "", fmt.Errorf("WinPE %s: %w: %s", tool, err, strings.TrimSpace(text))
	}
	return text, nil
}

func (target *windowsTarget) verifyUnencrypted(ctx context.Context) error {
	status, err := target.systemTool(ctx, "manage-bde.exe", "-status", target.cache.drive)
	if err != nil {
		return fmt.Errorf("cannot confirm unencrypted WINCACHE (English WinPE-WMI and WinPE-SecureStartup required): %w", err)
	}
	found := false
	for _, line := range strings.Split(status, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok && key == "Conversion Status" {
			if found || strings.TrimSpace(value) != "Fully Decrypted" {
				return errors.New("WINCACHE must be fully decrypted")
			}
			found = true
		}
	}
	if !found {
		return errors.New("cannot prove WINCACHE is fully decrypted (English manage-bde status required)")
	}
	return nil
}

func (target *windowsTarget) beginApply() error {
	if err := target.recheck(); err != nil {
		return err
	}
	const deleteAccess, deleteOnClose = 0x10000, 0x04000000
	lock, err := openHandle(volumePath(target.cache.volumeName, `\CloudOS\Control\.vhdxprep.lock`),
		deleteAccess|syscall.GENERIC_WRITE, 0, syscall.CREATE_NEW, deleteOnClose|syscall.FILE_FLAG_OPEN_REPARSE_POINT)
	if err != nil {
		return fmt.Errorf("acquire exclusive WinPE preparation lock: %w", err)
	}
	target.lock = lock
	var receipt, description string
	switch target.config.Operation {
	case Register:
		receipt, description = ReceiptPath, "boot receipt"
	case ApproveOffline:
		receipt, description = OfflineReceiptPath, "offline receipt"
	}
	if receipt != "" {
		absent, err := expectAbsent(target.cache.volumeName, receipt)
		if err != nil {
			return err
		}
		if !absent {
			return fmt.Errorf("%s already exists; refusing to overwrite evidence", description)
		}
	}
	return nil
}

func (target *windowsTarget) hasBCD() (bool, error) {
	absent, err := expectAbsent(target.esp.volumeName, bcdPath)
	if err != nil {
		return false, err
	}
	if !absent {
		store, err := checkedTree(target.esp.volumeName, bcdPath, false, true, fileReadAttrs, fileShare, nil)
		if err != nil {
			return false, err
		}
		store.close()
		_, err = target.bootManagerHash()
		return true, err
	}
	for _, relative := range []string{`\EFI\Microsoft`, fallbackEFI} {
		absent, err := expectAbsent(target.esp.volumeName, relative)
		if err != nil {
			return false, err
		}
		if !absent {
			if relative == fallbackEFI {
				digest, err := target.hashFile(target.esp.volumeName, relative, true, false)
				if err == nil {
					return false, fmt.Errorf("refusing fresh BCDBoot: existing fallback %s (SHA-256 %s) must not be overwritten; use a separately staged Microsoft store", relative, digest)
				}
			}
			return false, fmt.Errorf("refusing fresh BCDBoot: %s already exists and will not be overwritten", relative)
		}
	}
	for _, relative := range []string{`\EFI`, `\EFI\Boot`} {
		entry, err := checkedTree(target.esp.volumeName, relative, true, false, fileReadAttrs, fileShare, nil)
		if err == nil {
			target.pin(entry)
		} else if !missing(err) {
			return false, err
		}
	}
	return false, target.checkBootSources()
}

func verifyX64EFI(volume volumeName, relative string, allowed uint16) error {
	entry, err := checkedTree(volume, relative, false, false, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(entry.handle), entry.path)
	defer file.Close()
	if entry.fileSize() > maxBootFile {
		return fmt.Errorf("%s is too large for a boot image", relative)
	}
	image, err := pe.NewFile(file)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", relative, err)
	}
	header, ok := image.OptionalHeader.(*pe.OptionalHeader64)
	if image.Machine != pe.IMAGE_FILE_MACHINE_AMD64 || !ok || header.Subsystem != allowed {
		return fmt.Errorf("%s is not the expected x64 boot application", relative)
	}
	return nil
}

func (target *windowsTarget) checkBootSources() error {
	volume := target.windows.volumeName
	template, err := checkedTree(volume, `\Windows\System32\Config\BCD-Template`, false, false, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil)
	if err != nil {
		return err
	}
	template.close()
	remaining := 4096
	var verifyBootTree func(string, int) error
	verifyBootTree = func(relative string, depth int) error {
		if depth > 12 || remaining == 0 {
			return errors.New("unexpectedly large Windows Boot source tree")
		}
		entry, err := checkedTree(volume, relative, true, false, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil)
		if err != nil {
			return err
		}
		file := os.NewFile(uintptr(entry.handle), entry.path)
		defer file.Close()
		contents, err := file.ReadDir(remaining + 1)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if len(contents) >= remaining {
			return errors.New("unexpectedly large Windows Boot source tree")
		}
		remaining -= len(contents)
		for _, child := range contents {
			name := relative + `\` + child.Name()
			if child.IsDir() {
				if err := verifyBootTree(name, depth+1); err != nil {
					return err
				}
			} else {
				leaf, err := checkedTree(volume, name, false, false, fileReadAttrs, syscall.FILE_SHARE_READ, nil)
				if err != nil {
					return err
				}
				leaf.close()
			}
		}
		return nil
	}
	return verifyBootTree(`\Windows\Boot`, 0)
}

func (target *windowsTarget) installBootFiles(ctx context.Context) error {
	if err := target.recheck(); err != nil {
		return err
	}
	_, err := target.systemTool(ctx, "bcdboot.exe", target.windows.drive+`\Windows`, "/s", target.esp.drive, "/f", "UEFI")
	return errors.Join(err, target.removeNewFallback())
}

func (target *windowsTarget) removeNewFallback() error {
	esp := target.esp.volumeName
	absent, err := expectAbsent(esp, fallbackEFI)
	if err != nil || absent {
		return err
	}
	bootDir, err := checkedTree(esp, `\EFI\Boot`, true, false, fileReadAttrs, fileShare, target.pin)
	if err != nil {
		return err
	}
	target.pin(bootDir)
	source, err := target.hashFile(target.windows.volumeName, sourceEFI, false, false)
	if err != nil {
		return err
	}
	actual, err := target.hashFile(esp, fallbackEFI, true, false)
	if err != nil || actual != source {
		return fmt.Errorf("BCDBoot produced a fallback EFI file that does not match the selected Microsoft boot manager; manual review required: %v", err)
	}
	return os.Remove(volumePath(esp, fallbackEFI))
}

func (target *windowsTarget) offlineBCD(ctx context.Context, args ...string) (string, error) {
	store, err := checkedTree(target.esp.volumeName, bcdPath, false, true, fileReadAttrs, fileShare|syscall.FILE_SHARE_DELETE, target.pin)
	if err != nil {
		return "", err
	}
	store.close()
	if err := target.recheck(); err != nil {
		return "", err
	}
	if len(args) == 3 && args[0] == "/enum" && args[1] == "all" && args[2] == "/v" {
		return target.systemTool(ctx, "bcdedit.exe", "/store", store.path, "/enum", "all", "/v")
	}
	if len(args) != 4 || args[0] != "/set" || parseObjectGUID(args[1]) == "" {
		return "", errors.New("refusing unexpected offline BCD operation")
	}
	if parseObjectGUID(args[1]) == bootmgrID {
		if args[2] != "device" || args[3] != "partition="+target.esp.drive {
			return "", errors.New("refusing unexpected Boot Manager edit")
		}
	} else if (args[2] != "device" && args[2] != "osdevice") || args[3] != "vhd=["+target.cache.drive+"]"+ActivePath {
		return "", errors.New("refusing unexpected offline loader edit")
	}
	return target.systemTool(ctx, "bcdedit.exe", "/store", store.path, args[0], args[1], args[2], args[3])
}

func (target *windowsTarget) hashFile(volume volumeName, relative string, singleLink, pin bool) (string, error) {
	entry, err := checkedTree(volume, relative, false, singleLink, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil)
	if err != nil {
		return "", err
	}
	file := os.NewFile(uintptr(entry.handle), entry.path)
	if entry.fileSize() > maxBootFile {
		file.Close()
		return "", errors.New("unexpectedly large boot file")
	}
	if pin {
		defer func() { target.receiptPins = append(target.receiptPins, file) }()
	} else {
		defer file.Close()
	}
	return streamHash(context.Background(), file, io.Discard, entry.fileSize())
}

func (target *windowsTarget) bcdHash() (string, error) {
	return target.hashFile(target.esp.volumeName, bcdPath, true, false)
}

func (target *windowsTarget) bootManagerHash() (string, error) {
	if err := verifyX64EFI(target.windows.volumeName, sourceEFI, pe.IMAGE_SUBSYSTEM_EFI_APPLICATION); err != nil {
		return "", err
	}
	actual, err := target.hashFile(target.esp.volumeName, bootmgrPath, true, false)
	if err != nil {
		return "", err
	}
	source, err := target.hashFile(target.windows.volumeName, sourceEFI, false, false)
	if err != nil || source != actual {
		return "", fmt.Errorf("target bootmgfw.efi does not match the selected image's Microsoft UEFI boot manager: %v", err)
	}
	return actual, nil
}

func (target *windowsTarget) backupBCD(sum string) error {
	if !sumPattern.MatchString(sum) {
		return errors.New("cannot back up an unverified BCD digest")
	}
	esp := target.esp.volumeName
	entry, err := checkedTree(esp, bcdPath, false, true, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(entry.handle), entry.path)
	defer file.Close()
	if entry.fileSize() > maxBootFile {
		return errors.New("unexpectedly large BCD store")
	}
	var data bytes.Buffer
	digest, err := streamHash(context.Background(), file, &data, entry.fileSize())
	if err != nil || digest != sum {
		return fmt.Errorf("target BCD changed before it could be backed up: %v", err)
	}
	relative := `\CloudOS\Control\bcd-before-` + sum + `.bak`
	cache := target.cache.volumeName
	absent, err := expectAbsent(cache, relative)
	if err != nil {
		return err
	}
	if !absent {
		existing, err := target.hashFile(cache, relative, true, false)
		if err != nil || existing != sum {
			return errors.New("existing target BCD backup is invalid; not overwritten")
		}
		return nil
	}
	return writeNewAtomic(volumePath(cache, relative), data.Bytes())
}

func (target *windowsTarget) publish(ctx context.Context, receipt Receipt) error {
	esp := target.esp.volumeName
	actual, err := target.hashFile(esp, bootmgrPath, true, true)
	if err != nil || actual != receipt.BootmgfwSHA {
		return fmt.Errorf("target bootmgfw.efi changed after readback: %v", err)
	}
	store, err := checkedTree(esp, bcdPath, false, true, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(store.handle), store.path)
	defer file.Close()
	if store.fileSize() > maxBootFile {
		return errors.New("unexpectedly large BCD store")
	}
	if err := target.verifyIsolatedBCD(ctx, file, store.fileSize(), receipt); err != nil {
		return err
	}
	if err := target.recheck(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return writeJSON(volumePath(target.cache.volumeName, ReceiptPath), receipt)
}

func (target *windowsTarget) verifyIsolatedBCD(ctx context.Context, source io.Reader, size uint64, receipt Receipt) error {
	volume := target.cache.volumeName
	const control = `\CloudOS\Control`
	directory, err := os.MkdirTemp(volumePath(volume, control), ".bcd-readback-")
	if err != nil {
		return err
	}
	defer os.Remove(directory)
	relative := control + `\` + directory[strings.LastIndexByte(directory, '\\')+1:]
	pin, err := checkedTree(volume, relative, true, false, fileReadAttrs, fileShare, nil)
	if err != nil {
		return err
	}
	defer pin.close()
	copyPath := directory + `\BCD`
	defer func() {
		entries, _ := os.ReadDir(directory)
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasPrefix(strings.ToUpper(entry.Name()), "BCD") {
				_ = os.Remove(directory + `\` + entry.Name())
			}
		}
	}()
	var contents bytes.Buffer
	sum, err := streamHash(ctx, source, &contents, size)
	if err != nil || sum != receipt.BCDSHA256 {
		return fmt.Errorf("target BCD changed before independent readback: %v", err)
	}
	if err := writeNewAtomic(copyPath, contents.Bytes()); err != nil {
		return err
	}
	listing, err := target.systemTool(ctx, "bcdedit.exe", "/store", copyPath, "/enum", "all", "/v")
	if err != nil {
		return fmt.Errorf("isolated BCD bytes are not readable without transaction logs: %w", err)
	}
	volumes := bootVolumes{target.esp.volumeName, target.cache.volumeName, target.windows.volumeName}
	loader, err := verifyBCD(listing, volumes, true, false)
	if err != nil || "{"+loader+"}" != receipt.LoaderID {
		return fmt.Errorf("isolated BCD bytes do not select the verified loader: %v", err)
	}
	return nil
}

func writeJSON(path string, value any) error {
	contents, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return writeNewAtomic(path, append(contents, '\n'))
}
