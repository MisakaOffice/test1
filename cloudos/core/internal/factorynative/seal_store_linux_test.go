package factorynative

import (
	"bytes"
	"os"
	"testing"
)

func TestFactorySystemsRequiresExactInstanceDescriptor(t *testing.T) {
	exact := instanceDirectoryDescriptor()
	if !bytes.Equal(exact, factorySystemsACLFixture(t)) {
		t.Fatal("the shared Systems descriptor differs from the migration fixture")
	}
	for _, descriptor := range [][]byte{exact, firstInstallDescriptor()} {
		if err := checkWindowsReadOnly(descriptor); err != nil {
			t.Fatalf("expected an otherwise valid Windows descriptor: %v", err)
		}
		_, err := factoryDirectoryDigest("/cache", exact, func(path string) ([]byte, error) {
			if path == "/cache/CloudOS/Systems" {
				return descriptor, nil
			}
			return firstInstallDescriptor(), nil
		})
		if (err == nil) != bytes.Equal(descriptor, exact) {
			t.Fatalf("unexpected Systems ACL verdict for %x: %v", descriptor, err)
		}
	}
}

func TestSealStoreDoesNotTrustLinksOrLooseModes(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("root-only seal ownership test using a temporary directory")
	}
	_, _, record := testSeal(t)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, _, err := readSeal(root); !os.IsNotExist(err) {
		t.Fatalf("missing seal: %v", err)
	}
	generation, err := publishSeal(root, record)
	if err != nil || !validSealGeneration(generation) {
		t.Fatalf("publishSeal: %q %v", generation, err)
	}
	if err := root.Link(sealName, "alias"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readSeal(root); err == nil {
		t.Fatal("accepted multiply linked seal")
	}
	if err := revokeSeal(root); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("alias", sealName); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readSeal(root); err == nil {
		t.Fatal("accepted symlink seal")
	}
	if _, err := publishSeal(root, record); err != nil {
		t.Fatalf("symlink was not safely replaced: %v", err)
	}
	if err := root.Chmod(sealName, 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readSeal(root); err == nil {
		t.Fatal("accepted non-private seal")
	}
	if err := revokeSeal(root); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readSeal(root); !os.IsNotExist(err) {
		t.Fatalf("revoked seal still readable: %v", err)
	}
}
