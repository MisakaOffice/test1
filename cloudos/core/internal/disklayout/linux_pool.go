package disklayout

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

type LinuxPoolIdentity struct {
	DiskGUID      string `json:"diskGuid"`
	CloudPARTUUID string `json:"cloudPartuuid"`
	FSUUID        string `json:"fsUuid"`
}

func verifyLinuxPoolMounts(table []mountEntry) error {
	for _, entry := range table {
		if entry.Target == "/cloudos-linux" || strings.HasPrefix(entry.Target, "/cloudos-linux/") {
			return errors.New("unexpected mount in the registered Linux pool")
		}
	}
	return nil
}

func linuxPoolIdentity(installed Identity, p3 io.ReaderAt) (LinuxPoolIdentity, error) {
	var super [120]byte
	if _, err := p3.ReadAt(super[:], 1024); err != nil {
		return LinuxPoolIdentity{}, err
	}
	if !validRegistration(nativeMounts, installed) || super[56] != 0x53 || super[57] != 0xef {
		return LinuxPoolIdentity{}, errors.New("invalid registered P3 or ext superblock")
	}
	uuid := fmt.Sprintf("%x-%x-%x-%x-%x", super[104:108], super[108:110], super[110:112], super[112:114], super[114:120])
	if !validGUID(uuid) || strings.EqualFold(uuid, installed.CloudPARTUUID) {
		return LinuxPoolIdentity{}, errors.New("invalid or ambiguous ext4 filesystem UUID")
	}
	return LinuxPoolIdentity{strings.ToLower(installed.DiskGUID), strings.ToLower(installed.CloudPARTUUID), uuid}, nil
}

func (id LinuxPoolIdentity) sidecar() []byte {
	data, _ := json.Marshal(struct {
		Protocol int `json:"protocol"`
		LinuxPoolIdentity
	}{1, id})
	return append(data, '\n')
}

func (id LinuxPoolIdentity) verifySidecar(reader io.Reader) error {
	want := id.sidecar()
	data, err := io.ReadAll(io.LimitReader(reader, int64(len(want)+1)))
	if err != nil || !bytes.Equal(data, want) {
		return errors.Join(errors.New("Linux pool registration does not match the verified disk, P3 and filesystem"), err)
	}
	return nil
}
