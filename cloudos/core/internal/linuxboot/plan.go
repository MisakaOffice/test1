package linuxboot

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
)

var (
	instanceID = regexp.MustCompile(`^[0-9a-f]{32}$`)
	uuid       = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// Manifest lists pool-root-relative absolute names, not host filesystem paths.
// HostPARTUUID is the expected pool partition from the instance registration.
type Manifest struct {
	InstanceID   string
	HostPARTUUID string
	Files        []string
}

// Pool must come from a trusted probe of the registered pool, not the manifest.
type Pool struct {
	PartitionTable string
	PARTUUID       string
	Filesystem     string
	FSUUID         string
}

type Entry struct {
	ID       string
	Fragment string
}

func validUUID(value string) bool {
	return uuid.MatchString(value) && value != "00000000-0000-0000-0000-000000000000"
}

func validInstanceID(value string) bool {
	return instanceID.MatchString(value) && value != "00000000000000000000000000000000"
}

func slotDir(instance, slot string) string {
	return "/cloudos-linux/" + instance + "/" + slot + "/"
}

// Validate checks identities and the complete declared inventory, not file contents.
// The caller is responsible for verifying the underlying files on the bound pool.
func Validate(manifest Manifest, pool Pool) error {
	if !validInstanceID(manifest.InstanceID) {
		return errors.New("instance ID must be 32 lowercase hexadecimal digits and not all zero")
	}
	if pool.PartitionTable != "gpt" || pool.Filesystem != "ext4" {
		return errors.New("Linux instance requires an ext4 pool on GPT")
	}
	if !validUUID(pool.PARTUUID) || manifest.HostPARTUUID != pool.PARTUUID {
		return errors.New("pool PARTUUID does not match a canonical registered PARTUUID")
	}
	if !validUUID(pool.FSUUID) || pool.FSUUID == pool.PARTUUID {
		return errors.New("pool requires a distinct canonical ext4 filesystem UUID")
	}
	slots := []string{"v0"}
	switch len(manifest.Files) {
	case 3:
	case 6:
		slots = append(slots, "v1")
	default:
		return errors.New("inventory requires exactly one or two complete slots")
	}
	for _, slot := range slots {
		dir := slotDir(manifest.InstanceID, slot)
		for _, name := range []string{"kernel", "initrd", "root.ext4"} {
			if !slices.Contains(manifest.Files, dir+name) {
				return fmt.Errorf("inventory missing %s%s", dir, name)
			}
		}
	}
	return nil
}

// MenuEntry returns one optional GRUB stanza without installing or selecting it.
// Its ID can be used with grub-reboot only on a GRUB setup configured to honor
// next_entry and able to clear it in its own writable environment block.
func MenuEntry(manifest Manifest, pool Pool, slot, mode string) (Entry, error) {
	if err := Validate(manifest, pool); err != nil {
		return Entry{}, err
	}
	if slot != "v0" && slot != "v1" {
		return Entry{}, errors.New("slot must be v0 or v1")
	}
	dir := slotDir(manifest.InstanceID, slot)
	if !slices.Contains(manifest.Files, dir+"kernel") {
		return Entry{}, errors.New("requested slot is not in the inventory")
	}
	if mode != "restore" && mode != "persist" {
		return Entry{}, errors.New("mode must be restore or persist")
	}
	id := "cloudos-linux-" + manifest.InstanceID + "-" + slot + "-" + mode
	fragment := fmt.Sprintf(`menuentry 'CloudOS Linux %[1]s %[2]s %[3]s' --id %[4]s {
  if search --no-floppy --fs-uuid --set=root %[5]s; then
    linux %[6]skernel boot=cloudos root=cloudos cloudos.host=%[7]s cloudos.instance=%[1]s cloudos.slot=%[2]s cloudos.mode=%[3]s console=ttyS0,115200 console=tty0 ro
    initrd %[6]sinitrd
  fi
}
`, manifest.InstanceID, slot, mode, id, pool.FSUUID, dir, pool.PARTUUID)
	return Entry{ID: id, Fragment: fragment}, nil
}
