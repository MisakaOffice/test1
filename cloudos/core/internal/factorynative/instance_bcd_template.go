package factorynative

import (
	"crypto/sha256"
	"errors"
	"fmt"
)

const (
	instanceColdBCDPath   = "/etc/tci/instance-boot/cold.bcd"
	instanceColdBCDSHA256 = "4cc64731c910d11f74173f35674fe68b9b51df4e3f94e917353eb8521762af0b"
)

func selectInstanceBCDTemplate(factory []byte, target InstanceBCDTarget, readCold func() ([]byte, error)) ([]byte, error) {
	registered, _, err := target.binding()
	if err != nil {
		return nil, err
	}
	_, factoryErr := PrepareInstanceBCD(factory, target)
	if factoryErr == nil {
		return factory, nil
	}
	identity, err := bcdTemplateIdentity(factory)
	if err != nil || identity != registered {
		return nil, errors.Join(errors.New("factory BCD does not match enrolled GPT"), err)
	}
	cold, err := readCold()
	var localized []byte
	if err == nil {
		localized, err = localizePinnedInstanceBCD(cold, registered)
	}
	if err == nil {
		_, err = PrepareInstanceBCD(localized, target)
	}
	if err != nil {
		return nil, fmt.Errorf("工厂模板不适用（%v）；本机备用模板 %s：%w", factoryErr, instanceColdBCDPath, err)
	}
	return localized, nil
}

func validColdBCD(cold []byte) bool {
	return fmt.Sprintf("%x", sha256.Sum256(cold)) == instanceColdBCDSHA256
}

func localizePinnedInstanceBCD(cold []byte, target profile) ([]byte, error) {
	if !validColdBCD(cold) {
		return nil, errors.New("unapproved cold BCD SHA-256")
	}
	return localizeLegacyColdBCD(cold, target)
}

func localizeLegacyColdBCD(cold []byte, target profile) ([]byte, error) {
	origin, err := legacyFactoryIdentity(cold)
	if err != nil {
		return nil, err
	}
	migrated, err := MigrateFactoryBCD(cold, origin.disk.String(), origin.cache.String())
	if err != nil {
		return nil, err
	}
	localized, err := localizeBCD(migrated, origin, target)
	if err != nil {
		return nil, err
	}
	hive, err := openHive(localized)
	if err != nil {
		return nil, err
	}
	memtest, err := hive.readElement("{b2721d73-1db4-4c62-bf78-c548a880142d}", "11000001")
	if err != nil || memtest.kind != 3 || !qualifiedBCD(memtest.data, origin.disk, origin.esp) {
		return nil, errors.New("unexpected pinned memory tester ESP device")
	}
	copy(memtest.data[32:48], target.esp[:])
	copy(memtest.data[56:72], target.disk[:])
	resume, err := hive.readElement("{02871c8c-eedd-11f1-b1ac-fe8452cc1b6f}", "11000001")
	if err != nil || resume.kind != 3 || !activeBCDDevice(resume.data, origin, 0) || le.Uint32(resume.data[16:]) != 6 {
		return nil, errors.New("unexpected pinned resume VHDX device")
	}
	root, _ := bcdDeviceRoot(resume.data, origin, 0)
	copy(resume.data[root+32:root+48], target.cache[:])
	copy(resume.data[root+56:root+72], target.disk[:])
	return localized, nil
}
