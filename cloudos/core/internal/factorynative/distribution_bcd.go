package factorynative

import (
	"bytes"
	"errors"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func distributionTemplate(data []byte) ([]byte, profile, error) {
	if origin, err := bcdTemplateIdentity(data); err == nil {
		return data, origin, nil
	}
	origin, err := legacyFactoryIdentity(data)
	if err != nil {
		return nil, profile{}, err
	}
	migrated, err := MigrateFactoryBCD(data, origin.disk.String(), origin.cache.String())
	return migrated, origin, err
}

func bcdTemplateIdentity(data []byte) (profile, error) {
	var origin profile
	hive, err := openHive(data)
	if err != nil {
		return origin, err
	}
	manager, err := hive.readElement(managerID, "11000001")
	if err != nil || manager.kind != 3 || len(manager.data) != 88 {
		return origin, errors.Join(errors.New("local BCD template must have a qualified ESP"), err)
	}
	defaultLoader, err := hive.readElement(managerID, "23000003")
	if err != nil || defaultLoader.kind != 1 {
		return origin, errors.Join(errors.New("local BCD template has no default loader"), err)
	}
	loader, extra, ok := takeEFIText(defaultLoader.data)
	if !ok || len(extra) != 0 {
		return origin, errors.New("invalid BCD template default loader")
	}
	device, err := hive.readElement(loader, "11000001")
	if err != nil || device.kind != 3 || len(device.data) < 190 {
		return origin, errors.Join(errors.New("local BCD template must use a native VHDX device"), err)
	}
	start := 102
	if le.Uint32(device.data[16:]) == 6 {
		start = 88
	}
	origin.esp, origin.disk, origin.cache = vhdx.GUID(manager.data[32:48]), vhdx.GUID(manager.data[56:72]), vhdx.GUID(device.data[start+32:start+48])
	if origin.esp.IsZero() || origin.disk.IsZero() || origin.cache.IsZero() || origin.esp == origin.disk || origin.esp == origin.cache || origin.disk == origin.cache {
		return profile{}, errors.New("invalid BCD template GPT identities")
	}
	return origin, checkBCD(origin, hive.readElement)
}

func localizeBCD(template []byte, origin, target profile) ([]byte, error) {
	data := bytes.Clone(template)
	hive, err := openHive(data)
	if err != nil {
		return nil, err
	}
	if err := rebindBCD(origin, target, hive.readElement); err != nil {
		return nil, err
	}
	return data, nil
}

func rebindBCD(origin, target profile, read func(string, string) (bcdValue, error)) error {
	if target.disk.IsZero() || target.esp.IsZero() || target.cache.IsZero() || target.disk == target.esp || target.disk == target.cache || target.esp == target.cache {
		return errors.New("invalid destination GPT identities")
	}
	if err := checkBCD(origin, read); err != nil {
		return err
	}
	loaderValue, err := read(managerID, "23000003")
	if err != nil {
		return err
	}
	loader, _, _ := takeEFIText(loaderValue.data)
	manager, err := read(managerID, "11000001")
	if err != nil {
		return err
	}
	copy(manager.data[32:48], target.esp[:])
	copy(manager.data[56:72], target.disk[:])
	for _, field := range []string{"11000001", "21000001"} {
		device, err := read(loader, field)
		if err != nil {
			return err
		}
		embedded := 102
		if le.Uint32(device.data[16:]) == 6 {
			embedded = 88
			for _, start := range []int{32, 56} {
				switch vhdx.GUID(device.data[start : start+16]) {
				case origin.disk:
					copy(device.data[start:start+16], target.disk[:])
				case origin.esp:
					copy(device.data[start:start+16], target.esp[:])
				case origin.cache:
					copy(device.data[start:start+16], target.cache[:])
				default:
					return errors.New("unrecognized qualified reference in local BCD template")
				}
			}
		}
		copy(device.data[embedded+32:embedded+48], target.cache[:])
		copy(device.data[embedded+56:embedded+72], target.disk[:])
	}
	return checkBCD(target, read)
}
