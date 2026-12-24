package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
)

const healthyImportMediaCheck = `{"image-end-offset":196608,"total-clusters":16,"check-errors":0,"filename":"image.qcow2","format":"qcow2"}`

type importMediaStoreRunnerFunc func(context.Context, string, ...string) ([]byte, error)

func (run importMediaStoreRunnerFunc) Run(ctx context.Context, tool string, args ...string) ([]byte, error) {
	return run(ctx, tool, args...)
}

func TestImportMediaImagePublishesOnlyValidatedLocalCopy(t *testing.T) {
	systems := filepath.Join(t.TempDir(), "系统 库")
	image := importMediaStoreFixture(3)
	opener := openImportMediaStoreFixture(t, image)
	var usedPaths []string
	runner := importMediaStoreRunnerFunc(func(_ context.Context, tool string, args ...string) ([]byte, error) {
		if len(args) != 6 || tool != "qemu-img" || !reflect.DeepEqual(args[:5], []string{"check", "-f", "qcow2", "--output=json", "--"}) {
			t.Fatalf("unexpected validation command: %s %q", tool, args)
		}
		stagedPath := args[5]
		if filepath.Base(stagedPath) != "image.qcow2" || filepath.Dir(filepath.Dir(filepath.Dir(stagedPath))) != systems {
			t.Fatalf("validation did not use a staged copy under %q: %s", systems, stagedPath)
		}
		usedPaths = append(usedPaths, stagedPath)
		if data, err := os.ReadFile(stagedPath); err != nil || !bytes.Equal(data, image) {
			t.Fatalf("staged image bytes = %d, err = %v", len(data), err)
		}
		assertImportMediaSystems(t, systems, 0)
		return []byte(healthyImportMediaCheck), nil
	})

	record, err := importMediaImage(context.Background(), "usb-device", "备份/Windows 中文 系统.QCOW2", systems, opener, runner)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(image))
	if record.Name != "Windows 中文 系统" || record.SHA256 != digest || record.ID != "media-"+digest || !safeSystemID.MatchString(record.ID) ||
		record.OSType != "windows" || record.BootMode != "UEFI" || record.MaterializationMode != "disk" || record.ImportedAt == "" {
		t.Fatalf("unexpected record: %#v", record)
	}
	if record.ImagePath != filepath.Join(systems, record.ID, "image.qcow2") {
		t.Fatalf("unexpected published path: %q", record.ImagePath)
	}
	if len(usedPaths) != 1 {
		t.Fatalf("validator used %d paths, want 1", len(usedPaths))
	}
	if records := assertImportMediaSystems(t, systems, 1); records[0] != record {
		t.Fatalf("discovered record = %#v, want %#v", records[0], record)
	}
	if data, err := os.ReadFile(record.ImagePath); err != nil || !bytes.Equal(data, image) {
		t.Fatalf("published image bytes = %d, err = %v", len(data), err)
	}
	assertImportMediaStoreEntries(t, systems, record.ID)
}

func TestImportMediaImageSameNameAndRepeatedContent(t *testing.T) {
	systems := t.TempDir()
	firstImage := importMediaStoreFixture(2)
	secondImage := bytes.Clone(firstImage)
	secondImage[len(secondImage)-1] = 7
	importImage := func(name string, image []byte) SystemRecord {
		t.Helper()
		record, err := importMediaImage(context.Background(), "drive", name, systems, openImportMediaStoreFixture(t, image), goodImportMediaStoreRunner())
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	first := importImage("same.qcow2", firstImage)
	second := importImage("same.qcow2", secondImage)
	if first.ID == second.ID || first.Name != second.Name {
		t.Fatalf("same-name images not distinguished by content: %#v, %#v", first, second)
	}
	if repeated := importImage("renamed/副本.qcow2", firstImage); repeated != first {
		t.Fatalf("repeated content = %#v, want original %#v", repeated, first)
	}
	assertImportMediaSystems(t, systems, 2)
	assertImportMediaStoreEntries(t, systems, first.ID, second.ID)
	if data, err := os.ReadFile(first.ImagePath); err != nil || !bytes.Equal(data, firstImage) {
		t.Fatalf("first image was modified, read error = %v", err)
	}
}

func TestImportMediaImageConcurrentDuplicateReturnsFirstRecord(t *testing.T) {
	systems := t.TempDir()
	image := importMediaStoreFixture(3)
	opener := openImportMediaStoreFixture(t, image)
	staged := make(chan struct{}, 2)
	publish := make(chan struct{})
	runner := importMediaStoreRunnerFunc(func(context.Context, string, ...string) ([]byte, error) {
		staged <- struct{}{}
		<-publish
		return []byte(healthyImportMediaCheck), nil
	})
	type outcome struct {
		record SystemRecord
		err    error
	}
	results := make(chan outcome, 2)
	for _, name := range []string{"first.qcow2", "second.qcow2"} {
		go func() {
			record, err := importMediaImage(context.Background(), "drive", name, systems, opener, runner)
			results <- outcome{record, err}
		}()
	}
	for range 2 {
		select {
		case <-staged:
		case early := <-results:
			close(publish)
			t.Fatalf("import returned before reaching validation: %+v", early)
		}
	}
	close(publish)
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || first.record != second.record {
		t.Fatalf("concurrent imports disagree: %+v, %+v", first, second)
	}
	assertImportMediaSystems(t, systems, 1)
	assertImportMediaStoreEntries(t, systems, first.record.ID)
}

func TestImportMediaImagePreservesConflictingRecord(t *testing.T) {
	systems := t.TempDir()
	image := importMediaStoreFixture(3)
	opener := openImportMediaStoreFixture(t, image)
	runner := goodImportMediaStoreRunner()
	ctx := context.Background()
	first, err := importMediaImage(ctx, "drive", "original.qcow2", systems, opener, runner)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Clone(image)
	changed[len(changed)-1] = 9
	if err := os.WriteFile(first.ImagePath, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = importMediaImage(ctx, "drive", "another.qcow2", systems, opener, runner)
	assertImportMediaStoreError(t, err, "system-conflict")
	if records := assertImportMediaSystems(t, systems, 1); records[0] != first {
		t.Fatalf("conflicting metadata changed: %#v", records[0])
	}
	if data, err := os.ReadFile(first.ImagePath); err != nil || !bytes.Equal(data, changed) {
		t.Fatalf("conflicting image changed, read error = %v", err)
	}
	assertImportMediaStoreEntries(t, systems, first.ID)
}

func TestImportMediaImageDoesNotReplaceEmptyDestination(t *testing.T) {
	systems := t.TempDir()
	image := importMediaStoreFixture(3)
	occupied := fmt.Sprintf("media-%x", sha256.Sum256(image))
	runner := importMediaStoreRunnerFunc(func(context.Context, string, ...string) ([]byte, error) {
		if err := os.Mkdir(filepath.Join(systems, occupied), 0o700); err != nil {
			t.Fatal(err)
		}
		return []byte(healthyImportMediaCheck), nil
	})
	_, err := importMediaImage(context.Background(), "drive", "image.qcow2", systems, openImportMediaStoreFixture(t, image), runner)
	assertImportMediaStoreError(t, err, "system-conflict")
	assertImportMediaSystems(t, systems, 0)
	assertImportMediaStoreEntries(t, systems, occupied)
}

func TestImportMediaImageCleansUpOnFDOrMediaError(t *testing.T) {
	for _, testCase := range []string{"closed FD", "media cleanup fails after copy"} {
		t.Run(testCase, func(t *testing.T) {
			systems := t.TempDir()
			deviceErr := errors.New("media disconnected")
			opener := openImportMediaStoreFixture(t, importMediaStoreFixture(3))
			interrupt := func(ctx context.Context, id, relative string, consume func(*os.File) error) error {
				return opener(ctx, id, relative, func(file *os.File) error {
					if testCase == "closed FD" {
						if err := file.Close(); err != nil {
							return err
						}
						return consume(file)
					}
					if err := consume(file); err != nil {
						return err
					}
					return deviceErr
				})
			}
			_, err := importMediaImage(context.Background(), "drive", "image.qcow2", systems, interrupt, disallowImportMediaStoreRunner(t))
			assertImportMediaStoreError(t, err, "media-copy-failed")
			if testCase == "closed FD" {
				var fdErr *os.PathError
				if !errors.As(err, &fdErr) {
					t.Fatalf("closed FD error did not retain the OS cause: %v", err)
				}
			} else if !errors.Is(err, deviceErr) {
				t.Fatalf("error = %v, want %v", err, deviceErr)
			}
			assertImportMediaStoreEntries(t, systems)
		})
	}
}

func TestImportMediaImageCancellationAfterValidationPreventsPublication(t *testing.T) {
	systems := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runner := importMediaStoreRunnerFunc(func(context.Context, string, ...string) ([]byte, error) {
		cancel()
		return []byte(healthyImportMediaCheck), nil
	})
	_, err := importMediaImage(ctx, "drive", "image.qcow2", systems, openImportMediaStoreFixture(t, importMediaStoreFixture(3)), runner)
	assertImportMediaStoreError(t, err, "import-canceled")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	assertImportMediaStoreEntries(t, systems)
}

func TestImportMediaImageCleansStageWhenMetadataCannotBeWritten(t *testing.T) {
	systems := t.TempDir()
	runner := importMediaStoreRunnerFunc(func(_ context.Context, _ string, args ...string) ([]byte, error) {
		metadata := filepath.Join(filepath.Dir(args[len(args)-1]), "system.json")
		if err := os.Mkdir(metadata, 0o700); err != nil {
			t.Fatal(err)
		}
		return []byte(healthyImportMediaCheck), nil
	})
	_, err := importMediaImage(context.Background(), "drive", "image.qcow2", systems, openImportMediaStoreFixture(t, importMediaStoreFixture(3)), runner)
	assertImportMediaStoreError(t, err, "media-store-failed")
	assertImportMediaSystems(t, systems, 0)
	assertImportMediaStoreEntries(t, systems)
}

func TestImportMediaImageRejectsHostReferencesBeforeQEMU(t *testing.T) {
	testCases := []struct {
		name    string
		version uint32
		alter   func([]byte)
		code    string
	}{
		{"v2 backing file", 2, func(image []byte) {
			binary.BigEndian.PutUint64(image[8:16], 256)
			ref := "file:/host/base.qcow2"
			binary.BigEndian.PutUint32(image[16:20], uint32(len(ref)))
			copy(image[256:], ref)
		}, "image-not-standalone"},
		{"v3 overlay with internal snapshot", 3, func(image []byte) {
			binary.BigEndian.PutUint64(image[8:16], 256)
			binary.BigEndian.PutUint32(image[60:64], 1)
		}, "image-not-standalone"},
		{"virtual size outside signed range", 2, func(image []byte) {
			binary.BigEndian.PutUint64(image[24:32], 1<<63|1)
		}, "invalid-image"},
		{"v3 external data bit", 3, func(image []byte) {
			binary.BigEndian.PutUint64(image[72:80], 1<<2)
		}, "image-not-standalone"},
		{"v3 raw external data bit", 3, func(image []byte) {
			binary.BigEndian.PutUint64(image[88:96], 1<<1)
		}, "image-not-standalone"},
		{"v2 external data extension without feature bits", 2, func(image []byte) {
			putImportMediaStoreExtension(image, 72, 0x44415441, "/host/data.raw")
		}, "image-not-standalone"},
		{"v3 unaligned extensions with external data", 3, func(image []byte) {
			binary.BigEndian.PutUint32(image[100:104], 105)
			putImportMediaStoreExtension(image, 105, 0x44415441, "/host/data.raw")
		}, "invalid-image"},
		{"v3 external data extension after padded feature table", 3, func(image []byte) {
			putImportMediaStoreExtension(image, 104, 0x6803f857, "fixture")
			putImportMediaStoreExtension(image, 120, 0x44415441, "/host/data.raw")
		}, "image-not-standalone"},
		{"v3 backing format extension", 3, func(image []byte) {
			putImportMediaStoreExtension(image, 104, 0xe2792aca, "qcow2")
		}, "image-not-standalone"},
		{"overflowing extension length", 3, func(image []byte) {
			binary.BigEndian.PutUint32(image[104:108], 0x6803f857)
			binary.BigEndian.PutUint32(image[108:112], ^uint32(0))
		}, "invalid-image"},
		{"unknown extension", 3, func(image []byte) {
			putImportMediaStoreExtension(image, 104, 0x12345678, "unknown payload")
		}, "unsupported-image"},
		{"unknown incompatible feature", 3, func(image []byte) {
			binary.BigEndian.PutUint64(image[72:80], 1<<63)
		}, "unsupported-image"},
		{"non-qcow2 content", 3, func(image []byte) { image[0] = 0 }, "invalid-format"},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			systems := t.TempDir()
			image := importMediaStoreFixture(testCase.version)
			testCase.alter(image)
			opener := openImportMediaStoreFixture(t, image)
			checkBeforeCopy := func(ctx context.Context, id, relative string, consume func(*os.File) error) error {
				return opener(ctx, id, relative, func(file *os.File) error {
					err := consume(file)
					offset, seekErr := file.Seek(0, io.SeekCurrent)
					if seekErr != nil || offset != 0 {
						t.Fatalf("invalid header caused source streaming: offset=%d, err=%v", offset, seekErr)
					}
					return err
				})
			}
			_, err := importMediaImage(context.Background(), "drive", "image.qcow2", systems, checkBeforeCopy, disallowImportMediaStoreRunner(t))
			assertImportMediaStoreError(t, err, testCase.code)
			assertImportMediaStoreEntries(t, systems)
		})
	}
}

func TestImportMediaImageRejectsFailedQEMUCheckWithoutPublishing(t *testing.T) {
	for _, output := range []string{
		`{"format":"qcow2","check-errors":1}`,
		`{"format":"qcow2","check-errors":0,"corruptions":1}`,
		`{"format":"qcow2","check-errors":0,"leaks":1}`,
		`{"format":"raw","check-errors":0}`,
		`{"format":"qcow2"}`,
	} {
		t.Run(output, func(t *testing.T) {
			systems := t.TempDir()
			runner := importMediaStoreRunnerFunc(func(context.Context, string, ...string) ([]byte, error) {
				return []byte(output), nil
			})
			_, err := importMediaImage(context.Background(), "drive", "image.qcow2", systems, openImportMediaStoreFixture(t, importMediaStoreFixture(3)), runner)
			assertImportMediaStoreError(t, err, "invalid-image")
			assertImportMediaStoreEntries(t, systems)
		})
	}
}

func TestImportMediaImageWithQEMU(t *testing.T) {
	qemu, err := exec.LookPath("qemu-img")
	if err != nil {
		t.Skip("qemu-img not installed")
	}
	source := t.TempDir()
	base := filepath.Join(source, "base.qcow2")
	overlay := filepath.Join(source, "overlay.qcow2")
	raw := filepath.Join(source, "external.raw")
	external := filepath.Join(source, "external.qcow2")
	run := func(args ...string) {
		t.Helper()
		if output, err := exec.Command(qemu, args...).CombinedOutput(); err != nil {
			t.Fatalf("qemu-img %q: %v: %s", args, err, output)
		}
	}
	run("create", "-f", "qcow2", base, "1M")
	run("snapshot", "-c", "internal snapshot", base)
	run("create", "-f", "qcow2", "-F", "qcow2", "-b", base, overlay)
	run("create", "-f", "qcow2", "-o", "data_file="+raw, external, "1M")
	for _, testCase := range []struct {
		image string
		code  string
	}{
		{base, ""},
		{overlay, "image-not-standalone"},
		{external, "image-not-standalone"},
	} {
		t.Run(filepath.Base(testCase.image), func(t *testing.T) {
			opener := func(_ context.Context, _, _ string, consume func(*os.File) error) error {
				file, err := os.Open(testCase.image)
				if err != nil {
					return err
				}
				defer file.Close()
				return consume(file)
			}
			systems := t.TempDir()
			var runner imageCommandRunner = defaultImageCommandRunner{}
			if testCase.code != "" {
				runner = disallowImportMediaStoreRunner(t)
			}
			record, err := importMediaImage(context.Background(), "drive", filepath.Base(testCase.image), systems, opener, runner)
			if testCase.code != "" {
				assertImportMediaStoreError(t, err, testCase.code)
				assertImportMediaStoreEntries(t, systems)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertImportMediaStoreEntries(t, systems, record.ID)
		})
	}
}

func TestCopyImportMediaStreamRejectsShortReadCanceledReadAndDiskFull(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "changing.qcow2")
	image := importMediaStoreFixture(3)
	if err := os.WriteFile(filePath, image, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filePath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filePath, 128); err != nil {
		t.Fatal(err)
	}
	if _, err := copyImportMediaStream(context.Background(), io.Discard, file, info.Size()); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated FD copy error = %v, want unexpected EOF", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	largeImage := bytes.Repeat(image, 1024)
	writer := importMediaStoreWriterFunc(func(data []byte) (int, error) {
		cancel()
		return len(data), nil
	})
	source := bytes.NewReader(largeImage)
	if _, err := copyImportMediaStream(ctx, writer, source, int64(len(largeImage))); !errors.Is(err, context.Canceled) || source.Len() == 0 {
		t.Fatalf("canceled copy error = %v", err)
	}
	disconnected := errors.New("media disconnected during read")
	partial := io.MultiReader(bytes.NewReader(image[:128]), importMediaStoreReaderFunc(func([]byte) (int, error) {
		return 0, disconnected
	}))
	var copied bytes.Buffer
	if _, err := copyImportMediaStream(context.Background(), &copied, partial, int64(len(image))); !errors.Is(err, disconnected) || copied.Len() != 128 {
		t.Fatalf("disconnected copy wrote %d bytes, error = %v", copied.Len(), err)
	}
	full := importMediaStoreWriterFunc(func([]byte) (int, error) { return 0, syscall.ENOSPC })
	if _, err := copyImportMediaStream(context.Background(), full, bytes.NewReader(image), int64(len(image))); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("full destination copy error = %v", err)
	}
	assertImportMediaStoreError(t, importMediaStoreError("media-copy-failed", filePath, syscall.ENOSPC), "insufficient-space")
	assertImportMediaStoreError(t, importMediaStoreError("media-copy-failed", filePath, io.ErrUnexpectedEOF), "media-short-read")
}

type importMediaStoreWriterFunc func([]byte) (int, error)
type importMediaStoreReaderFunc func([]byte) (int, error)

func (write importMediaStoreWriterFunc) Write(data []byte) (int, error) { return write(data) }
func (read importMediaStoreReaderFunc) Read(data []byte) (int, error)   { return read(data) }

func importMediaStoreFixture(version uint32) []byte {
	image := make([]byte, 1024)
	copy(image, "QFI\xfb")
	binary.BigEndian.PutUint32(image[4:8], version)
	binary.BigEndian.PutUint32(image[20:24], 9)
	binary.BigEndian.PutUint64(image[24:32], 1<<20)
	if version == 3 {
		binary.BigEndian.PutUint32(image[96:100], 4)
		binary.BigEndian.PutUint32(image[100:104], 104)
	}
	return image
}

func putImportMediaStoreExtension(image []byte, offset int, extension uint32, data string) {
	binary.BigEndian.PutUint32(image[offset:offset+4], extension)
	binary.BigEndian.PutUint32(image[offset+4:offset+8], uint32(len(data)))
	copy(image[offset+8:], data)
}

func openImportMediaStoreFixture(t *testing.T, data []byte) func(context.Context, string, string, func(*os.File) error) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mock-device-image-with-different-name")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return func(_ context.Context, _, _ string, consume func(*os.File) error) error {
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		return consume(file)
	}
}

func goodImportMediaStoreRunner() importMediaStoreRunnerFunc {
	return func(context.Context, string, ...string) ([]byte, error) { return []byte(healthyImportMediaCheck), nil }
}

func disallowImportMediaStoreRunner(t *testing.T) importMediaStoreRunnerFunc {
	return func(_ context.Context, tool string, args ...string) ([]byte, error) {
		t.Fatalf("unsafe input reached parser: %s %q", tool, args)
		return nil, nil
	}
}

func assertImportMediaSystems(t *testing.T, systems string, count int) []SystemRecord {
	t.Helper()
	records, err := ListSystems(systems)
	if err != nil || len(records) != count {
		t.Fatalf("ListSystems() = %#v, %v, want %d systems", records, err, count)
	}
	return records
}

func assertImportMediaStoreEntries(t *testing.T, systems string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(systems)
	if err != nil || len(entries) != len(want) {
		t.Fatalf("library entries = %v, %v, want %v", entries, err, want)
	}
	for _, name := range want {
		if _, err := os.Lstat(filepath.Join(systems, name)); err != nil {
			t.Fatalf("cannot find expected library entry %q: %v", name, err)
		}
	}
}

func assertImportMediaStoreError(t *testing.T, err error, code string) {
	t.Helper()
	var typed *Error
	if !errors.As(err, &typed) || typed.Code != code {
		t.Fatalf("error = %v, want runtime error %q", err, code)
	}
}
