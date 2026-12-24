package vhdxprep

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"

	"clouddesktop/cloudos/core/internal/factorynative"
)

var factoryACLPaths = [5]string{`\`, `\CloudOS`, bootDir, bootDir + `\base.vhdx`, bootDir + `\blank.vhdx`}

var factoryACLApplyOrder = [5]int{2, 1, 0, 4, 3}

type FactoryACLResult struct {
	MachineUUID  string              `json:"machine_uuid"`
	Volume       string              `json:"volume"`
	BackupVolume string              `json:"backup_volume"`
	Backup       string              `json:"backup,omitempty"`
	Objects      [5]factoryACLObject `json:"objects"`
	Verified     bool                `json:"verified"`
}

func trustedFactoryProfile(data []byte, expected string) (factorynative.Enrollment, error) {
	if len(data) > 8192 || fmt.Sprintf("%x", sha256.Sum256(data)) != expected {
		return factorynative.Enrollment{}, errors.New("factory registration does not match the independently trusted SHA-256")
	}
	return factorynative.ParseEnrollment(data)
}

func verifyFactoryImage(ctx context.Context, reader io.Reader, size int64, expected [sha256.Size]byte) error {
	digest := sha256.New()
	buffer := make([]byte, 1<<20)
	for remaining := size; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		count, err := io.ReadFull(reader, buffer[:min(int64(len(buffer)), remaining)])
		if err != nil {
			return err
		}
		_, _ = digest.Write(buffer[:count])
		remaining -= int64(count)
	}
	if size < 4<<20 || !bytes.Equal(digest.Sum(nil), expected[:]) {
		return errors.New("VHDX contents do not match the registered SHA-256")
	}
	return ctx.Err()
}

type factoryACLObject struct {
	Path             string `json:"path"`
	FileID           string `json:"file_id"`
	Owner            string `json:"owner"`
	AlreadyProtected bool   `json:"already_protected"`
}

func validateFactoryConfig(config Config) (Config, error) {
	if config.DiskGUID != "" || config.ESPPartUUID != "" || config.CachePartUUID != "" || config.WindowsPartUUID != "" ||
		config.Windows != "" || config.BaseVersion != "" || config.SystemID != "" || config.SourceVersion != "" ||
		config.ExportName != "" || config.ExportRole != "" || config.ExportReserveBytes != 0 {
		return Config{}, errors.New("protect-factory-cache takes its GPT identities only from the authenticated factory registration")
	}
	config.ESP, config.Cache = strings.ToUpper(config.ESP), strings.ToUpper(config.Cache)
	if !drivePattern.MatchString(config.ESP) || !drivePattern.MatchString(config.Cache) || config.ESP == config.Cache {
		return Config{}, errors.New("protect-factory-cache requires distinct direct ESP and WINCACHE letters")
	}
	if !sumPattern.MatchString(config.ProfileSHA256) || config.ProfileSHA256 == strings.Repeat("0", 64) {
		return Config{}, errors.New("protect-factory-cache requires an independently trusted lowercase --profile-sha256")
	}
	for _, path := range []string{config.FactoryProfile, config.BackupDir} {
		if len(path) < 4 || len(path) > 220 || !drivePattern.MatchString(path[:2]) || strings.EqualFold(path[:2], config.Cache) || strings.EqualFold(path[:2], config.ESP) {
			return Config{}, errors.New("profile and backup directory must use direct absolute paths on separate maintenance media")
		}
		parts, err := safeComponents(path[2:])
		if err != nil {
			return Config{}, err
		}
		for _, part := range parts {
			if !safeComponent(part) {
				return Config{}, errors.New("profile and backup path components must be plain names")
			}
		}
	}
	if config.Apply != validGUID(config.ConfirmDisk) || (!config.Apply && config.ConfirmDisk != "") {
		return Config{}, errors.New("writes require --apply and --confirm-disk with the enrollment's GPT disk GUID")
	}
	return config, nil
}

func smbiosUUID(data []byte) (string, error) {
	invalid := errors.New("cannot establish one valid SMBIOS 2.6+ machine UUID")
	if len(data) < 8 || len(data) > 1<<20 || data[1] < 2 || data[1] == 2 && data[2] < 6 || le.Uint32(data[4:]) != uint32(len(data)-8) {
		return "", invalid
	}
	var uuid string
	for data = data[8:]; len(data) >= 4; {
		kind, size := data[0], int(data[1])
		if size < 4 || size > len(data) {
			return "", invalid
		}
		if kind == 1 {
			if size < 24 || uuid != "" {
				return "", invalid
			}
			uuid = guidFromDisk(data[8:24])
		}
		end := bytes.Index(data[size:], []byte{0, 0})
		if end < 0 {
			return "", invalid
		}
		data = data[size+end+2:]
		if kind == 127 {
			if size == 4 && end == 0 && len(data) == 0 && validGUID(uuid) && uuid != "ffffffff-ffff-ffff-ffff-ffffffffffff" {
				return uuid, nil
			}
			break
		}
	}
	return "", invalid
}

type accessState struct {
	Owner     string
	DACL      []byte
	Protected bool
}

func (state accessState) matches(other accessState) bool {
	return state.Owner == other.Owner && state.Protected == other.Protected && bytes.Equal(state.DACL, other.DACL)
}

func protectedFactoryAccess(owner string) accessState {
	dacl := []byte{2, 0, 0, 0, 3, 0, 0, 0}
	for _, grant := range []struct {
		sid  []byte
		mask uint32
	}{
		{[]byte{1, 1, 0, 0, 0, 0, 0, 5, 18, 0, 0, 0}, 0x1f01ff},
		{[]byte{1, 2, 0, 0, 0, 0, 0, 5, 32, 0, 0, 0, 32, 2, 0, 0}, 0x1f01ff},
		{[]byte{1, 1, 0, 0, 0, 0, 0, 5, 11, 0, 0, 0}, 0x1200a9},
	} {
		dacl = append(dacl, 0, 0)
		dacl = binary.LittleEndian.AppendUint16(dacl, uint16(8+len(grant.sid)))
		dacl = binary.LittleEndian.AppendUint32(dacl, grant.mask)
		dacl = append(dacl, grant.sid...)
	}
	le.PutUint16(dacl[2:], uint16(len(dacl)))
	return accessState{Owner: owner, Protected: true, DACL: dacl}
}

type aclOperations struct {
	read     func(int) (accessState, error)
	set      func(int, accessState) error
	finalize func() error
}

func changeFactoryDACLs(ctx context.Context, original, desired [5]accessState, backup func() error, ops aclOperations) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := backup(); err != nil {
		return fmt.Errorf("no ACL changes made; could not stage and read back backup: %w", err)
	}
	verify := func(index int, expected accessState) error {
		actual, err := ops.read(index)
		if err != nil || !actual.matches(expected) {
			return fmt.Errorf("%s ACL readback did not match: %v", factoryACLPaths[index], err)
		}
		return nil
	}
	for index := range original {
		if err := verify(index, original[index]); err != nil {
			return err
		}
	}
	var attempted [5]bool
	changed := false
	defer func() {
		if result == nil || !changed {
			return
		}
		var rollback error
		for object, touched := range attempted {
			if !touched {
				continue
			}
			if actual, err := ops.read(object); err != nil || !actual.matches(original[object]) {
				rollback = errors.Join(rollback, ops.set(object, original[object]), verify(object, original[object]))
			}
		}
		if rollback != nil {
			result = errors.Join(result, fmt.Errorf("rollback could not be verified; keep deployment offline and recover from the saved ACL backup: %w", rollback))
		} else {
			result = fmt.Errorf("ACL update failed; original DACLs read back after rollback: %w", result)
		}
	}()
	for _, index := range factoryACLApplyOrder {
		if err := ctx.Err(); err != nil {
			return err
		}
		if original[index].matches(desired[index]) {
			continue
		}
		if err := verify(index, original[index]); err != nil {
			return err
		}
		changed, attempted[index] = true, true
		if err := ops.set(index, desired[index]); err != nil {
			return fmt.Errorf("set DACL for %s: %w", factoryACLPaths[index], err)
		}
		if err := verify(index, desired[index]); err != nil {
			return err
		}
	}
	for index := range desired {
		if err := verify(index, desired[index]); err != nil {
			return err
		}
	}
	if err := ops.finalize(); err != nil {
		return err
	}
	return ctx.Err()
}
