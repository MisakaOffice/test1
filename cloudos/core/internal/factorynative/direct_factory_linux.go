package factorynative

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"

	"clouddesktop/cloudos/core/internal/baseline"
)

var factoryEFIHash string

func (linuxEFI) factoryTicket() ([]byte, error) {
	data, err := os.ReadFile(efiDirectory + "/" + factoryVariable + "-" + factoryVendor)
	if err != nil {
		return nil, err
	}
	if len(data) != 37 || le.Uint32(data) != 7 {
		return nil, errors.New("invalid factory ticket")
	}
	return data[4:], nil
}

func packagedFactoryLoader() ([]byte, error) {
	root, err := os.OpenRoot("/usr/local/libexec")
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readInstanceESPFile(root, "cloudos-factory.efi")
}

func (store versionStorage) factoryPermit(ctx context.Context, catalog baseline.Catalog) ([]byte, error) {
	registered := store.host.registered
	head, ok := catalog.ReleaseHistory().Latest()
	if !ok || head.Revision == 0 || !store.state.disk.installed {
		return nil, errors.New("missing installed V1 identity")
	}
	raw := make([]byte, 416)
	copy(raw, "CLOUDFF1")
	rand.Read(raw[8:24])
	copy(raw[24:40], registered.machine[:])
	identity := sha256.Sum256([]byte(registered.systemID))
	copy(raw[40:56], identity[:16])
	copy(raw[56:72], registered.esp[:])
	copy(raw[72:88], registered.cache[:])
	raw[88] = 1
	le.PutUint64(raw[96:], head.Revision)
	le.PutUint64(raw[104:], store.seal.CacheSerial)
	copy(raw[112:128], registered.disk[:])
	order := sha256.Sum256(store.state.firmware.order)
	copy(raw[192:224], order[:])
	le.PutUint64(raw[368:], uint64(catalog.Latest))
	copy(raw[384:], "Windows Restore")
	chain, err := versionAncestry(catalog, catalog.Latest)
	if err != nil || len(chain) != 2 {
		return nil, errors.New("expected base and one published parent")
	}
	check := newVersionPreflight()
	names := []string{activeName, chain[1].ID.ImageName(), baseName}
	ids := []string{catalog.Active.FileID, chain[1].Image.FileID, chain[0].Image.FileID}
	for index, name := range names {
		if err := store.observe(ctx, check, name, ids[index]); err != nil {
			return nil, err
		}
		ref := check.refs[name]
		le.PutUint64(raw[232+index*48:], ref.Number)
		le.PutUint16(raw[376+index*2:], ref.Sequence)
	}
	err = store.mount(ctx, false, false, func(mount versionMount) error {
		if err := store.checkChain(ctx, mount, check, chain, activeName, activeName, false, false, false); err != nil {
			return err
		}
		sample := make([]byte, 4*mib)
		for index, name := range names {
			object, err := check.open(mount, name)
			if err != nil {
				return err
			}
			_, err = object.file.ReadAt(sample, 0)
			if err := errors.Join(err, object.stable(mount), object.file.Close()); err != nil {
				return err
			}
			digest := sha256.Sum256(sample)
			if index == 0 && (object.info.Size() != int64(len(sample)) || digest != chain[1].Template.ContentDigest) {
				return errors.New("active layer differs from the authenticated blank template")
			}
			le.PutUint64(raw[224+index*48:], uint64(object.info.Size()))
			copy(raw[240+index*48:], digest[:])
		}
		return ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	flags, err := store.host.checkOuter(ctx, store.state, outerQuickLogBytes)
	if err != nil || flags != 0 && flags != 0x80 {
		return nil, fmt.Errorf("unverified cache flags %x: %v", flags, err)
	}
	le.PutUint16(raw[90:], flags)
	err = store.host.withVerifiedBCD(ctx, store.state, func(data []byte) error {
		digest := sha256.Sum256(data)
		copy(raw[128:160], digest[:])
		return nil
	})
	return raw, err
}

func publishFactoryPermit(ctx context.Context, root *os.Root, raw []byte) error {
	boot, err := espDirectory(root, false, "EFI", "Microsoft", "Boot")
	if err != nil {
		return err
	}
	defer boot.Close()
	manager, err := readESPFile(boot, espManager)
	if err != nil {
		return err
	}
	if err := checkMicrosoftEFI(manager); err != nil {
		return err
	}
	managerHash := sha256.Sum256(manager)
	copy(raw[160:192], managerHash[:])
	bcd, err := readESPFile(boot, "BCD")
	if err != nil || sha256.Sum256(bcd) != [32]byte(raw[128:160]) {
		return errors.New("factory BCD changed")
	}
	dir, err := espDirectory(root, true, "EFI", "CloudOS", "FactoryDirect")
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := ensureFactoryLoader(ctx, dir, factoryEFIHash, packagedFactoryLoader); err != nil {
		return err
	}
	const name = "permit.bin"
	if previous, err := readInstanceESPFile(dir, name); err == nil {
		if len(previous) != len(raw) || !bytes.Equal(previous[:8], raw[:8]) || !bytes.Equal(previous[24:88], raw[24:88]) {
			return errors.New("unexpected factory permit ownership")
		}
		if err := dir.Remove(name); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return publishESPAsset(ctx, dir, dir, name, raw)
}

func (store versionStorage) scheduleDirect(ctx context.Context, catalog baseline.Catalog) (uint16, error) {
	state := store.state
	secure, err := os.ReadFile(efiDirectory + "/SecureBoot" + globalEFI)
	if err != nil || !bytes.Equal(secure, []byte{6, 0, 0, 0, 0}) {
		return state.windowsBoot, store.host.schedule(ctx, state)
	}
	if err := store.host.recheck(ctx, state); err != nil {
		return 0, err
	}
	for index := 0; index < len(state.firmware.order); index += 2 {
		if le.Uint16(state.firmware.order[index:]) == factoryEntry {
			return 0, errors.New("factory selector must not be in BootOrder")
		}
	}
	firmware := linuxEFI{}
	option := instanceEFIOption(state.disk.table.parts[0], factoryLoader)
	_, path, ok := takeEFIText(option[6:])
	if !ok {
		return 0, errors.New("invalid factory EFI option")
	}
	option = append(append(option[:6:6], encodeEFI("CloudOS Factory Direct\x00")...), path...)
	current, err := firmware.read("Boot7E18")
	create := errors.Is(err, os.ErrNotExist)
	if !create && (err != nil || !bytes.Equal(current, option)) {
		return 0, errors.New("Boot7E18 reserved by another entry")
	}
	previous, err := firmware.factoryTicket()
	if err == nil {
		if previous[0] != 2 && previous[0] != 3 {
			return 0, errors.New("previous factory ticket is unresolved")
		}
		if err := firmware.deleteVendor(factoryVariable, factoryVendor); err != nil {
			return 0, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	raw, err := store.factoryPermit(ctx, catalog)
	if err != nil {
		return 0, err
	}
	if err := withOfflineESP(ctx, state.disk.parts[0], true, func(root *os.Root) error {
		return publishFactoryPermit(ctx, root, raw)
	}); err != nil {
		return 0, err
	}
	if create {
		if err := firmware.createBootEntry(factoryEntry, option); err != nil {
			return 0, err
		}
	}
	if err := store.host.recheck(ctx, state); err != nil {
		return 0, err
	}
	digest := sha256.Sum256(raw)
	ticket := append([]byte{1}, digest[:]...)
	if err := armFactoryBoot(firmware, state, option, ticket); err != nil {
		return 0, err
	}
	return factoryEntry, nil
}
