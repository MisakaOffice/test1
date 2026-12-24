package linuxroot

import (
	"encoding/json"
	"errors"
	"path"
	"strings"
)

const shutdownBase = "/run/cloudos-root"

func usbTransport(device string, subsystem func(string) string) bool {
	for dir := device; strings.HasPrefix(dir, "/sys/devices/"); dir = path.Dir(dir) {
		if subsystem(dir) == "/sys/bus/usb" {
			return true
		}
	}
	return false
}

func shutdownSelection(cmdline string) (selection, error) {
	for _, key := range []string{"root=", "boot="} {
		count := 0
		for _, word := range strings.Fields(cmdline) {
			if strings.HasPrefix(word, key) {
				if word != key+"cloudos" {
					return selection{}, errors.New("not CloudOS root")
				}
				count++
			}
		}
		if count != 1 {
			return selection{}, errors.New("missing or duplicated root selection")
		}
	}
	return parseSelection(cmdline)
}

func matchOverlayUpper(upper, options string) bool {
	expected := map[string]string{"lowerdir": shutdownBase + "/lower", "upperdir": upper + "/upper", "workdir": upper + "/work"}
	for _, option := range strings.Split(options, ",") {
		key, value, _ := strings.Cut(option, "=")
		switch key {
		case "lowerdir", "upperdir", "workdir":
			if expected[key] != value || value == "" {
				return false
			}
			delete(expected, key)
		}
	}
	return len(expected) == 0
}

func shutdownOverlay(choice selection, options string) bool {
	if choice.mode == "restore" {
		return matchOverlayUpper(shutdownBase+"/ram", options)
	}
	persistUpper := path.Join(shutdownBase, "repo/cloudos-linux", choice.instance, "persistent", choice.slot)
	draftUpper := path.Join(shutdownBase, "repo/cloudos-linux", choice.instance, "draft")
	loopUpper := path.Join(shutdownBase, "uppermnt")
	return matchOverlayUpper(persistUpper, options) || matchOverlayUpper(draftUpper, options) || matchOverlayUpper(loopUpper, options)
}

func parseInstanceDataDisk(receiptJSON []byte, expectedInstance, expectedHost string) (string, error) {
	dataDiskID, _, err := parseInstanceReceiptStorage(receiptJSON, expectedInstance, expectedHost)
	return dataDiskID, err
}

func parseInstanceReceiptStorage(receiptJSON []byte, expectedInstance, expectedHost string) (dataDiskID, cachePartUUID string, err error) {
	var doc struct {
		InstanceID string `json:"instanceId"`
		Part       string `json:"poolPartuuid"`
		CachePart  string `json:"cachePartuuid"`
		DataDiskID string `json:"dataDiskId"`
	}
	if err := json.Unmarshal(receiptJSON, &doc); err != nil {
		return "", "", err
	}
	if doc.InstanceID != expectedInstance || !strings.EqualFold(doc.Part, expectedHost) {
		return "", "", errors.New("instance receipt identity mismatch")
	}
	if doc.DataDiskID != "" {
		if !instanceID.MatchString(doc.DataDiskID) || strings.Trim(doc.DataDiskID, "0") == "" {
			return "", "", errors.New("invalid bound personal data disk ID")
		}
	}
	if doc.CachePart != "" {
		cp := strings.ToLower(doc.CachePart)
		if !guid.MatchString(cp) || strings.Trim(cp, "0-") == "" || strings.EqualFold(cp, expectedHost) {
			return "", "", errors.New("invalid WINCACHE partition UUID in instance receipt")
		}
		cachePartUUID = cp
	}
	return doc.DataDiskID, cachePartUUID, nil
}
