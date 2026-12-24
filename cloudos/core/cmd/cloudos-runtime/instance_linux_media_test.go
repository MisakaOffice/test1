package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/linuxbundle"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

func TestLinuxMediaApprovalGate(t *testing.T) {
	var bundle bytes.Buffer
	inputs := []linuxbundle.Input{}
	for _, kind := range []string{"kernel", "initrd", "root.ext4"} {
		inputs = append(inputs, linuxbundle.Input{Slot: "V0", Kind: kind, Size: 3, Reader: strings.NewReader("abc")})
	}
	ctx := context.Background()
	info, err := linuxbundle.Pack(ctx, &bundle, linuxbundle.QCOW2, linuxbundle.Release{SystemID: "ubuntu", LineageID: strings.Repeat("a", 32), Revision: 1}, inputs)
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	pending, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Close()
	pool := linuxMediaPool{root: root, tickets: pending, part: "10325476-0001-1234-8888-123456789abc", fsid: "10325476-0002-1234-8888-123456789abc", available: 128}
	calls := 0
	withPool := func(_ context.Context, _ bool, use func(linuxMediaPool) error) error { calls++; return use(pool) }
	run := func(op, name, token string, data []byte) (any, bool, error) {
		return linuxMedia(ctx, op, "dev", "file", name, token, bytes.NewReader(data), int64(len(data)), withPool)
	}
	data := bundle.Bytes()
	bound, err := linuxbundle.QCOW2SizeBound(info.Manifest.Members)
	if err != nil || bound < int64(len(data)) || bound > 1<<20 {
		t.Fatal("small image has an invalid export budget", bound, err)
	}
	if _, yes, err := run("pool-preview", "name", "", []byte("unrelated raw content")); err != nil || yes || calls != 0 {
		t.Fatal(yes, err, calls)
	}
	bad := bytes.Clone(data)
	bad[8] = 1
	if _, yes, err := run("pool-preview", "name", "", bad); err == nil || !yes || calls != 0 {
		t.Fatal("damaged Linux fell through", yes, err)
	}
	windows := bytes.Clone(data)
	magicAt := bytes.Index(windows, []byte("CLDLNX01"))
	if magicAt < 0 {
		t.Fatal("missing Linux payload marker")
	}
	copy(windows[magicAt:], "CLOUDBND")
	if _, matched, err := run("pool-preview", "name", "", windows); matched || err != nil || calls != 0 {
		t.Fatal("Windows container was claimed", matched, err)
	}
	if _, _, err := run("pool-add", "name", strings.Repeat("0", 64), data); err == nil {
		t.Fatal("unissued ticket")
	}
	preview, yes, err := run("pool-preview", "name", "", data)
	if err != nil || !yes {
		t.Fatal(err)
	}
	token := preview.(map[string]any)["token"].(string)
	if rows, err := linuxstore.List(root); err != nil || len(rows) != 0 {
		t.Fatal("preview wrote instance", rows, err)
	}
	if _, _, err := run("pool-add", "changed", token, data); err == nil {
		t.Fatal("changed name approved")
	}
	pool.available = 8
	if _, _, err := run("pool-add", "name", token, data); err == nil {
		t.Fatal("insufficient space")
	}
	pool.available = 128
	result, _, err := run("pool-add", "name", token, data)
	if err != nil {
		t.Fatal(err)
	}
	row, err := linuxstore.Get(root, result.(map[string]string)["instanceId"])
	if err != nil || row.BundleSHA256 != info.HexDigest() {
		t.Fatal(row, err)
	}
	if _, _, err := run("pool-add", "name", token, data); err == nil {
		t.Fatal("ticket reused")
	}
}

func TestLinuxUpdatePreviewPinsManifestWithoutChangingSlot(t *testing.T) {
	ctx := t.Context()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var inputs []linuxbundle.Input
	var buf bytes.Buffer
	release := linuxbundle.Release{SystemID: "ubuntu", LineageID: strings.Repeat("a", 32), Revision: 1}
	pack := func(slot string) linuxbundle.Info {
		for _, kind := range []string{"kernel", "initrd", "root.ext4"} {
			inputs = append(inputs, linuxbundle.Input{Slot: slot, Kind: kind, Size: 3, Reader: strings.NewReader("abc")})
		}
		buf.Reset()
		info, err := linuxbundle.Pack(ctx, &buf, linuxbundle.QCOW2, release, inputs)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	base := pack("V0")
	row, err := linuxstore.Import(ctx, root, "12345678-0000-4000-8000-111111111111", "12345678-0000-4000-8000-222222222222", "Ubuntu", bytes.NewReader(buf.Bytes()), int64(buf.Len()), base.Digest, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := linuxUpdatePreview(root, row.InstanceID, base); err == nil {
		t.Fatal("accepted V0-only update")
	}
	release.Revision, release.ParentSHA256 = 2, base.HexDigest()
	update := pack("V1")
	preview, err := linuxUpdatePreview(root, row.InstanceID, update)
	if err != nil || preview["manifestSha256"] != update.HexDigest() || preview["bytes"] != int64(9) || preview["slot"] != "V1" {
		t.Fatal(preview, err)
	}
	update.Manifest.Release.LineageID = strings.Repeat("b", 32)
	if _, err := linuxUpdatePreview(root, row.InstanceID, update); err == nil {
		t.Fatal("accepted unrelated update")
	}
	if current, err := linuxstore.Get(root, row.InstanceID); err != nil || current.DefaultSlot != "v0" || current.BundleSHA256 != base.HexDigest() {
		t.Fatal(current, err)
	}
}

func TestLinuxMediaFreeSpace(t *testing.T) {
	if got, err := linuxMediaAvailable(100, 99, 1<<30); err != nil || got != 87<<30 {
		t.Fatal(got, err)
	}
	for _, bad := range [][3]uint64{{1, 2, 1}, {1, 1, 0}, {1 << 63, 1, 4096}} {
		if _, err := linuxMediaAvailable(bad[0], bad[1], bad[2]); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestLinuxMediaWinCacheSplitCapacity(t *testing.T) {
	var bundle bytes.Buffer
	// kernel=4B, initrd=4B, root.ext4=2048B
	inputs := []linuxbundle.Input{
		{Slot: "V0", Kind: "kernel", Size: 4, Reader: strings.NewReader("kern")},
		{Slot: "V0", Kind: "initrd", Size: 4, Reader: strings.NewReader("init")},
		{Slot: "V0", Kind: "root.ext4", Size: 2048, Reader: strings.NewReader(strings.Repeat("R", 2048))},
	}
	ctx := context.Background()
	_, err := linuxbundle.Pack(ctx, &bundle, linuxbundle.QCOW2, linuxbundle.Release{SystemID: "ubuntu", LineageID: strings.Repeat("c", 32), Revision: 1}, inputs)
	if err != nil {
		t.Fatal(err)
	}
	p3Dir := t.TempDir()
	cacheDir := t.TempDir()
	p3Root, err := os.OpenRoot(p3Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer p3Root.Close()
	cacheRoot, err := os.OpenRoot(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	defer cacheRoot.Close()
	tickets, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer tickets.Close()

	// P3 only has 32 bytes available (< 2048B root.ext4!), while WINCACHE has 1 MiB available!
	pool := linuxMediaPool{
		root:      p3Root,
		tickets:   tickets,
		poolDir:   p3Dir,
		part:      "10325476-0001-1234-8888-123456789abc",
		fsid:      "10325476-0002-1234-8888-123456789abc",
		available: 32,
		cache: &linuxstore.CachePool{
			Root:      cacheRoot,
			Dir:       cacheDir,
			PARTUUID:  "10325476-0004-1234-8888-123456789abc",
			Available: 1 << 20,
		},
	}
	withPool := func(_ context.Context, _ bool, use func(linuxMediaPool) error) error { return use(pool) }
	data := bundle.Bytes()
	preview, yes, err := linuxMedia(ctx, "pool-preview", "usb0", "ubuntu.qcow2", "Ubuntu WINCACHE", "", bytes.NewReader(data), int64(len(data)), withPool)
	if err != nil || !yes {
		t.Fatalf("preview failed: %v", err)
	}
	token := preview.(map[string]any)["token"].(string)
	added, _, err := linuxMedia(ctx, "pool-add", "usb0", "ubuntu.qcow2", "Ubuntu WINCACHE", token, bytes.NewReader(data), int64(len(data)), withPool)
	if err != nil {
		t.Fatalf("add failed: %v", err)
	}
	id := added.(map[string]string)["instanceId"]
	row, err := linuxstore.Get(p3Root, id)
	if err != nil || row.CachePARTUUID != pool.cache.PARTUUID {
		t.Fatalf("unexpected imported row: %+v err=%v", row, err)
	}
	if _, err := cacheRoot.Lstat("Linux-" + id + "/v0/root.ext4"); err != nil {
		t.Fatalf("expected root.ext4 on WINCACHE: %v", err)
	}
	if _, err := p3Root.Lstat(id + "/v0/root.ext4"); err == nil {
		t.Fatal("root.ext4 must not be on P3")
	}
}
