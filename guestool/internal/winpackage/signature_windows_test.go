package winpackage

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
)

func TestWindowsFileIdentityIsReadFromNeutralVersionInfo(t *testing.T) {
	system := windowsDirectory("GetSystemDirectoryW")
	cli := filepath.Join(system, "cmd.exe")
	if !hasOriginalFilename(system, cli, "Cmd.Exe") {
		t.Fatal("could not read the original filename of Windows cmd.exe")
	}
	if hasOriginalFilename(system, cli, "SignTool.exe") {
		t.Fatal("cmd.exe confused with SignTool.exe")
	}
}

func TestSignToolRejectsFailureAndWarning(t *testing.T) {
	system := windowsDirectory("GetSystemDirectoryW")
	cli := filepath.Join(system, "cmd.exe")
	for code, command := range []string{"exit 0", "exit 1", "exit 2", "exit 3"} {
		err := runSignTool(context.Background(), cli, system, "/d", "/c", command)
		switch code {
		case 0:
			if err != nil {
				t.Fatal(err)
			}
		case 1, 2:
			if !errors.Is(err, errSignatureRejected) {
				t.Fatalf("exit %d: %v", code, err)
			}
		case 3:
			if !errors.Is(err, errSignatureUnavailable) {
				t.Fatalf("exit %d: %v", code, err)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := runSignTool(ctx, cli, system, "/d", "/c", "exit 0"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled verifier: %v", err)
	}
	if err := runSignTool(context.Background(), "cmd.exe", system, "/d", "/c", "exit 0"); !errors.Is(err, errSignatureUnavailable) {
		t.Fatalf("relative verifier: %v", err)
	}
	if err := runSignTool(context.Background(), filepath.Join(t.TempDir(), "absent.exe"), system); !errors.Is(err, errSignatureUnavailable) {
		t.Fatalf("missing verifier: %v", err)
	} else {
		var runErr *os.PathError
		var execErr *exec.Error
		if !errors.As(err, &runErr) && !errors.As(err, &execErr) {
			t.Fatalf("missing verifier did not preserve start error: %v", err)
		}
	}
}

func TestSignatureStageUsesLocalReadLockedFiles(t *testing.T) {
	stage, err := newSignatureStage()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(stage)
	path := filepath.Join(stage, catName)
	file, err := stagePackageFile(path, []byte("original catalog bytes"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := os.WriteFile(path, []byte("changed bytes"), 0o600); err == nil {
		t.Fatal("staged bytes could be modified while read locked")
	}
}

func TestStageRejectsPathWithoutLocalACLVolume(t *testing.T) {
	for _, path := range []string{`relative`, `\\remote\share\not-a-volume`} {
		if volumeSupportsACLs(path) {
			t.Errorf("invalid or remote staging volume accepted: %s", path)
		}
	}
}

func TestVerifyCatalogInvokesBothMembers(t *testing.T) {
	files := packageFiles{[]byte(testINF), testDriver(), []byte("catalog bytes")}
	for _, rejectSYS := range []bool{false, true} {
		stage := t.TempDir()
		var calls [][]string
		var checkedCatalog string
		err := verifyCatalog(context.Background(), stage, files, func(path string, file *os.File) error {
			checkedCatalog = path
			if filepath.Base(path) != catName || file.Name() != path {
				t.Fatalf("checked catalog = %q (%q)", path, file.Name())
			}
			return nil
		}, func(_ context.Context, args ...string) error {
			calls = append(calls, args)
			for index, item := range packageEntries {
				data, err := os.ReadFile(filepath.Join(filepath.Dir(checkedCatalog), item.name))
				if err != nil || !bytes.Equal(data, files[index]) {
					t.Fatalf("staged %s: match=%t, %v", item.name, bytes.Equal(data, files[index]), err)
				}
			}
			if rejectSYS && filepath.Base(args[len(args)-1]) == sysName {
				return errSignatureRejected
			}
			return nil
		})
		if rejectSYS && !errors.Is(err, errSignatureRejected) || !rejectSYS && err != nil {
			t.Fatalf("rejectSYS=%t: verifyCatalog error %v", rejectSYS, err)
		}
		want := [][]string{
			{"verify", "/kp", "/c", checkedCatalog, filepath.Join(filepath.Dir(checkedCatalog), infName)},
			{"verify", "/kp", "/c", checkedCatalog, filepath.Join(filepath.Dir(checkedCatalog), sysName)},
		}
		if checkedCatalog == "" || !reflect.DeepEqual(calls, want) {
			t.Fatalf("verifyCatalog commands = %q; want %q", calls, want)
		}
	}
}

func TestMicrosoftTrustRejectsUnsignedCatalog(t *testing.T) {
	path := filepath.Join(t.TempDir(), catName)
	writeFixture(t, filepath.Dir(path), catName, []byte("not Microsoft signed"))
	file, err := lockedRegularFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := verifyMicrosoftSignature(windowsDirectory("GetSystemDirectoryW"), path, file, catalogPublisher); !errors.Is(err, errSignatureRejected) {
		t.Fatalf("verifyMicrosoftSignature = %v; want signature rejection", err)
	}
}

func TestMicrosoftTrustRecognizesInstalledMicrosoftCatalog(t *testing.T) {
	store := filepath.Join(systemPath, "DriverStore", "FileRepository")
	dirs, err := os.ReadDir(store)
	if err != nil {
		t.Skipf("Windows driver store unavailable: %v", err)
	}
	checked := 0
	var lastErr error
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		base := filepath.Join(store, dir.Name())
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if filepath.Ext(entry.Name()) != ".cat" || checked == 16 {
				continue
			}
			path := filepath.Join(base, entry.Name())
			file, err := lockedRegularFile(path)
			if err != nil {
				continue
			}
			checked++
			lastErr = verifyMicrosoftSignature(systemPath, path, file, catalogPublisher)
			file.Close()
			if lastErr == nil {
				t.Logf("validated Windows system catalog %s", entry.Name())
				return
			}
		}
		if checked == 16 {
			break
		}
	}
	t.Skipf("no qualifying locally cached Microsoft catalog among %d candidates: %v", checked, lastErr)
}

func TestInspectRejectsWindowsJunction(t *testing.T) {
	root, _ := testPackage(t, []byte(testINF), testDriver())
	junction := filepath.Join(t.TempDir(), "linked-package")
	cli := filepath.Join(windowsDirectory("GetSystemDirectoryW"), "cmd.exe")
	output, err := exec.Command(cli, "/d", "/c", "mklink", "/j", junction, root).CombinedOutput()
	if err != nil {
		t.Skipf("filesystem does not support directory junctions: %v (%s)", err, output)
	}
	defer os.Remove(junction)
	report, err := Inspect(context.Background(), junction)
	if err != nil || report.Status != StatusInvalid || report.SignatureVerified {
		t.Fatalf("Inspect junction = %+v, %v", report, err)
	}
}

func TestInspectIgnoresPathSuppliedSignTool(t *testing.T) {
	root, _ := testPackage(t, []byte(testINF), testDriver())
	rogueDir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, rogueDir, "signtool.exe", data)
	t.Setenv("PATH", rogueDir)
	t.Setenv("ProgramFiles", rogueDir)
	t.Setenv("ProgramFiles(x86)", rogueDir)
	report, err := Inspect(context.Background(), root)
	if err != nil || !report.StructureValid || report.SignatureVerified ||
		report.Status != StatusSignatureUnavailable && report.Status != StatusSignatureRejected {
		t.Fatalf("Inspect with PATH-supplied tool = %+v, %v", report, err)
	}
}
