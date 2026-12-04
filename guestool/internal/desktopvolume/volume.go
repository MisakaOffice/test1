package desktopvolume

import (
	"errors"
	"regexp"
	"strings"
)

type Profile struct {
	SystemID       string `json:"systemId"`
	MachineUUID    string `json:"machineUuid"`
	DiskGUID       string `json:"diskGuid"`
	ESPPartUUID    string `json:"espPartuuid"`
	OSPartUUID     string `json:"osPartuuid"`
	RepositoryUUID string `json:"repositoryUuid"`
	CloudBoot      string `json:"cloudBoot"`
	WindowsBoot    string `json:"windowsBoot"`
}

type Volume struct{ Profile Profile }

var (
	identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
	uuidFormat = regexp.MustCompile(`(?i)^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	bootNumber = regexp.MustCompile(`(?i)^[0-9a-f]{4}$`)
)

func (profile Profile) validate() error {
	if !identifier.MatchString(profile.SystemID) || !bootNumber.MatchString(profile.CloudBoot) ||
		!bootNumber.MatchString(profile.WindowsBoot) || strings.EqualFold(profile.CloudBoot, profile.WindowsBoot) {
		return errors.New("desktopvolume: invalid registered system ID or Boot#### numbers")
	}
	seen := map[string]bool{"00000000-0000-0000-0000-000000000000": true, "ffffffff-ffff-ffff-ffff-ffffffffffff": true}
	for _, value := range []string{profile.MachineUUID, profile.DiskGUID, profile.ESPPartUUID, profile.OSPartUUID, profile.RepositoryUUID} {
		key := strings.ToLower(value)
		if !uuidFormat.MatchString(value) || seen[key] {
			return errors.New("desktopvolume: enrollment requires distinct nonzero UUIDs")
		}
		seen[key] = true
	}
	return nil
}
