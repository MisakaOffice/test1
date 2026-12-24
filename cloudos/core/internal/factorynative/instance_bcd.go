package factorynative

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/vhdx"
)

const (
	instanceBCDMax      = 16 * mib
	instanceHiveBase    = 4096
	instancePoolCell    = 40
	legacyFactoryActive = `\CloudOS\Boot\active.vhdx`
)

type InstanceBCDTarget struct {
	DiskGUID, ESPPartUUID, CachePartUUID vhdx.GUID
	PoolID, InstanceID                   string
}

func InstanceBCDActivePath(poolID, instanceID string) (string, error) {
	for _, id := range []string{poolID, instanceID} {
		if !cachelayout.ValidID(id) || strings.Trim(id, "0") == "" {
			return "", errors.New("BCD target requires nonzero 32-digit lowercase hexadecimal pool and instance IDs")
		}
	}
	return `\` + strings.ReplaceAll(cachelayout.Systems, "/", `\`) + `\` + cachelayout.WindowsDir(instanceID) + `\active.vhdx`, nil
}

func (target InstanceBCDTarget) binding() (profile, string, error) {
	registered := profile{disk: target.DiskGUID, esp: target.ESPPartUUID, cache: target.CachePartUUID}
	if err := validateBCDGPT(registered); err != nil {
		return profile{}, "", err
	}
	path, err := InstanceBCDActivePath(target.PoolID, target.InstanceID)
	return registered, path, err
}

func validateBCDGPT(registered profile) error {
	for _, id := range []vhdx.GUID{registered.disk, registered.esp, registered.cache} {
		if id.IsZero() || allBytes(id[:], 0xff) {
			return errors.New("invalid BCD target GPT identity")
		}
	}
	if registered.disk == registered.esp || registered.disk == registered.cache || registered.cache == registered.esp {
		return errors.New("BCD target GPT identities must be distinct")
	}
	return nil
}

var instanceBCDFields = [...]struct {
	name   string
	locate uint32
}{{"11000001", 0x12000002}, {"21000001", 0x22000002}}

func strictInstanceDevice(data []byte, registered profile, locate uint32, path string) (int, bool) {
	root, ok := bcdDeviceRoot(data, registered, locate)
	if !ok || le.Uint32(data[16:]) != 8 || !allBytes(data[20:24], 0) || !allBytes(data[28:36], 0) || !allBytes(data[44:54], 0) ||
		!allBytes(data[58:62], 0) || !allBytes(data[66:94], 0) || !allBytes(data[98:102], 0) {
		return 0, false
	}
	qualified := data[root : root+88]
	if !allBytes(qualified[20:24], 0) || !allBytes(qualified[28:32], 0) || !allBytes(qualified[48:56], 0) || !allBytes(qualified[72:88], 0) {
		return 0, false
	}
	actual, extra, valid := takeEFIText(data[root+88:])
	return root, valid && len(extra) == 0 && strings.EqualFold(actual, path)
}

func instanceObjectType(hive bcdHive, object uint32) (uint32, error) {
	description, err := hive.child(object, "Description")
	if err != nil {
		return 0, err
	}
	offset, err := hive.singleValueCell(description, "Type")
	if err != nil {
		return 0, err
	}
	value, err := hive.readValueCell(offset)
	if err != nil || value.kind != 4 || len(value.data) != 4 {
		return 0, errors.New("invalid BCD object type")
	}
	return le.Uint32(value.data), nil
}

func checkInstanceStore(hive bcdHive, registered profile, path string) (string, error) {
	if err := checkBCDWithDevice(registered, hive.readElement, func(data []byte, target profile, locate uint32) bool {
		_, valid := strictInstanceDevice(data, target, locate, path)
		return valid
	}); err != nil {
		return "", err
	}
	manager, err := hive.readElement(managerID, "11000001")
	if err != nil || !allBytes(manager.data[:16], 0) || !allBytes(manager.data[20:24], 0) || !allBytes(manager.data[28:32], 0) ||
		!allBytes(manager.data[48:56], 0) || !allBytes(manager.data[72:88], 0) {
		return "", errors.New("unsupported qualified ESP device encoding")
	}
	defaultLoader, _ := hive.readElement(managerID, "23000003")
	loader, _, _ := takeEFIText(defaultLoader.data)
	for _, check := range []struct{ object, element string }{{managerID, "23000006"}, {managerID, "27000030"}, {loader, "23000003"}, {loader, "14000008"}} {
		if _, err := hive.readElement(check.object, check.element); !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("instance BCD must not contain boot, resume or recovery override %s/%s", check.object, check.element)
		}
	}
	if err := checkInstanceObjects(hive, loader); err != nil {
		return "", err
	}
	return loader, nil
}

func checkInstanceObjects(hive bcdHive, loader string) error {
	objects, err := hive.child(hive.root, "Objects")
	if err != nil {
		return err
	}
	list, err := hive.namedChildren(objects)
	if err != nil {
		return err
	}
	inheritance := make(map[uint32][]uint32)
	for _, object := range list {
		id, err := vhdx.ParseGUID(object.name)
		if err != nil || id.IsZero() || !strings.EqualFold(id.Braced(), object.name) {
			return errors.New("invalid BCD object ID")
		}
		kind, err := instanceObjectType(hive, object.offset)
		if err != nil {
			return err
		}
		isManager, isLoader := strings.EqualFold(object.name, managerID), strings.EqualFold(object.name, loader)
		switch {
		case isManager && kind == 0x10100002, isLoader && kind == 0x10200003:
		case !isManager && !isLoader && (kind == 0x10200004 || kind == 0x10200005 || kind == 0x20100000 || kind == 0x20200003 || kind == 0x20200004):
		default:
			return fmt.Errorf("unsupported or additional bootable BCD object %s (%#x)", object.name, kind)
		}
		elements, err := hive.child(object.offset, "Elements")
		if errors.Is(err, fs.ErrNotExist) && !isManager && !isLoader {
			continue
		}
		if err != nil {
			return err
		}
		fields, err := hive.namedChildren(elements)
		if err != nil {
			return err
		}
		for _, field := range fields {
			name := strings.ToLower(field.name)
			allowed := false
			switch {
			case isManager:
				allowed = fieldIn(name, "11000001 12000002 12000004 12000005 14000006 23000003 24000001 24000010 25000004")
			case isLoader:
				allowed = fieldIn(name, "11000001 12000002 12000004 12000005 14000006 16000060 17000077 21000001 22000002 25000020 250000c2")
			case kind == 0x10200004:
				allowed = fieldIn(name, "11000001 12000002 12000004 12000005 14000006 16000060 17000077 22000002 25000008")
			case kind == 0x10200005:
				allowed = fieldIn(name, "11000001 12000002 12000004 12000005 14000006 1600000b")
			default:
				allowed = fieldIn(name, "14000006 15000011 16000020 250000f3 250000f4 250000f5")
			}
			if !allowed {
				return fmt.Errorf("unsupported BCD element %s/%s", object.name, name)
			}
			if name == "14000006" || name == "24000010" {
				value, err := hive.readElement(object.name, name)
				if err != nil {
					return fmt.Errorf("invalid BCD inheritance or tool reference %s/%s", object.name, name)
				}
				references, err := instanceReferences(hive, objects, value, name)
				if err != nil {
					return fmt.Errorf("invalid BCD inheritance or tool reference %s/%s: %w", object.name, name, err)
				}
				if name == "14000006" {
					inheritance[object.offset] = references
				}
			}
			if name == "16000020" {
				value, err := hive.readElement(object.name, name)
				if err != nil || value.kind != 3 || !bytes.Equal(value.data, []byte{0}) {
					return errors.New("BCD boot EMS must not be enabled")
				}
			}
		}
	}
	return checkInstanceInheritance(inheritance)
}

func fieldIn(field, allowed string) bool {
	return len(field) == 8 && strings.Contains(" "+allowed+" ", " "+field+" ")
}

func instanceReferences(hive bcdHive, objects uint32, value bcdValue, element string) ([]uint32, error) {
	invalid := errors.New("invalid BCD object reference list")
	if value.kind != 7 || len(value.data)%2 != 0 {
		return nil, invalid
	}
	data := value.data
	var references []uint32
	for !bytes.Equal(data, []byte{0, 0}) {
		name, rest, ok := takeEFIText(data)
		id, parseErr := vhdx.ParseGUID(name)
		if !ok || parseErr != nil || id.IsZero() || !strings.EqualFold(id.Braced(), name) || len(references) == 16 {
			return nil, invalid
		}
		object, err := hive.child(objects, name)
		if err != nil || slices.Contains(references, object) {
			return nil, invalid
		}
		references, data = append(references, object), rest
		kind, err := instanceObjectType(hive, object)
		if err != nil {
			return nil, err
		}
		if element == "24000010" && (kind != 0x10200005 || !strings.EqualFold(name, "{b2721d73-1db4-4c62-bf78-c548a880142d}")) ||
			element == "14000006" && kind>>28 != 2 {
			return nil, invalid
		}
	}
	if len(references) == 0 {
		return nil, invalid
	}
	return references, nil
}

func checkInstanceInheritance(inheritance map[uint32][]uint32) error {
	depths := make(map[uint32]int, len(inheritance))
	var visit func(uint32, int) (int, error)
	visit = func(object uint32, depth int) (int, error) {
		if depth > 16 || depths[object] == -1 {
			return 0, errors.New("cyclic or overlong BCD inheritance chain")
		}
		if known := depths[object]; known > 0 {
			if depth+known-1 > 16 {
				return 0, errors.New("overlong BCD inheritance chain")
			}
			return known, nil
		}
		depths[object] = -1
		height := 1
		for _, reference := range inheritance[object] {
			child, err := visit(reference, depth+1)
			if err != nil {
				return 0, err
			}
			height = max(height, 1+child)
		}
		depths[object] = height
		return height, nil
	}
	for object := range inheritance {
		if _, err := visit(object, 1); err != nil {
			return err
		}
	}
	return nil
}

func VerifyInstanceBCD(data []byte, target InstanceBCDTarget) error {
	registered, path, err := target.binding()
	if err != nil {
		return err
	}
	hive, err := openHive(data)
	if err != nil {
		return err
	}
	loader, err := checkInstanceStore(hive, registered, path)
	if err != nil {
		return err
	}
	for _, field := range instanceBCDFields {
		offset, err := hive.elementValueCell(loader, field.name)
		if err != nil {
			return err
		}
		binStart := le.Uint32(hive.cells[offset][8:]) &^ (instanceHiveBase - 1)
		if !bytes.Equal(hive.cells[binStart+32], []byte("pool"+target.PoolID)) {
			return errors.New("instance BCD pool binding mismatch")
		}
	}
	return nil
}

func PrepareInstanceBCD(template []byte, target InstanceBCDTarget) ([]byte, error) {
	registered, path, err := target.binding()
	if err != nil {
		return nil, err
	}
	hive, err := openHive(template)
	if err != nil {
		return nil, err
	}
	loader, err := checkInstanceStore(hive, registered, cachelayout.FactoryActive)
	if err != nil {
		return nil, err
	}
	copyData, err := rewriteBCDDevices(template, hive, registered, loader, path, target.PoolID)
	if err != nil {
		return nil, err
	}
	if err := VerifyInstanceBCD(copyData, target); err != nil {
		return nil, fmt.Errorf("verify independent instance BCD: %w", err)
	}
	return copyData, nil
}

func legacyFactoryIdentity(template []byte) (profile, error) {
	hive, err := openHive(template)
	if err != nil {
		return profile{}, err
	}
	manager, err := hive.readElement(managerID, "11000001")
	if err != nil || manager.kind != 3 || len(manager.data) != 88 {
		return profile{}, errors.New("legacy factory BCD has no qualified ESP")
	}
	def, err := hive.readElement(managerID, "23000003")
	if err != nil {
		return profile{}, err
	}
	loader, rest, valid := takeEFIText(def.data)
	if !valid || len(rest) != 0 {
		return profile{}, errors.New("invalid legacy factory loader")
	}
	device, err := hive.readElement(loader, "11000001")
	if err != nil || len(device.data) < 190 {
		return profile{}, errors.New("missing legacy factory device")
	}
	root := 102
	if le.Uint32(device.data[16:]) == 6 {
		root = 88
	}
	registered := profile{disk: vhdx.GUID(manager.data[56:72]), esp: vhdx.GUID(manager.data[32:48]), cache: vhdx.GUID(device.data[root+32 : root+48])}
	if err := validateBCDGPT(registered); err != nil {
		return profile{}, err
	}
	err = checkBCDWithDevice(registered, hive.readElement, func(data []byte, target profile, locate uint32) bool {
		root, ok := bcdDeviceRoot(data, target, locate)
		return ok && bytes.Equal(data[root+88:], encodeEFI(legacyFactoryActive+"\x00"))
	})
	return registered, err
}

func MigrateFactoryBCD(template []byte, diskGUID, cacheGUID string) ([]byte, error) {
	disk, err := vhdx.ParseGUID(diskGUID)
	if err != nil {
		return nil, err
	}
	cache, err := vhdx.ParseGUID(cacheGUID)
	if err != nil {
		return nil, err
	}
	origin, err := legacyFactoryIdentity(template)
	if err != nil || origin.disk != disk || origin.cache != cache {
		return nil, errors.Join(errors.New("legacy factory BCD does not match enrolled disk and cache"), err)
	}
	hive, err := openHive(template)
	if err != nil {
		return nil, err
	}
	def, _ := hive.readElement(managerID, "23000003")
	loader, _, _ := takeEFIText(def.data)
	migrated, err := rewriteBCDDevices(template, hive, origin, loader, cachelayout.FactoryActive, "")
	if err != nil {
		return nil, err
	}
	if actual, err := bcdTemplateIdentity(migrated); err != nil || actual != origin {
		return nil, errors.Join(errors.New("cannot verify migrated factory BCD"), err)
	}
	return migrated, nil
}

func rewriteBCDDevices(template []byte, hive bcdHive, registered profile, loader, path, poolID string) ([]byte, error) {
	if len(template)+instanceHiveBase > instanceBCDMax {
		return nil, errors.New("instance BCD has no room for a new hive bin")
	}
	copyData := make([]byte, len(template)+instanceHiveBase)
	copy(copyData, template)
	bin := copyData[len(template):]
	copy(bin, "hbin")
	binOffset := len(template) - instanceHiveBase
	le.PutUint32(bin[4:], uint32(binOffset))
	le.PutUint32(bin[8:], instanceHiveBase)
	cellAt := 32
	if poolID != "" {
		le.PutUint32(bin[cellAt:], ^uint32(instancePoolCell-1))
		copy(bin[cellAt+4:], "pool"+poolID)
		cellAt += instancePoolCell
	}
	newPath := encodeEFI(path + "\x00")
	type deviceField struct {
		object, name string
		locate       uint32
	}
	var fields []deviceField
	for _, field := range instanceBCDFields {
		fields = append(fields, deviceField{loader, field.name, field.locate})
	}
	if poolID == "" {
		objects, err := hive.child(hive.root, "Objects")
		if err != nil {
			return nil, err
		}
		list, err := hive.namedChildren(objects)
		if err != nil {
			return nil, err
		}
		for _, object := range list {
			kind, err := instanceObjectType(hive, object.offset)
			if err != nil || kind != 0x10200004 {
				continue
			}
			resume, err := hive.readElement(object.name, "11000001")
			if err == nil && bytes.HasSuffix(resume.data, encodeEFI(legacyFactoryActive+"\x00")) {
				fields = append(fields, deviceField{object.name, "11000001", 0})
			}
		}
	}
	for _, field := range fields {
		offset, err := hive.elementValueCell(field.object, field.name)
		if err != nil {
			return nil, err
		}
		vk := hive.cells[offset]
		if err := noSharedInstanceValue(hive, field.object, field.name, offset); err != nil {
			return nil, err
		}
		value, err := hive.readValueCell(offset)
		if err != nil {
			return nil, err
		}
		root, valid := bcdDeviceRoot(value.data, registered, field.locate)
		if !valid || value.kind != 3 || le.Uint32(vk[4:]) != uint32(len(value.data)) {
			return nil, errors.New("unsupported original BCD device data")
		}
		newValue := append(bytes.Clone(value.data[:root+88]), newPath...)
		le.PutUint32(newValue[24:], uint32(len(newValue)-16))
		le.PutUint32(newValue[root+8:], uint32(len(newValue)-root-4))
		if root == 88 {
			le.PutUint32(newValue[80:], uint32(len(newValue)-72))
		} else {
			le.PutUint32(newValue[54:], uint32(len(newValue)-46))
			le.PutUint32(newValue[94:], uint32(len(newValue)-86))
		}
		padded := (len(newValue) + 4 + 7) &^ 7
		if cellAt+padded+8 > len(bin) {
			return nil, errors.New("instance device data exceeds hive bin")
		}
		le.PutUint32(bin[cellAt:], uint32(-int32(padded)))
		copy(bin[cellAt+4:], newValue)
		valueAt := instanceHiveBase + int(offset) + 4
		le.PutUint32(copyData[valueAt+4:], uint32(len(newValue)))
		le.PutUint32(copyData[valueAt+8:], uint32(binOffset+cellAt))
		cellAt += padded
	}
	le.PutUint32(bin[cellAt:], uint32(len(bin)-cellAt))
	le.PutUint32(copyData[40:], uint32(len(copyData)-instanceHiveBase))
	var checksum uint32
	for offset := 0; offset < 508; offset += 4 {
		checksum ^= le.Uint32(copyData[offset:])
	}
	switch checksum {
	case 0:
		checksum = 1
	case 0xffffffff:
		checksum = 0xfffffffe
	}
	le.PutUint32(copyData[508:], checksum)
	return copyData, nil
}

func noSharedInstanceValue(hive bcdHive, loader, element string, offset uint32) error {
	objects, err := hive.child(hive.root, "Objects")
	if err != nil {
		return err
	}
	selected, err := hive.child(objects, loader)
	if err != nil {
		return err
	}
	elements, err := hive.child(selected, "Elements")
	if err != nil {
		return err
	}
	owner, err := hive.child(elements, element)
	if err != nil {
		return err
	}
	for keyOffset, cell := range hive.cells {
		if len(cell) >= 20 && string(cell[:2]) == "vk" && le.Uint32(cell[4:])&0x80000000 == 0 && le.Uint32(cell[8:]) == offset {
			return errors.New("instance BCD value cell is also referenced as value data")
		}
		if len(cell) < 76 || string(cell[:2]) != "nk" {
			continue
		}
		count := le.Uint32(cell[36:])
		if count == 0 {
			continue
		}
		list := hive.cells[le.Uint32(cell[40:])]
		if uint64(count)*4 > uint64(len(list)) {
			return errors.New("invalid or unsupported BCD value index")
		}
		for index := range count {
			if le.Uint32(list[index*4:]) == offset && keyOffset != owner {
				return errors.New("instance BCD device value cell is shared by another key")
			}
		}
	}
	return nil
}

func VerifyInstanceBCDCopy(template, candidate []byte, target InstanceBCDTarget) error {
	expected, err := PrepareInstanceBCD(template, target)
	if err != nil {
		return err
	}
	if !bytes.Equal(expected, candidate) {
		return errors.New("instance BCD copy does not match the approved template and target")
	}
	return nil
}
