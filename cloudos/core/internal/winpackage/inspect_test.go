package winpackage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"
)

const testINF = `[Version]
Signature="$Windows NT$"
Class=SCSIAdapter
CatalogFile.NTamd64=CloudOSLayerDisk.cat ; comment

[Manufacturer]
%Provider%=Models,NTamd64

[Models.NTamd64]
%Device%=Install,ACPI\CLOS0001

[Install.NTamd64]
CopyFiles=@CloudOSLayerDisk.sys

[DestinationDirs]
DefaultDestDir=12

[Install.NTamd64.Services]
AddService=%Service%,0x00000002,ServiceInstall

[ServiceInstall]
ServiceType=1
StartType=0x0
ErrorControl=1
ServiceBinary=%12%\CloudOSLayerDisk.sys
AddReg=ServiceParameters

[ServiceParameters]
HKR,"Parameters","HandoffPartition",0x0,""

[Strings]
Provider="云桌面; 驱动"
Device="存储""驱动"
Service="CloudOSLayerDisk"
`

func testDriver() []byte {
	data := make([]byte, 0x400)
	put16 := func(offset int, value uint16) { binary.LittleEndian.PutUint16(data[offset:], value) }
	put32 := func(offset int, value uint32) { binary.LittleEndian.PutUint32(data[offset:], value) }
	copy(data, "MZ")
	put32(0x3c, 0x80)
	copy(data[0x80:], "PE\x00\x00")
	put16(0x84, 0x8664)
	put16(0x86, 1)
	put16(0x94, 0xf0)
	put16(0x96, 0x22)
	put16(0x98, 0x20b)
	put32(0xa8, 0x1000)
	put32(0xb8, 0x1000)
	put32(0xbc, 0x200)
	put32(0xd0, 0x2000)
	put32(0xd4, 0x200)
	put16(0xdc, 1)
	put32(0x104, 16)
	copy(data[0x188:], ".text")
	put32(0x190, 3)
	put32(0x194, 0x1000)
	put32(0x198, 0x200)
	put32(0x19c, 0x200)
	put32(0x1ac, 0x60000020)
	copy(data[0x200:], []byte{0x31, 0xc0, 0xc3})
	return data
}

func writeFixture(t *testing.T, root, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func testPackage(t *testing.T, inf, driver []byte) (string, []FileReport) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var manifest []FileReport
	for _, item := range []struct {
		name string
		data []byte
	}{
		{"CloudOSLayerDisk.inf", inf},
		{"CloudOSLayerDisk.sys", driver},
		{"CloudOSLayerDisk.cat", []byte("unsigned catalog fixture")},
	} {
		writeFixture(t, root, item.name, item.data)
		manifest = append(manifest, FileReport{Name: item.name, SHA256: fmt.Sprintf("%x", sha256.Sum256(item.data))})
	}
	return root, manifest
}

func encodeUTF16LE(source string) []byte {
	data := []byte{0xff, 0xfe}
	for _, unit := range utf16.Encode([]rune(source)) {
		data = binary.LittleEndian.AppendUint16(data, unit)
	}
	return data
}

func TestInspectStructureAndManifest(t *testing.T) {
	for name, inf := range map[string][]byte{
		"UTF8 Chinese":    []byte(testINF),
		"UTF8 BOM":        append([]byte{0xef, 0xbb, 0xbf}, []byte(testINF)...),
		"UTF16LE Chinese": encodeUTF16LE(strings.ReplaceAll(testINF, "\n", "\r\n")),
		"UTF16BE Chinese": func() []byte {
			data := encodeUTF16LE(testINF)
			for offset := 0; offset < len(data); offset += 2 {
				data[offset], data[offset+1] = data[offset+1], data[offset]
			}
			return data
		}(),
		"generic sections": []byte(strings.NewReplacer(
			"CatalogFile.NTamd64", "CatalogFile", "Install.NTamd64", "Install.NT",
			"Models,NTamd64", "Models,NTamd64.10.0...17763", "[Models.NTamd64]", "[Models.NTamd64.10.0...17763]",
			"DefaultDestDir=12", "DefaultDestDir=13", "%12%", "%13%",
		).Replace(testINF)),
		"named copy list": []byte(strings.NewReplacer(
			"CopyFiles=@CloudOSLayerDisk.sys", "CopyFiles=DriverCopy\n\n[DriverCopy]\nCloudOSLayerDisk.sys",
			"DefaultDestDir=12", "DriverCopy=12",
		).Replace(testINF)),
		"decorated source disk": []byte(testINF + "\n[SourceDisksFiles.amd64]\nCloudOSLayerDisk.sys=1\n[SourceDisksNames.amd64]\n1=%Provider%\n"),
	} {
		t.Run(name, func(t *testing.T) {
			root, manifest := testPackage(t, inf, testDriver())
			report, err := Inspect(context.Background(), root)
			if err != nil || !report.StructureValid || report.SignatureVerified || !reflect.DeepEqual(report.Files, manifest) {
				t.Fatalf("Inspect = %+v, %v; want structural success, no signature, files %+v", report, err, manifest)
			}
			if report.Status != StatusSignatureUnavailable && (runtime.GOOS != "windows" || report.Status != StatusSignatureRejected) {
				t.Fatalf("unsigned catalog status = %q (%s)", report.Status, report.Reason)
			}
		})
	}
}

func TestInspectRejectsMalformedINF(t *testing.T) {
	for name, inf := range map[string][]byte{
		"wrong catalog":       []byte(strings.Replace(testINF, "CloudOSLayerDisk.cat", "Other.cat", 1)),
		"catalog in comment":  []byte(strings.Replace(testINF, "CatalogFile.NTamd64", "; CatalogFile.NTamd64", 1)),
		"wrong architecture":  []byte(strings.ReplaceAll(testINF, "NTamd64", "NTarm64")),
		"wrong storage class": []byte(strings.Replace(testINF, "Class=SCSIAdapter", "Class=Net", 1)),
		"compatible ID only":  []byte(strings.Replace(testINF, `ACPI\CLOS0001`, `ACPI\OTHER,ACPI\CLOS0001`, 1)),
		"dead service":        []byte(strings.Replace(testINF, ",ServiceInstall", ",OtherInstall", 1)),
		"wrong service":       []byte(strings.Replace(testINF, `Service="CloudOSLayerDisk"`, `Service="Other"`, 1)),
		"unassociated":        []byte(strings.Replace(testINF, "0x00000002", "0", 1)),
		"non-kernel":          []byte(strings.Replace(testINF, "ServiceType=1", "ServiceType=2", 1)),
		"demand start":        []byte(strings.Replace(testINF, "StartType=0x0", "StartType=3", 1)),
		"duplicate start":     []byte(strings.Replace(testINF, "StartType=0x0", "StartType=0x0\nStartType=3", 1)),
		"wrong binary":        []byte(strings.Replace(testINF, `%12%\CloudOSLayerDisk.sys`, `%12%\Other.sys`, 1)),
		"overridden start":    []byte(strings.Replace(testINF, "[ServiceParameters]", "[ServiceParameters]\nHKR,,Start,0x10001,3", 1)),
		"wrong copy dir":      []byte(strings.Replace(testINF, "DefaultDestDir=12", "DefaultDestDir=13", 1)),
		"wrong copied file":   []byte(strings.Replace(testINF, "@CloudOSLayerDisk.sys", "@Other.sys", 1)),
		"replace-only copy": []byte(strings.Replace(testINF, "CopyFiles=@CloudOSLayerDisk.sys",
			"CopyFiles=DriverCopy\n[DriverCopy]\nCloudOSLayerDisk.sys,,,0x400", 1)),
		"wrong registry":      []byte(strings.Replace(testINF, `HKR,"Parameters"`, `HKLM,"Parameters"`, 1)),
		"registry key only":   []byte(strings.Replace(testINF, `"HandoffPartition",0x0`, `"HandoffPartition",0x10`, 1)),
		"unreferenced key":    []byte(strings.Replace(testINF, "AddReg=ServiceParameters", "; AddReg=ServiceParameters", 1)),
		"localized override":  []byte(testINF + "\n[Strings.0804]\nService=Other\n"),
		"source subdirectory": []byte(testINF + "\n[SourceDisksFiles.amd64]\nCloudOSLayerDisk.sys=1,nested\n"),
		"missing source disk": []byte(testINF + "\n[SourceDisksFiles.amd64]\nCloudOSLayerDisk.sys=1\n"),
		"odd UTF16":           append(encodeUTF16LE(testINF), 0x00),
		"broken surrogate":    append(encodeUTF16LE(testINF), 0x00, 0xd8),
		"interior NUL":        []byte(testINF + "\x00"),
	} {
		t.Run(name, func(t *testing.T) {
			root, manifest := testPackage(t, inf, testDriver())
			report, err := inspect(context.Background(), root, func(context.Context, packageFiles) error {
				t.Fatal("signature check called for malformed INF")
				return nil
			})
			if err != nil || report.Status != StatusInvalid || report.StructureValid || report.SignatureVerified || !reflect.DeepEqual(report.Files, manifest) {
				t.Fatalf("Inspect = %+v, %v; want invalid with its byte manifest", report, err)
			}
		})
	}
}

func TestInspectRejectsMalformedPE(t *testing.T) {
	for name, patch := range map[string]func([]byte) []byte{
		"truncated MZ":         func(data []byte) []byte { return data[:2] },
		"truncated PE":         func(data []byte) []byte { return data[:0x9a] },
		"truncated section":    func(data []byte) []byte { return data[:len(data)-1] },
		"missing DOS header":   func(data []byte) []byte { data[0] = 0; return data },
		"wrong machine":        func(data []byte) []byte { data[0x85] = 0x01; return data },
		"wrong subsystem":      func(data []byte) []byte { data[0xdc] = 10; return data },
		"wrong optional magic": func(data []byte) []byte { data[0x98] = 0x0b; data[0x99] = 0x01; return data },
		"no section":           func(data []byte) []byte { data[0x86] = 0; return data },
		"no entry point":       func(data []byte) []byte { data[0xa9] = 0; return data },
		"non-executable entry": func(data []byte) []byte { data[0x1af] = 0x40; return data },
		"overlapping section": func(data []byte) []byte {
			data[0x86] = 2
			copy(data[0x1b0:0x1d8], data[0x188:0x1b0])
			return data
		},
		"truncated certificate": func(data []byte) []byte {
			binary.LittleEndian.PutUint32(data[0x128:], uint32(len(data)))
			binary.LittleEndian.PutUint32(data[0x12c:], 16)
			return data
		},
		"overflowing raw range": func(data []byte) []byte {
			binary.LittleEndian.PutUint32(data[0x19c:], 0xfffffe00)
			return data
		},
	} {
		t.Run(name, func(t *testing.T) {
			root, _ := testPackage(t, []byte(testINF), patch(testDriver()))
			report, err := Inspect(context.Background(), root)
			if err != nil || report.Status != StatusInvalid || report.StructureValid || report.SignatureVerified {
				t.Fatalf("Inspect = %+v, %v; want invalid", report, err)
			}
		})
	}
}

func TestInspectRejectsUnsafeEntries(t *testing.T) {
	for name, replace := range map[string]func(*testing.T, string){
		"empty": func(t *testing.T, path string) {
			writeFixture(t, filepath.Dir(path), filepath.Base(path), nil)
		},
		"directory": func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"hard link": func(t *testing.T, path string) {
			other := filepath.Join(t.TempDir(), "other.cat")
			writeFixture(t, filepath.Dir(other), filepath.Base(other), []byte("hard-linked bytes"))
			if err := os.Link(other, path); err != nil {
				t.Fatal(err)
			}
		},
		"symlink": func(t *testing.T, path string) {
			other := filepath.Join(t.TempDir(), "other.cat")
			writeFixture(t, filepath.Dir(other), filepath.Base(other), []byte("symlinked bytes"))
			if err := os.Symlink(other, path); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink privilege unavailable: %v", err)
				}
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			root, _ := testPackage(t, []byte(testINF), testDriver())
			path := filepath.Join(root, "CloudOSLayerDisk.cat")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			replace(t, path)
			report, err := Inspect(context.Background(), root)
			if err != nil || report.Status != StatusInvalid || report.StructureValid || report.SignatureVerified || len(report.Files) != 2 {
				t.Fatalf("Inspect = %+v, %v; want invalid with two safely read files", report, err)
			}
		})
	}
}

func TestInspectMissingAndErrors(t *testing.T) {
	missing, err := Inspect(context.Background(), filepath.Join(t.TempDir(), "absent"))
	if err != nil || missing.Status != StatusMissing || missing.SignatureVerified || len(missing.Files) != 0 {
		t.Fatalf("Inspect missing directory = %+v, %v", missing, err)
	}
	root, _ := testPackage(t, []byte(testINF), testDriver())
	if err := os.Remove(filepath.Join(root, "CloudOSLayerDisk.cat")); err != nil {
		t.Fatal(err)
	}
	report, err := Inspect(context.Background(), root)
	if err != nil || report.Status != StatusMissing || report.StructureValid || report.SignatureVerified || len(report.Files) != 2 {
		t.Fatalf("Inspect missing = %+v, %v", report, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	report, err = Inspect(ctx, root)
	if !errors.Is(err, context.Canceled) || report.Status != StatusInspectionError || report.SignatureVerified {
		t.Fatalf("Inspect canceled = %+v, %v", report, err)
	}
}

func TestInspectRejectsLinkedParentDirectory(t *testing.T) {
	root, _ := testPackage(t, []byte(testINF), testDriver())
	link := filepath.Join(t.TempDir(), "linked-parent")
	if err := os.Symlink(filepath.Dir(root), link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink privilege unavailable: %v", err)
		}
		t.Fatal(err)
	}
	report, err := Inspect(context.Background(), filepath.Join(link, filepath.Base(root)))
	if err != nil || report.Status != StatusInvalid || report.SignatureVerified {
		t.Fatalf("Inspect linked ancestor = %+v, %v", report, err)
	}
}

func TestInspectDoesNotTrustStamp(t *testing.T) {
	root, _ := testPackage(t, []byte(testINF), testDriver())
	writeFixture(t, root, "verified.json", []byte(`{"signature_verified":true}`))
	report, err := Inspect(context.Background(), root)
	if err != nil || report.Status != StatusInvalid || report.StructureValid || report.SignatureVerified {
		t.Fatalf("Inspect stamped = %+v, %v; want rejection of extra files", report, err)
	}
}

func TestInspectSignatureOutcomes(t *testing.T) {
	checkError := errors.New("unexpected I/O failure")
	for _, test := range []struct {
		name   string
		result error
		status Status
		retErr error
	}{
		{"both members verified", nil, StatusSignatureVerified, nil},
		{"no verifier", errSignatureUnavailable, StatusSignatureUnavailable, nil},
		{"rejected", errSignatureRejected, StatusSignatureRejected, nil},
		{"operational error", checkError, StatusInspectionError, checkError},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, manifest := testPackage(t, []byte(testINF), testDriver())
			report, err := inspect(context.Background(), root, func(context.Context, packageFiles) error {
				return test.result
			})
			if !errors.Is(err, test.retErr) || report.Status != test.status || !report.StructureValid ||
				report.SignatureVerified != (test.status == StatusSignatureVerified) || !reflect.DeepEqual(report.Files, manifest) {
				t.Fatalf("Inspect = %+v, %v; want %s, %v", report, err, test.status, test.retErr)
			}
		})
	}
}

func TestInspectRejectsChangesDuringVerification(t *testing.T) {
	root, _ := testPackage(t, []byte(testINF), testDriver())
	report, err := inspect(context.Background(), root, func(_ context.Context, files packageFiles) error {
		if !bytes.Equal(files[1], testDriver()) {
			t.Fatal("verifier did not receive inspected driver bytes")
		}
		altered := testDriver()
		altered[len(altered)-1] = 1
		writeFixture(t, root, "CloudOSLayerDisk.sys", altered)
		return nil
	})
	if err != nil || report.Status != StatusInvalid || report.StructureValid || report.SignatureVerified {
		t.Fatalf("Inspect changed files = %+v, %v; want invalid", report, err)
	}
}
