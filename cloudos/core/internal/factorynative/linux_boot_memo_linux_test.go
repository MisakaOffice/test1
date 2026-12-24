package factorynative

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/linuxboot"
	"clouddesktop/cloudos/core/internal/linuxbundle"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

func TestRememberImportedLinuxFilesCoversEveryPublishedFile(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("memo file must be root owned")
	}
	ctx := t.Context()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	part, fsid := "12345678-0000-4000-8000-111111111111", "12345678-0000-4000-8000-222222222222"
	var inputs []linuxbundle.Input
	for _, kind := range []string{"kernel", "initrd", "root.ext4"} {
		inputs = append(inputs, linuxbundle.Input{Slot: "V0", Kind: kind, Size: 3, Reader: strings.NewReader("abc")})
	}
	var buf bytes.Buffer
	info, err := linuxbundle.Pack(ctx, &buf, linuxbundle.QCOW2, linuxbundle.Release{SystemID: "ubuntu", LineageID: strings.Repeat("a", 32), Revision: 1}, inputs)
	if err != nil {
		t.Fatal(err)
	}
	row, err := linuxstore.Import(ctx, root, part, fsid, "Ubuntu", bytes.NewReader(buf.Bytes()), int64(buf.Len()), info.Digest, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if err := RememberImportedLinuxFiles(root, nil, part, fsid, row.InstanceID, "v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Lstat(linuxBootMemoName); !os.IsNotExist(err) {
		t.Fatal("memo written for a slot that was not imported")
	}
	if err := RememberImportedLinuxFiles(root, nil, part, fsid, row.InstanceID); err != nil {
		t.Fatal(err)
	}
	memo := openLinuxBootMemo(root, part+"/"+fsid)
	for _, member := range row.Members {
		stat, err := os.Stat(dir + "/" + row.InstanceID + "/v0/" + member.Kind)
		if err != nil {
			t.Fatal(err)
		}
		receipt := linuxboot.FileReceipt{Size: member.Size, SHA256: member.SHA256}
		if !memo.Known("/cloudos-linux/"+row.InstanceID+"/v0/"+member.Kind, receipt, stat) {
			t.Fatalf("imported %s not remembered", member.Kind)
		}
	}
}

func TestLinuxBootMemoSkipsOnlyUnchangedVerifiedFiles(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("memo file must be root owned")
	}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	content := []byte("kernel image")
	sum := sha256.Sum256(content)
	receipt := linuxboot.FileReceipt{Size: int64(len(content)), SHA256: hex.EncodeToString(sum[:])}
	if err := os.WriteFile(dir+"/kernel", content, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir + "/kernel")
	if err != nil {
		t.Fatal(err)
	}
	memo := openLinuxBootMemo(root, "pool-a")
	if memo.Known("k", receipt, info) {
		t.Fatal("fresh memo claimed a verified file")
	}
	memo.Remember("k", receipt, info, info)
	if err := memo.save(); err != nil {
		t.Fatal(err)
	}
	reopened := openLinuxBootMemo(root, "pool-a")
	if !reopened.Known("k", receipt, info) {
		t.Fatal("saved memo did not recognize unchanged file")
	}
	if openLinuxBootMemo(root, "pool-b").Known("k", receipt, info) {
		t.Fatal("memo crossed pools")
	}
	other := receipt
	other.SHA256 = hex.EncodeToString(make([]byte, 32))
	if reopened.Known("k", other, info) {
		t.Fatal("memo ignored registered digest")
	}
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(dir+"/kernel", []byte("kernel imagf"), 0600); err != nil {
		t.Fatal(err)
	}
	changed, err := os.Stat(dir + "/kernel")
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Known("k", receipt, changed) {
		t.Fatal("memo accepted rewritten file")
	}
	fresh := openLinuxBootMemo(root, "pool-a")
	fresh.Remember("k2", receipt, info, changed)
	if fresh.added {
		t.Fatal("memo recorded a file that changed while hashing")
	}
	if err := os.WriteFile(dir+"/"+linuxBootMemoName, []byte("short"), 0600); err != nil {
		t.Fatal(err)
	}
	if openLinuxBootMemo(root, "pool-a").Known("k", receipt, info) {
		t.Fatal("corrupt memo was trusted")
	}
}
