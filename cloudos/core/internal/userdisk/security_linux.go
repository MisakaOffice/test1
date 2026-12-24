package userdisk

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

const (
	localSystemSID    = "S-1-5-18"
	administratorsSID = "S-1-5-32-544"
	fullFileAccess    = 0x001f01ff
	ownerDataAccess   = 0x001301bf
)

func sidBytes(identity string) []byte {
	parts := strings.Split(identity, "-")[3:]
	sid := make([]byte, 8+4*len(parts))
	sid[0], sid[1], sid[7] = 1, byte(len(parts)), 5
	for index, part := range parts {
		value, _ := strconv.ParseUint(part, 10, 32)
		binary.LittleEndian.PutUint32(sid[8+4*index:], uint32(value))
	}
	return sid
}

func securityDescriptor(ownerSID string) []byte {
	owner, group := sidBytes(localSystemSID), sidBytes(administratorsSID)
	acl := []byte{2, 0, 0, 0, 0, 0, 0, 0}
	appendACE := func(sid []byte, access uint32) {
		ace := make([]byte, 8)
		ace[1] = 3
		binary.LittleEndian.PutUint16(ace[2:], uint16(len(ace)+len(sid)))
		binary.LittleEndian.PutUint32(ace[4:], access)
		acl = append(acl, ace...)
		acl = append(acl, sid...)
		acl[4]++
	}
	appendACE(owner, fullFileAccess)
	appendACE(group, fullFileAccess)
	if ownerSID != "" {
		appendACE(sidBytes(ownerSID), ownerDataAccess)
	}
	binary.LittleEndian.PutUint16(acl[2:], uint16(len(acl)))
	descriptor := make([]byte, 20)
	descriptor[0] = 1
	binary.LittleEndian.PutUint16(descriptor[2:], 0x9004)
	binary.LittleEndian.PutUint32(descriptor[4:], uint32(len(descriptor)+len(acl)))
	binary.LittleEndian.PutUint32(descriptor[8:], uint32(len(descriptor)+len(acl)+len(owner)))
	binary.LittleEndian.PutUint32(descriptor[16:], uint32(len(descriptor)))
	descriptor = append(descriptor, acl...)
	descriptor = append(descriptor, owner...)
	return append(descriptor, group...)
}

func requireSecurityDescriptor(descriptor []byte, dataOwner string) error {
	unsafe := errors.New("NTFS ACL does not restrict access to the authorized identities")
	if len(descriptor) < 20 || descriptor[0] != 1 || binary.LittleEndian.Uint16(descriptor[2:])&0x8004 != 0x8004 {
		return unsafe
	}
	located := func(position, minimum int) []byte {
		offset := int64(binary.LittleEndian.Uint32(descriptor[position:]))
		if offset < 20 || offset > int64(len(descriptor)-minimum) {
			return nil
		}
		return descriptor[offset:]
	}
	system, admins := sidBytes(localSystemSID), sidBytes(administratorsSID)
	owner := located(4, len(system))
	if !bytes.HasPrefix(owner, system) && !bytes.HasPrefix(owner, admins) {
		return unsafe
	}
	acl := located(16, 8)
	if acl == nil || acl[0] != 2 && acl[0] != 4 {
		return unsafe
	}
	size := int(binary.LittleEndian.Uint16(acl[2:]))
	count := int(binary.LittleEndian.Uint16(acl[4:]))
	if size < 8 || size > len(acl) || count == 0 || count > (size-8)/16 {
		return unsafe
	}
	var allowedAccess, systemAccess, adminsAccess uint32
	entries := acl[8:size]
	for range count {
		if len(entries) < 16 || entries[0] != 0 {
			return unsafe
		}
		length := int(binary.LittleEndian.Uint16(entries[2:]))
		if length < 16 || length > len(entries) {
			return unsafe
		}
		mask := binary.LittleEndian.Uint32(entries[4:])
		sid := entries[8:length]
		inheritedOnly := entries[1]&0x08 != 0
		switch {
		case bytes.Equal(sid, system):
			if !inheritedOnly {
				systemAccess |= mask
			}
		case bytes.Equal(sid, admins):
			if !inheritedOnly {
				adminsAccess |= mask
			}
		case dataOwner != "" && bytes.Equal(sid, sidBytes(dataOwner)):
			if mask & ^uint32(ownerDataAccess) != 0 {
				return unsafe
			}
			if !inheritedOnly {
				allowedAccess |= mask
			}
		default:
			return unsafe
		}
		entries = entries[length:]
	}
	const requiredUserAccess = 0x001201bf
	if systemAccess&fullFileAccess != fullFileAccess || adminsAccess&fullFileAccess != fullFileAccess ||
		dataOwner != "" && allowedAccess&requiredUserAccess != requiredUserAccess {
		return unsafe
	}
	return nil
}

func hostACLName(file *os.File) (string, error) {
	stat, err := filesystemInfo(file)
	if err != nil {
		return "", err
	}
	switch stat.Type {
	case ntfsMagic:
		return "system.ntfs_security", nil
	case fuseMagic:
		mount, err := mountID(file)
		if err != nil {
			return "", err
		}
		_, _, filesystem, source, err := filesystemMount(mount)
		if err != nil {
			return "", err
		}
		if filesystem != "fuseblk" || !strings.HasPrefix(source, "/dev/") {
			return "", errors.New("NTFS ACL requires a local NTFS volume")
		}
		return "system.ntfs_acl", nil
	default:
		return "", errors.New("NTFS ACL requires a local NTFS volume")
	}
}

func ProtectNTFSHostFile(file *os.File) error {
	name, err := hostACLName(file)
	if err != nil {
		return err
	}
	if err := syscall.Setxattr(fdPath(file), name, securityDescriptor(""), 0); err != nil {
		return fmt.Errorf("set NTFS host file ACL: %w", err)
	}
	return checkHostFileACL(file)
}

func checkHostFileACL(file *os.File) error {
	name, err := hostACLName(file)
	if err != nil {
		return err
	}
	data := make([]byte, 64<<10)
	count, err := syscall.Getxattr(fdPath(file), name, data)
	if err != nil {
		return fmt.Errorf("read NTFS host file ACL: %w", err)
	}
	return requireSecurityDescriptor(data[:count], "")
}

func restrictVolume(ctx context.Context, copyTool, readTool string, volume *stagedFile, ownerSID string) (retErr error) {
	const volumeFD = "/proc/self/fd/3"
	const descriptorFD = "/proc/self/fd/4"
	const rootInode = "5"
	const securityAttribute = "0x50"
	files := []*os.File{volume.File}
	before, err := imageTool(ctx, readTool, files, "-a", securityAttribute, "-i", rootInode, volumeFD)
	if err != nil {
		return fmt.Errorf("read freshly formatted NTFS root descriptor: %w", err)
	}
	if len(before) < 20 || len(before) > 64<<10 || before[0] != 1 || binary.LittleEndian.Uint16(before[2:])&0x8004 != 0x8004 {
		return errors.New("missing self-relative NTFS root descriptor")
	}
	acl := securityDescriptor(ownerSID)
	descriptor, err := stage(volume.dir, ".acl")
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, descriptor.cleanup()) }()
	if _, err := descriptor.Write(acl); err != nil {
		return err
	}
	if err := runImageTool(ctx, copyTool, append(files, descriptor.File), "-a", securityAttribute, "-i", volumeFD, descriptorFD, rootInode); err != nil {
		return err
	}
	after, err := imageTool(ctx, readTool, files, "-a", securityAttribute, "-i", rootInode, volumeFD)
	if err != nil {
		return err
	}
	if !bytes.Equal(after, acl) {
		return errors.New("formatted NTFS root descriptor did not match the authorized ACL")
	}
	return requireSecurityDescriptor(after, ownerSID)
}
