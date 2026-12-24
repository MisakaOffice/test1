package linuxstore

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/linuxbundle"
)

func TestImportRequiresApprovedDigestAndPublishesCompleteSlots(t *testing.T) {
	pool, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var data bytes.Buffer
	var inputs []linuxbundle.Input
	for _, kind := range []string{"kernel", "initrd", "root.ext4"} {
		body := []byte(strings.Repeat(kind, 100))
		inputs = append(inputs, linuxbundle.Input{Slot: "V0", Kind: kind, Size: int64(len(body)), Reader: bytes.NewReader(body)})
	}
	info, err := linuxbundle.Pack(t.Context(), &data, linuxbundle.QCOW2, linuxbundle.Release{SystemID: "debian", LineageID: strings.Repeat("c", 32), Revision: 1}, inputs)
	if err != nil {
		t.Fatal(err)
	}
	source := bytes.NewReader(data.Bytes())
	part := "45e16bcb-3333-4111-9a11-100000000001"
	fsid := "45e16bcb-3333-4111-9a11-100000000002"
	add := func(ctx context.Context, digest [32]byte) (Row, error) {
		return Import(ctx, pool, part, fsid, "Debian 实例", source, source.Size(), digest, 1<<30)
	}
	if _, err = add(t.Context(), [32]byte{1}); err == nil {
		t.Fatal("accepted wrong digest")
	}
	rows, err := List(pool)
	if err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	row, err := add(t.Context(), info.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if row.DefaultSlot != "v0" || len(row.Members) != 3 || row.SystemID != "debian" {
		t.Fatal(row)
	}
	read, err := Get(pool, row.InstanceID)
	if err != nil || read.BundleSHA256 != row.BundleSHA256 {
		t.Fatal(read, err)
	}
	if _, err := Get(pool, "../"+row.InstanceID); err == nil {
		t.Fatal("unsafe identifier")
	}
	rows, err = List(pool)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	second, err := add(t.Context(), info.Digest)
	if err != nil || second.InstanceID == row.InstanceID {
		t.Fatal(second, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := add(ctx, info.Digest); err == nil {
		t.Fatal("ignored cancellation")
	}
	if _, err := Import(t.Context(), pool, part, fsid, "Debian", source, source.Size(), info.Digest, 1); err == nil {
		t.Fatal("ignored capacity limit")
	}
}
