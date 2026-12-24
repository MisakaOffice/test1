package linuximage

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"path"
	"strings"
)

const desktopHook = `mount_top() { :; }
mount_premount() { :; }
mount_bottom() { :; }
mountroot() {
    for module in loop ext4 overlay; do
        modprobe -q "$module" || { echo "CLOUDOS_ROOT_REFUSED: module $module" >/dev/console; panic 'CloudOS modules missing'; exit 1; }
    done
    for modfile in /cloudos-ntfs3.ko /cloudos-ntfs3.ko.zst /cloudos-ntfs3.ko.xz /cloudos-ntfs3.ko.gz; do
        if [ -f "$modfile" ]; then
            insmod "$modfile" 2>/dev/null && break
        fi
    done
    grep -qs '[[:space:]]ntfs3$' /proc/filesystems || modprobe -q ntfs3 2>/dev/null || true
    udevadm settle --timeout=15 || { echo 'CLOUDOS_ROOT_REFUSED: udev' >/dev/console; panic 'CloudOS device enumeration failed'; exit 1; }
    if [ -c /dev/ttyS0 ]; then
        /cloudos-root 2>/dev/ttyS0 || { panic 'CloudOS instance unavailable'; exit 1; }
    else
        /cloudos-root || { panic 'CloudOS instance unavailable'; exit 1; }
    fi
    /cloudos-linux-shutdown prepare || { panic 'CloudOS shutdown environment unavailable'; exit 1; }
}
`

type ExtraInitrdFile struct {
	Name string
	Mode uint32
	Data []byte
}

func WriteDesktopInitrd(output io.Writer, original io.Reader, helper, shutdown []byte) error {
	return WriteDesktopInitrdWithExtras(output, original, helper, shutdown, nil)
}

func WriteDesktopInitrdWithExtras(output io.Writer, original io.Reader, helper, shutdown []byte, extras []ExtraInitrdFile) error {
	suffix, err := desktopSuffix(helper, shutdown, extras)
	if err != nil {
		return err
	}
	return writeDesktopSuffix(output, original, suffix)
}

func desktopSuffix(helper, shutdown []byte, extras []ExtraInitrdFile) ([]byte, error) {
	if len(helper) == 0 || len(helper) > 32<<20 || len(shutdown) == 0 || len(shutdown) > 32<<20 {
		return nil, errors.New("missing or oversized CloudOS native helper")
	}
	for _, ex := range extras {
		if ex.Name == "" || strings.Contains(ex.Name, "/") || path.Clean(ex.Name) != ex.Name || len(ex.Data) == 0 || len(ex.Data) > 16<<20 {
			return nil, errors.New("invalid extra initrd module payload")
		}
	}
	var suffix bytes.Buffer
	compressed := gzip.NewWriter(&suffix)
	archive := newArchive(compressed)
	if err := archive.add("cloudos-root", 0100755, helper); err != nil {
		return nil, err
	}
	if err := archive.add("cloudos-linux-shutdown", 0100755, shutdown); err != nil {
		return nil, err
	}
	for _, ex := range extras {
		mode := ex.Mode
		if mode == 0 {
			mode = 0100644
		}
		if err := archive.add(ex.Name, mode, ex.Data); err != nil {
			return nil, err
		}
	}
	if err := archive.add("scripts/cloudos", 0100644, []byte(desktopHook)); err != nil {
		return nil, err
	}
	if err := errors.Join(archive.close(), compressed.Close()); err != nil {
		return nil, err
	}
	return suffix.Bytes(), nil
}

func matchesDesktopSuffix(source io.ReaderAt, count int64, suffix []byte) (bool, error) {
	start := count - int64(len(suffix))
	if start <= 0 || start%4 != 0 || len(suffix) == 0 {
		return false, nil
	}
	base, _, err := desktopBase(source, count)
	if err != nil || base != start {
		return false, err
	}
	var chunk [64 << 10]byte
	for len(suffix) > 0 {
		part := chunk[:min(len(suffix), len(chunk))]
		if _, err := source.ReadAt(part, start); err != nil {
			return false, err
		}
		if !bytes.Equal(part, suffix[:len(part)]) {
			return false, nil
		}
		suffix = suffix[len(part):]
		start += int64(len(part))
	}
	return true, nil
}

func writeDesktopSuffix(output io.Writer, original io.Reader, suffix []byte) error {
	if source, ok := original.(interface {
		io.ReaderAt
		io.Seeker
	}); ok {
		start, err := source.Seek(0, io.SeekCurrent)
		if err != nil {
			return err
		}
		end, err := source.Seek(0, io.SeekEnd)
		if err != nil {
			return err
		}
		section := io.NewSectionReader(source, start, end-start)
		base, _, err := desktopBase(section, section.Size())
		if err != nil {
			return err
		}
		return writeInitrdParts(output, section, base, suffix)
	}
	data, err := io.ReadAll(io.LimitReader(original, maxInitrdBytes+1))
	if err != nil {
		return err
	}
	return writeDesktopSuffix(output, bytes.NewReader(data), suffix)
}
