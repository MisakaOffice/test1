package factorynative

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"

	"clouddesktop/cloudos/core/internal/fastboot"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

const directID = "8d9a408d02d64193870f41d44512d583"
const directPool = "9d79b9601cbc7a671b52ad0a290768ad"
const directVendor = "62da17aa-7b10-4a1e-ae22-84369c10ac57"
const directDir = "/var/lib/cloudos-direct-lab"
const directTicket = "CloudOSDirectLab"

func directVariable() ([]byte, error) {
	data, err := os.ReadFile(efiDirectory + "/" + directTicket + "-" + directVendor)
	if err != nil || len(data) != 37 || le.Uint32(data) != 7 {
		return nil, fmt.Errorf("missing or invalid lab ticket: %v", err)
	}
	return data[4:], nil
}

func directReturn(ctx context.Context, catalog systemcatalog.Catalog) error {
	tx, err := fastboot.Read(directDir)
	if err != nil || tx.Phase != fastboot.Ready || tx.InstanceID != directID || tx.PoolID != directPool {
		return fmt.Errorf("unexpected direct transaction: %v", err)
	}
	ticket, err := directVariable()
	if err != nil || hex.EncodeToString(ticket[1:]) != tx.ManifestSHA256 || ticket[0] != 2 && ticket[0] != 3 {
		return fmt.Errorf("ticket not consumed or cancelled: %v", err)
	}
	if ticket[0] == 3 {
		if err := catalog.FinishVerifiedInstanceBoot(directID, tx.Token, verifyReturnedActiveVHDX("V1")); err != nil {
			return err
		}
		return fastboot.Advance(directDir, tx.ID, fastboot.Ready, fastboot.Cancelled)
	}
	if err := fastboot.Advance(directDir, tx.ID, fastboot.Ready, fastboot.Consumed); err != nil {
		return err
	}
	if err := fastboot.Advance(directDir, tx.ID, fastboot.Consumed, fastboot.Reconciling); err != nil {
		return err
	}
	record := PendingWindowsInstanceBoot{InstanceID: directID, Token: tx.Token, FirmwareEntry: "Boot7E17", Mode: "restore"}
	if err := resetVerifiedWindowsLeaf(ctx, catalog, record, "V1", "V1"); err != nil {
		return err
	}
	if err := catalog.FinishVerifiedInstanceBoot(directID, tx.Token, func(reader io.ReaderAt) error {
		_, err := verifyWindowsReturnChain(reader, directID, "V1", true)
		return err
	}); err != nil {
		return err
	}
	if err := catalog.WithBootFiles(directID, func(_ string, _ systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
		return errors.Join(verifyInstanceBootChain("V1", files), requireEmptyWindowsLeaf(files[systemcatalog.RoleActive]))
	}); err != nil {
		return err
	}
	return fastboot.Advance(directDir, tx.ID, fastboot.Reconciling, fastboot.Done)
}

func DirectLab(ctx context.Context, returning bool) error {
	registered, err := loadProfile()
	if err != nil || !strings.EqualFold(registered.disk.String(), "60184d56-1224-4004-8b00-182020261804") {
		return fmt.Errorf("not the isolated deployment: %v", err)
	}
	secure, err := os.ReadFile(efiDirectory + "/SecureBoot" + globalEFI)
	if err != nil || !bytes.Equal(secure, []byte{6, 0, 0, 0, 0}) {
		return fmt.Errorf("expected SecureBoot off: %x %v", secure, err)
	}
	_, err = withPortableCatalog(ctx, registered.systemID, func(session portableSession) (bool, error) {
		store := session.store
		state := store.state
		if store.host.registered != registered || !state.disk.installed || session.catalog.Draft != nil || state.next != nil || !bytes.Equal(state.firmware.order, []byte{0x82, 0xa1, 5, 0, 0, 0, 4, 0}) {
			return false, fmt.Errorf("unexpected lab deployment or order %x", state.firmware.order)
		}
		makeCatalog := func(point string) systemcatalog.Catalog {
			return systemcatalog.Catalog{Dir: instanceControlDir(registered.disk.String()), BackingDir: point, CheckCacheDir: checkInstancePoolDirectory}
		}
		fmt.Println("DIRECT_LINUX verified SecureBoot=0; checking return")
		err := store.mount(ctx, true, true, func(mount versionMount) error {
			catalog := makeCatalog(mount.point)
			if returning {
				return directReturn(ctx, catalog)
			}
			_, err := reconcileConsumedWindowsReturn(ctx, catalog, "")
			return err
		})
		if err != nil || returning {
			return false, err
		}
		firmware := linuxEFI{}
		if _, err := firmware.read("Boot7E17"); !errors.Is(err, os.ErrNotExist) {
			return false, errors.New("Boot7E17 not free")
		}
		if _, err := os.Lstat(efiDirectory + "/" + directTicket + "-" + directVendor); !errors.Is(err, os.ErrNotExist) {
			return false, errors.New("ticket not free")
		}
		if err := os.Mkdir(directDir, 0700); err != nil {
			return false, err
		}
		image, err := os.ReadFile("/etc/tci/direct.efi")
		if err != nil || len(image) < 1024 || string(image[:2]) != "MZ" {
			return false, fmt.Errorf("invalid EFI payload: %v", err)
		}
		var raw [416]byte
		copy(raw[:], "CLOUDEF1")
		rand.Read(raw[8:24])
		hex.Decode(raw[24:40], []byte(directPool))
		hex.Decode(raw[40:56], []byte(directID))
		copy(raw[56:72], registered.esp[:])
		copy(raw[72:88], registered.cache[:])
		raw[88] = 1
		le.PutUint64(raw[104:], store.seal.CacheSerial)
		copy(raw[112:128], registered.disk[:])
		orderHash := sha256.Sum256(state.firmware.order)
		copy(raw[192:224], orderHash[:])
		target := InstanceBCDTarget{DiskGUID: registered.disk, ESPPartUUID: registered.esp, CachePartUUID: registered.cache, PoolID: directPool, InstanceID: directID}
		var token string
		fmt.Println("DIRECT_LINUX full registered disk verification")
		err = store.mount(ctx, false, true, func(mount versionMount) error {
			catalog := makeCatalog(mount.point)
			var beginErr error
			token, beginErr = catalog.BeginVerifiedInstanceBootContext(ctx, directID, func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
				if pool != directPool || instance.DataDiskID != "" || instance.DefaultSlot != "V1" || instance.Name != "QA Bravo" || instance.V1Revision == 0 || files[systemcatalog.RoleDraft] != nil {
					return errors.New("not the isolated V1 restore target")
				}
				copy(raw[384:], instance.Name)
				le.PutUint64(raw[96:], instance.V1Revision)
				entry, err := windowsDeploymentVerifier(ctx, &session)(pool, instance, files)
				if err != nil || entry != "Boot0002" {
					return fmt.Errorf("unexpected instance entry %q: %v", entry, err)
				}
				active := files[systemcatalog.RoleActive]
				if err := requireEmptyWindowsLeaf(active); err != nil {
					return err
				}
				free, err := fastbootCapacity(mount.point)
				if err != nil {
					return err
				}
				if _, _, err := bootSpace(active, free); err != nil {
					return err
				}
				for index, role := range []systemcatalog.Role{systemcatalog.RoleActive, systemcatalog.RoleV1, systemcatalog.RoleV0} {
					file := files[role]
					info, err := file.Stat()
					if err != nil || info.Size() < 4<<20 || index == 0 && info.Size() != 4<<20 {
						return fmt.Errorf("unexpected %s size: %v", role, err)
					}
					part := raw[224+index*48:]
					le.PutUint64(part, uint64(info.Size()))
					le.PutUint64(part[8:], info.Sys().(*syscall.Stat_t).Ino)
					hash := sha256.New()
					if _, err := io.CopyN(hash, io.NewSectionReader(file, 0, 4<<20), 4<<20); err != nil {
						return err
					}
					copy(part[16:48], hash.Sum(nil))
					fmt.Printf("DIRECT_LINUX %s bytes=%d mft=%d\n", role, info.Size(), le.Uint64(part[8:]))
				}
				return ctx.Err()
			})
			return beginErr
		})
		if err != nil {
			return false, err
		}
		flags, err := store.host.checkOuter(ctx, state, logMaxBytes)
		if err != nil || flags != 0 && flags != 128 {
			return false, fmt.Errorf("unsupported flags %x: %v", flags, err)
		}
		le.PutUint16(raw[90:], flags)
		err = withInstanceESP(ctx, state, target, false, func(root *os.Root) error {
			dir, err := espDirectory(root, false, "EFI", "CloudOS", "Instances", directPool, directID)
			if err != nil {
				return err
			}
			defer dir.Close()
			for index, name := range []string{"BCD", espManager} {
				data, err := readInstanceESPFile(dir, name)
				if err != nil {
					return err
				}
				digest := sha256.Sum256(data)
				copy(raw[128+index*32:], digest[:])
			}
			return nil
		})
		if err != nil {
			return false, err
		}
		digest := sha256.Sum256(raw[:])
		tx := fastboot.Transaction{ID: hex.EncodeToString(raw[8:24]), PoolID: directPool, InstanceID: directID, Token: token, ManifestSHA256: hex.EncodeToString(digest[:]), Phase: fastboot.Preparing}
		if err := fastboot.Start(directDir, tx); err != nil {
			return false, err
		}
		armed := false
		defer func() {
			if !armed {
				if current, err := fastboot.Read(directDir); err == nil {
					fastboot.Advance(directDir, tx.ID, current.Phase, fastboot.Hold)
				}
			}
		}()
		err = withInstanceESP(ctx, state, target, true, func(root *os.Root) error {
			parent, err := espDirectory(root, false, "EFI", "CloudOS")
			if err != nil {
				return err
			}
			defer parent.Close()
			dir, err := openESPDirectory(parent, "DirectLab", true)
			if err != nil {
				return err
			}
			defer dir.Close()
			if err := publishESPAsset(ctx, parent, dir, "direct.efi", image); err != nil {
				return err
			}
			return publishESPAsset(ctx, parent, dir, "permit.bin", raw[:])
		})
		if err != nil {
			return false, err
		}
		if err := store.host.recheck(ctx, state); err != nil {
			return false, err
		}
		option := instanceEFIOption(state.disk.table.parts[0], `\EFI\CloudOS\DirectLab\direct.efi`)
		_, path, ok := takeEFIText(option[6:])
		if !ok {
			return false, errors.New("invalid entry")
		}
		option = append(append(option[:6:6], encodeEFI("CloudOS EFI Direct Lab\x00")...), path...)
		if err := firmware.createBootEntry(0x7e17, option); err != nil {
			return false, err
		}
		if got, err := firmware.read("Boot7E17"); err != nil || !bytes.Equal(got, option) {
			return false, fmt.Errorf("entry readback: %v", err)
		}
		ticket := append([]byte{1}, digest[:]...)
		if err := firmware.createVendor(directTicket, directVendor, ticket); err != nil {
			return false, err
		}
		if got, err := directVariable(); err != nil || !bytes.Equal(got, ticket) {
			return false, fmt.Errorf("ticket readback: %v", err)
		}
		if err := store.host.recheck(ctx, state); err != nil {
			return false, err
		}
		if err := fastboot.Advance(directDir, tx.ID, fastboot.Preparing, fastboot.Ready); err != nil {
			return false, err
		}
		if err := firmware.createNext(0x7e17); err != nil {
			return false, err
		}
		got, err := firmware.read("BootNext")
		if err != nil || !bytes.Equal(got, []byte{0x17, 0x7e}) {
			return false, fmt.Errorf("BootNext readback: %v", err)
		}
		armed = true
		fmt.Printf("DIRECT_LINUX BootNext=7E17 digest=%x\n", digest)
		return true, nil
	})
	return err
}
