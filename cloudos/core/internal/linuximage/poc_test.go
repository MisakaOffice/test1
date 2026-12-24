package linuximage

import (
	"bytes"
	"strings"
	"testing"
)

func TestEvidenceRequiresExactInstanceAndShutdown(t *testing.T) {
	config := bootConfig{Phase: "boot", Instance: "beta", Mode: "restore", Token: strings.Repeat("a", 32), Previous: "missing", Next: "beta-one"}
	good := "other output\r\nLINUXIMAGE_ROOT beta mode=restore previous=missing next=beta-one\r\nLINUXIMAGE_OK " + config.Token + " boot beta\r\n[4.02] reboot: Power down\r\n"
	if err := checkEvidence(config, []byte(good)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{strings.ReplaceAll(good, "beta", "alpha"), strings.ReplaceAll(good, "restore", "persist"), strings.ReplaceAll(good, " mode=restore", ""), strings.ReplaceAll(good, "missing", "alpha-one"), strings.ReplaceAll(good, config.Token, "stale"), good + good, strings.Split(good, "LINUXIMAGE_OK")[0]} {
		if err := checkEvidence(config, []byte(bad)); err == nil {
			t.Fatalf("accepted invalid evidence: %q", bad)
		}
	}
}

func TestCPIORejectsUnsafeOrDuplicatePaths(t *testing.T) {
	var data bytes.Buffer
	archive := newArchive(&data)
	if err := archive.add("init", 0100755, []byte("example")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"init", "../init", "/init", "a/../init", "a\\evil", "TRAILER!!!"} {
		if err := archive.add(name, 0100755, nil); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	if err := archive.close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data.Bytes(), []byte("070701")) || !bytes.Contains(data.Bytes(), []byte("TRAILER!!!")) || len(data.Bytes())%4 != 0 {
		t.Fatal("invalid newc output")
	}
}

func TestAuditRequiresIdenticalBaselinesAtPreparationAndAudit(t *testing.T) {
	base := strings.Repeat("a", 64)
	lines := base + "  /host/lower.ext4\n" + base + "  /host/instances/alpha/root.ext4\n" + base + "  /host/instances/beta/root.ext4\n"
	if got, err := auditDigest([]byte(lines)); err != nil || got != base {
		t.Fatalf("audit digest=%q err=%v", got, err)
	}
	for _, invalid := range []string{strings.Replace(lines, base, strings.Repeat("b", 64), 1), strings.TrimSuffix(lines, base+"  /host/instances/beta/root.ext4\n"), lines + lines} {
		if _, err := auditDigest([]byte(invalid)); err == nil {
			t.Fatalf("accepted inconsistent baseline: %q", invalid)
		}
	}
}

func TestWrongHostEvidenceMustFailBeforeEnteringRoot(t *testing.T) {
	good := []byte("LINUXIMAGE_DENIED nonce host-PARTUUID-absent-or-ambiguous\r\n[3.52] reboot: Power down\r\n")
	config := bootConfig{Phase: "deny", Instance: "alpha", Token: "nonce"}
	if err := checkEvidence(config, good); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range [][]byte{bytes.ReplaceAll(good, []byte("nonce"), []byte("stale")), append(bytes.Clone(good), []byte("LINUXIMAGE_ROOT alpha\n")...), bytes.Split(good, []byte("\r\n"))[0]} {
		if err := checkEvidence(config, invalid); err == nil {
			t.Fatalf("accepted invalid wrong-host evidence: %q", invalid)
		}
	}
}
