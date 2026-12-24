package factorynative

import (
	"context"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func TestIsolatedRegisteredVM(t *testing.T) {
	marker, err := os.ReadFile("/root/multios-trial-authorized")
	if err != nil || string(marker) != "private-cow\n" || os.Getenv("CLOUDOS_QA_OVERLAY") != "registered-trial" {
		t.Skip("only in the prepared offline QA overlay")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 9*time.Minute)
	defer cancel()
	media, err := os.Open("/dev/sr0")
	if err != nil {
		t.Fatal(err)
	}
	defer media.Close()
	source := imagebundle.Source{Reader: &opticalReadAhead{media: media, start: -1, buffer: make([]byte, 2<<20)}, Size: 5244498432}
	manifest, err := imagebundle.Preview(ctx, source, imagebundle.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var id string
	err = WithInstancePool(ctx, true, &manifest, func(catalog systemcatalog.Catalog, prepare InstancePreparation, note string) error {
		if prepare == nil {
			return fmt.Errorf("no independent cold template: %s", note)
		}
		inventory, err := catalog.Inventory()
		if err != nil {
			return err
		}
		for _, row := range inventory.Systems {
			if row.Name == "Isolated Windows LTSC QA" {
				id = row.InstanceID
				return nil
			}
		}
		instance, err := catalog.ImportPreparedWindowsBundle(ctx, source, manifest, "Isolated Windows LTSC QA", prepare)
		id = instance.InstanceID
		return err
	})
	if err != nil {
		if IsRecoverableCacheMessage(err.Error()) {
			guard, createErr := os.OpenFile("/root/multios-trial-repair-attempted", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if createErr == nil {
				if closeErr := guard.Close(); closeErr != nil {
					t.Fatal(closeErr)
				}
				receipt, repairErr := RunVersion(ctx, "baseline-repair")
				if repairErr != nil || receipt.Verification != "repair-handoff" {
					t.Fatalf("repair: %+v %v", receipt, repairErr)
				}
				if armErr := os.WriteFile("/root/multios-trial-arm", []byte("retry after repair\n"), 0600); armErr != nil {
					t.Fatal(armErr)
				}
				fmt.Println("QA_FACTORY_REPAIR_ONLY", receipt.BootNext)
				return
			}
		}
		t.Fatal(err)
	}
	fmt.Println("QA_INSTANCE", id)
	deployed, err := DeployInstanceBoot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("QA_REGISTERED", deployed)
	row, err := InspectInstance(ctx, id)
	if err != nil || row.BootState != "firmware-registered" {
		t.Fatalf("%s %s: %v", row.BootState, row.BootReason, err)
	}
	err = withInstancePoolSession(ctx, false, nil, func(catalog systemcatalog.Catalog, _ InstancePreparation, _ string, session *portableSession) error {
		if session == nil {
			return fmt.Errorf("missing factory session")
		}
		state := session.store.state
		binding := session.store.host.registered
		return catalog.WithBootFiles(id, func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
			target := InstanceBCDTarget{DiskGUID: binding.disk, ESPPartUUID: binding.esp, CachePartUUID: binding.cache, PoolID: pool, InstanceID: id}
			if err := verifyInstanceBootFiles(target, instance, files); err != nil {
				return err
			}
			if err := verifyInstanceESP(ctx, state, target, instance); err != nil {
				return err
			}
			return scheduleInstanceEFIStore(ctx, linuxEFI{}, state, target, deployed.FirmwareEntry)
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("QA_INSTANCE_NEXT", id)
}

type opticalReadAhead struct {
	media  *os.File
	start  int64
	buffer []byte
	valid  int
}

func (reader *opticalReadAhead) ReadAt(data []byte, offset int64) (int, error) {
	var total int
	for len(data) > 0 {
		if reader.start < 0 || offset < reader.start || offset >= reader.start+int64(reader.valid) {
			reader.start = offset / int64(len(reader.buffer)) * int64(len(reader.buffer))
			var err error
			reader.valid, err = reader.media.ReadAt(reader.buffer, reader.start)
			if err != nil && err != io.EOF {
				return total, err
			}
			if offset >= reader.start+int64(reader.valid) {
				return total, io.EOF
			}
		}
		count := copy(data, reader.buffer[offset-reader.start:reader.valid])
		total += count
		offset += int64(count)
		data = data[count:]
	}
	return total, nil
}
