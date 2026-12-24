package disklayout

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

func standalonePartitionInventory(devices []blockDevice, identity Identity) []blockDevice {
	devices = slices.Clone(devices)
	for index := range devices {
		disk := &devices[index]
		if disk.Type != "disk" || disk.TableType != "gpt" || !strings.EqualFold(disk.TableGUID, identity.DiskGUID) {
			continue
		}
		disk.Children = slices.Clone(disk.Children)
		for partIndex := range disk.Children {
			part := &disk.Children[partIndex]
			if part.Type == "part" && part.TableType == "gpt" && part.TableGUID == "" {
				part.TableType = ""
			}
		}
	}
	return devices
}

func parseStandaloneRegistration(data []byte) (Identity, error) {
	fields, err := standaloneRegistrationFields(data)
	if err != nil || len(fields) != 4 {
		return Identity{}, errors.New("invalid installed CloudOS registration fields")
	}
	ids, err := standaloneRegistrationFields(fields["identity"])
	if err != nil || len(ids) != 4 {
		return Identity{}, errors.New("invalid installed CloudOS identity fields")
	}
	var config struct {
		Protocol    int      `json:"protocol"`
		Identity    Identity `json:"identity"`
		CloudBoot   *string  `json:"cloud_boot"`
		WindowsBoot *string  `json:"windows_boot"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return Identity{}, fmt.Errorf("invalid installed CloudOS registration: %w", err)
	}
	if config.Protocol != 1 || !validRegistration(nativeMounts, config.Identity) || config.WindowsBoot == nil || *config.WindowsBoot != "" ||
		config.CloudBoot == nil || *config.CloudBoot != "" && !installBootNumber.MatchString(*config.CloudBoot) {
		return Identity{}, errors.New("standalone import requires the installer registration with no Windows boot entry")
	}
	return config.Identity, nil
}

func standaloneRegistrationFields(data []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	invalid := errors.New("expected a JSON object with unique non-null fields")
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return nil, invalid
	}
	fields := make(map[string]json.RawMessage, 4)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		key = strings.ToLower(key)
		var value json.RawMessage
		if err != nil || !ok || fields[key] != nil || decoder.Decode(&value) != nil || bytes.Equal(value, []byte("null")) || len(fields) == 4 {
			return nil, invalid
		}
		fields[key] = value
	}
	if close, err := decoder.Token(); err != nil || close != json.Delim('}') {
		return nil, invalid
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, invalid
	}
	return fields, nil
}

func cacheMountState(err error, readOnly bool) error {
	if readOnly {
		if err == nil {
			return errors.New("WINCACHE is writable; no journal repair is needed")
		}
		if errors.Is(err, ErrCacheReadOnly) {
			return nil
		}
	}
	return err
}

func verifyStandaloneMounts(table []mountEntry, disk blockDevice, probe installedInspector, rootID uint64) (mountEntry, error) {
	root, err := exactMount(table, nativeMounts.Cloud, disk.Children[2].Number)
	if err != nil || root.ID == 0 || root.ID != rootID || root.Filesystem != "ext4" ||
		!safeWritableOptions(root.VFSOptions) || !safeWritableOptions(root.FSOptions) {
		return mountEntry{}, errors.Join(errors.New("standalone import requires the running registered P3 root"), err)
	}
	for _, mount := range table {
		if mount.Target != "/" && mountOverlaps(mount.Target, "/var/lib") {
			return mountEntry{}, fmt.Errorf("mount %q overlaps the P3 catalog directory", mount.Target)
		}
	}
	cache, err := installedCapacityCacheMount(table, nativeMounts.Cache, disk.Children[3].Number, probe.sourceDevice)
	if err != nil || cache.ID == 0 {
		return mountEntry{}, errors.Join(errors.New("registered P4 must be mounted at /mnt/cloudos-wincache; refusing to use the P3 directory"), err)
	}
	options := strings.Split(cache.VFSOptions, ",")
	if !slices.Contains(options, "nosuid") || !slices.Contains(options, "nodev") {
		return mountEntry{}, errors.New("registered P4 must be mounted with nosuid and nodev")
	}
	if err := verifyInstalledMounts(table, disk, nativeMounts, probe); err != nil {
		if errors.Is(err, ErrCacheReadOnly) {
			return cache, err
		}
		return mountEntry{}, err
	}
	return cache, nil
}
