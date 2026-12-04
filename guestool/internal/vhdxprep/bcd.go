package vhdxprep

import (
	"errors"
	"fmt"
	"strings"
)

type bcdFields map[string][]string

func (fields bcdFields) single(name string) string {
	if len(fields[name]) != 1 {
		return ""
	}
	return fields[name][0]
}

func parseObjectGUID(text string) string {
	if len(text) == 38 && text[0] == '{' && text[37] == '}' && validGUID(text[1:37]) {
		return strings.ToLower(text[1:37])
	}
	return ""
}

func parseBCD(listing string) (map[string]bcdFields, error) {
	objects := make(map[string]bcdFields)
	var object bcdFields
	var field string
	for _, line := range strings.Split(listing, "\n") {
		text := strings.TrimSpace(line)
		if text == "" {
			object, field = nil, ""
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if object == nil || field == "" || parseObjectGUID(text) == "" {
				return nil, errors.New("unrecognized BCD continuation")
			}
			object[field] = append(object[field], text)
			continue
		}
		column := strings.IndexAny(text, " \t")
		if column == -1 && object != nil {
			return nil, fmt.Errorf("unrecognized BCD field %q", text)
		}
		if column == -1 {
			continue
		}
		key, value := strings.ToLower(text[:column]), strings.TrimSpace(text[column:])
		if key == "identifier" {
			id := parseObjectGUID(value)
			if id == "" || objects[id] != nil || object != nil {
				return nil, errors.New("BCD object has an ambiguous or non-GUID identifier")
			}
			object = make(bcdFields)
			objects[id] = object
		}
		if object != nil {
			if _, exists := object[key]; exists {
				return nil, fmt.Errorf("duplicate BCD field %q", key)
			}
			field = key
			object[key] = []string{value}
		}
	}
	return objects, nil
}

func (volume volumeName) matches(host string) bool {
	for _, name := range []string{volume.drive, volume.device, strings.TrimSuffix(volume.guidRoot, `\`)} {
		if name != "" && strings.EqualFold(host, name) {
			return true
		}
	}
	return false
}

func partitionMatches(value string, volume volumeName) bool {
	return len(value) > len("partition=") && strings.EqualFold(value[:len("partition=")], "partition=") && volume.matches(value[len("partition="):])
}

func vhdMatches(value string, cache volumeName) bool {
	if !strings.HasPrefix(strings.ToLower(value), "vhd=[") {
		return false
	}
	host, path, ok := strings.Cut(value[len("vhd=["):], "]")
	return ok && cache.matches(host) && strings.EqualFold(path, ActivePath)
}

func isImplicitBootDevice(listing string) bool {
	objects, err := parseBCD(listing)
	return err == nil && strings.EqualFold(objects[bootmgrID].single("device"), "boot")
}

func verifyBCD(listing string, volumes bootVolumes, requireVHD, allowImplicitESP bool) (string, error) {
	objects, err := parseBCD(listing)
	if err != nil {
		return "", err
	}
	for _, object := range objects {
		for _, key := range []string{"testsigning", "nointegritychecks", "flightsigning", "bootdebug", "debug", "loadoptions"} {
			if value, found := object[key]; found && (len(value) != 1 || !strings.EqualFold(value[0], "no")) {
				return "", fmt.Errorf("unsupported BCD override %s; signing and debugging settings are not changed", key)
			}
		}
	}
	manager := objects[bootmgrID]
	device := manager.single("device")
	if !(partitionMatches(device, volumes.esp) || (allowImplicitESP && strings.EqualFold(device, "boot"))) ||
		!strings.EqualFold(manager.single("path"), bootmgrPath) {
		return "", errors.New("Windows Boot Manager does not point to the target Microsoft EFI application")
	}
	loaderID := parseObjectGUID(manager.single("default"))
	if loaderID == "" || loaderID == bootmgrID || parseObjectGUID(manager.single("displayorder")) != loaderID {
		return "", errors.New("Windows Boot Manager must have a single displayed loader and select it by default")
	}
	for _, key := range []string{"bootsequence", "startupsequence", "customactions", "bootems"} {
		if _, found := manager[key]; found && (key != "bootems" || !strings.EqualFold(manager.single(key), "no")) {
			return "", fmt.Errorf("unexpected boot selection override: %s", key)
		}
	}
	loader := objects[loaderID]
	if !strings.EqualFold(loader.single("path"), `\Windows\System32\winload.efi`) || !strings.EqualFold(loader.single("systemroot"), `\Windows`) {
		return "", errors.New("the default is not the expected Windows UEFI loader")
	}
	loaderDevice, osDevice := loader.single("device"), loader.single("osdevice")
	if vhdMatches(loaderDevice, volumes.cache) && vhdMatches(osDevice, volumes.cache) {
		return loaderID, nil
	}
	if !requireVHD && (partitionMatches(loaderDevice, volumes.windows) || vhdMatches(loaderDevice, volumes.cache)) &&
		(partitionMatches(osDevice, volumes.windows) || vhdMatches(osDevice, volumes.cache)) {
		return loaderID, nil
	}
	return "", errors.New("default device and osdevice do not both identify the required target")
}
