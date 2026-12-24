package linuxroot

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"clouddesktop/cloudos/core/internal/cachelayout"
)

var guid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var instanceID = regexp.MustCompile(`^[0-9a-f]{32}$`)

type selection struct{ host, instance, slot, mode string }

func (choice selection) directory() string {
	return path.Join("cloudos-linux", choice.instance, choice.slot)
}

func (choice selection) cacheImage() string {
	return path.Join(cachelayout.Systems, cachelayout.LinuxDir(choice.instance), choice.slot, "root.ext4")
}

func (choice selection) cacheLayer(draft bool) string {
	dir := path.Join(cachelayout.Systems, cachelayout.LinuxDir(choice.instance))
	if draft {
		return path.Join(dir, "draft.ext4")
	}
	return path.Join(dir, "persistent", choice.slot+".ext4")
}

func (choice selection) storageReceipt(dir string) (string, string, error) {
	name := filepath.Join(dir, "instance.json")
	info, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 128<<10 {
		return "", "", errors.New("unsafe Linux storage receipt")
	}
	file, err := os.Open(name)
	if err != nil {
		return "", "", err
	}
	defer file.Close()
	if current, err := file.Stat(); err != nil || !os.SameFile(info, current) {
		return "", "", errors.New("Linux storage receipt changed")
	}
	data, err := io.ReadAll(io.LimitReader(file, info.Size()+1))
	if err != nil || int64(len(data)) != info.Size() {
		return "", "", errors.New("cannot read Linux storage receipt")
	}
	return parseInstanceReceiptStorage(data, choice.instance, choice.host)
}

func parseSelection(cmdline string) (selection, error) {
	var choice selection
	fields := map[string]*string{"cloudos.host": &choice.host, "cloudos.instance": &choice.instance, "cloudos.slot": &choice.slot, "cloudos.mode": &choice.mode}
	for _, arg := range strings.Fields(cmdline) {
		if !strings.HasPrefix(arg, "cloudos.") {
			continue
		}
		key, value, ok := strings.Cut(arg, "=")
		out := fields[key]
		if !ok || out == nil || value == "" {
			return selection{}, fmt.Errorf("invalid or repeated argument %q", key)
		}
		*out = value
		delete(fields, key)
	}
	if len(fields) != 0 || !guid.MatchString(choice.host) || strings.Trim(choice.host, "0-") == "" || !instanceID.MatchString(choice.instance) || strings.Trim(choice.instance, "0") == "" || choice.slot != "v0" && choice.slot != "v1" || choice.mode != "restore" && choice.mode != "persist" {
		return selection{}, errors.New("invalid CloudOS instance, partition, slot or mode")
	}
	return choice, nil
}
