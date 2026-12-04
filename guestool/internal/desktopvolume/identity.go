package desktopvolume

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	espType       = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"
	basicDataType = "ebd0a0a2-b9e5-4433-87c0-68b6b72699c7"
	repoPath      = "/tci/systems"
)

var deviceNumber = regexp.MustCompile(`^[0-9]+:[0-9]+$`)

type blockDevice struct {
	Name      string `json:"name"`
	Kind      string `json:"type"`
	Number    string `json:"maj:min"`
	Table     string `json:"pttype"`
	TableUUID string `json:"ptuuid"`
	PartType  string `json:"parttype"`
	PartUUID  string `json:"partuuid"`
	FS        string `json:"fstype"`
	UUID      string `json:"uuid"`
}

type bindings struct{ disk, esp, system, repo blockDevice }

func matchDevices(profile Profile, devices []blockDevice) (bindings, error) {
	var match bindings
	for _, device := range devices {
		for _, expected := range []struct {
			actual, uuid string
			out          *blockDevice
		}{
			{device.TableUUID, profile.DiskGUID, &match.disk}, {device.PartUUID, profile.ESPPartUUID, &match.esp},
			{device.PartUUID, profile.OSPartUUID, &match.system}, {device.UUID, profile.RepositoryUUID, &match.repo},
		} {
			if expected.out == &match.disk && device.Kind == "part" {
				continue
			}
			if !strings.EqualFold(expected.actual, expected.uuid) {
				continue
			}
			if expected.out.Number != "" || !deviceNumber.MatchString(device.Number) {
				return bindings{}, fmt.Errorf("ambiguous device identity %s", expected.uuid)
			}
			*expected.out = device
		}
	}
	if match.disk.Kind != "disk" || match.disk.Table != "gpt" || match.esp.Kind != "part" ||
		!strings.EqualFold(match.esp.PartType, espType) || match.esp.FS != "vfat" || match.system.Kind != "part" ||
		!strings.EqualFold(match.system.PartType, basicDataType) || (match.repo.Kind != "part" && match.repo.Kind != "disk") || match.repo.FS != "ext4" {
		return bindings{}, errors.New("registered GPT disk, ESP, Windows partition and ext4 repository are required")
	}
	seen := make(map[string]bool)
	for _, device := range []blockDevice{match.disk, match.esp, match.system, match.repo} {
		if seen[device.Number] {
			return bindings{}, errors.New("registered devices overlap")
		}
		seen[device.Number] = true
	}
	return match, nil
}

type mountEntry struct{ id, number, root, target, options, fs, source string }

func mountEntries(text string) ([]mountEntry, error) {
	var mounts []mountEntry
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		left, right, ok := strings.Cut(line, " - ")
		fields, filesystem := strings.Fields(left), strings.Fields(right)
		if !ok || len(fields) < 6 || len(filesystem) != 3 || !deviceNumber.MatchString(fields[2]) {
			return nil, errors.New("cannot parse Linux mount inventory")
		}
		mounts = append(mounts, mountEntry{fields[0], fields[2], fields[3], fields[4], fields[5], filesystem[0], filesystem[1]})
	}
	return mounts, nil
}

func verifyOffline(mountInfo, swapInfo string, forbidden map[string]bool, holder bool, statNumber func(string) (string, error)) error {
	if holder {
		return errors.New("C: or its parent disk has active holders")
	}
	mounts, err := mountEntries(mountInfo)
	if err != nil {
		return err
	}
	for _, mount := range mounts {
		if forbidden[mount.number] {
			return errors.New("C: or its parent disk is mounted")
		}
		if mount.fs == "fuseblk" || strings.HasPrefix(mount.source, "/dev/") && (strings.HasPrefix(mount.fs, "fuse") || strings.HasPrefix(mount.number, "0:")) {
			if !strings.HasPrefix(mount.source, "/dev/") {
				return errors.New("FUSE block mount has no identifiable source device")
			}
			number, err := statNumber(kernelPath(mount.source))
			if err != nil || forbidden[number] {
				return errors.New("mounted FUSE device is not provably separate from C:")
			}
		}
	}
	lines := strings.Split(strings.TrimSuffix(swapInfo, "\n"), "\n")
	if strings.Join(strings.Fields(lines[0]), " ") != "Filename Type Size Used Priority" {
		return errors.New("cannot parse Linux swap inventory")
	}
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) != 5 {
			return errors.New("cannot parse active swap entry")
		}
		number, err := statNumber(kernelPath(fields[0]))
		if err != nil || forbidden[number] {
			return errors.New("active swap is not provably separate from C:")
		}
	}
	return nil
}

func kernelPath(path string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(path)
}
