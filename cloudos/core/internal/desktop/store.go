package desktop

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"clouddesktop/cloudos/core/internal/desktop/snapshotprogress"
	"clouddesktop/cloudos/core/internal/nativegate"
)

const catalogName = "catalog.json"
const maxCatalog = 256 << 10

var hashPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

type storedPoint struct {
	Snapshot
	Generation string `json:"generation,omitempty"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
}
type catalog struct {
	Format   int           `json:"format"`
	SystemID string        `json:"systemId"`
	Binding  string        `json:"binding"`
	Mode     string        `json:"mode"`
	Baseline string        `json:"baseline"`
	Pending  string        `json:"pending"`
	Entries  []storedPoint `json:"snapshots"`
}

func (state catalog) reply() Reply {
	points := make([]Snapshot, 0, len(state.Entries))
	for _, point := range state.Entries {
		points = append(points, point.Snapshot)
	}
	return Reply{SystemID: state.SystemID, Mode: state.Mode, Baseline: state.Baseline, Snapshots: points}
}

func (state catalog) find(id string) (storedPoint, error) {
	for _, point := range state.Entries {
		if point.ID == id {
			return point, nil
		}
	}
	return storedPoint{}, errors.New("找不到此系统的指定快照")
}

type storage struct {
	root            *os.Root
	system, binding string
}

func openStore(dir, system, binding string) (*storage, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, errors.New("快照目录不是已登记的绝对路径")
	}
	if err := nativegate.CheckDirectory(dir); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &storage{root: root, system: system, binding: binding}, nil
}

func (store *storage) file(name string) (*os.File, os.FileInfo, error) {
	before, err := store.root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, nil, errors.New("快照文件类型无效")
	}
	file, err := store.root.Open(name)
	if err != nil {
		return nil, nil, err
	}
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) {
		file.Close()
		return nil, nil, errors.New("打开快照时文件已变化")
	}
	return file, after, nil
}

func (store *storage) load() (catalog, error) {
	initial := catalog{Format: 1, SystemID: store.system, Binding: store.binding, Mode: "keep", Entries: []storedPoint{}}
	file, st, err := store.file(catalogName)
	if errors.Is(err, os.ErrNotExist) {
		return initial, nil
	}
	if err != nil {
		return catalog{}, err
	}
	defer file.Close()
	if st.Size() > maxCatalog {
		return catalog{}, errors.New("快照目录文件过大")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxCatalog+1))
	if err != nil {
		return catalog{}, err
	}
	var state catalog
	if err = nativegate.StrictJSON(data, &state); err != nil {
		return catalog{}, err
	}
	if state.Format != 1 || state.SystemID != store.system || state.Binding != store.binding || state.Mode != "keep" && state.Mode != "restore" || state.Entries == nil || len(state.Entries) > 256 {
		return catalog{}, errors.New("快照目录与当前系统登记不匹配")
	}
	seen := map[string]bool{}
	for _, point := range state.Entries {
		_, dateErr := time.Parse(time.RFC3339Nano, point.CreatedAt)
		if !snapshotID.MatchString(point.ID) || !ValidName(point.Name) || point.Size < 1 || !hashPattern.MatchString(point.SHA256) || dateErr != nil || seen[point.ID] {
			return catalog{}, errors.New("快照目录损坏")
		}
		seen[point.ID] = true
	}
	if (state.Mode == "restore" || state.Baseline != "") && !seen[state.Baseline] || state.Pending != "" && !seen[state.Pending] {
		return catalog{}, errors.New("快照基准或恢复记录损坏")
	}
	return state, nil
}

func (store *storage) save(state catalog) error {
	_, err := store.publishCatalog(state)
	return err
}

func (store *storage) publishCatalog(state catalog) (bool, error) {
	return store.publish(catalogName, state)
}

func (store *storage) publish(destination string, value any) (bool, error) {
	name := "." + strings.TrimSuffix(destination, ".json") + "-" + rand.Text()
	file, err := store.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return false, err
	}
	defer store.root.Remove(name)
	err = json.NewEncoder(file).Encode(value)
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return false, err
	}
	if err = store.root.Rename(name, destination); err != nil {
		return false, err
	}
	return true, nativegate.SyncDir(store.root.Name())
}

type scopedReader struct {
	ctx   context.Context
	input io.Reader
}

func (reader scopedReader) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.input.Read(buffer)
}

func hashFile(ctx context.Context, file *os.File, size int64, report func(int64, int64)) (string, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	sum := sha256.New()
	writer := snapshotprogress.Track(sum, size, report)
	if _, err := io.CopyBuffer(writer, scopedReader{ctx, file}, make([]byte, 1<<20)); err != nil {
		return "", err
	}
	_, err := file.Seek(0, io.SeekStart)
	return fmt.Sprintf("%x", sum.Sum(nil)), err
}

func (store *storage) openPoint(ctx context.Context, point storedPoint, verify bool, report func(int64, int64)) (*os.File, error) {
	file, st, err := store.file(point.ID + ".image")
	if err != nil {
		return nil, err
	}
	if st.Size() == point.Size {
		if !verify {
			return file, nil
		}
		digest, err := hashFile(ctx, file, st.Size(), report)
		if err == nil && digest == point.SHA256 {
			if report != nil {
				report(point.Size, point.Size)
			}
			return file, nil
		}
	}
	file.Close()
	return nil, errors.New("快照大小或校验和不匹配，未改动系统")
}

func captureDigest(ctx context.Context, file *os.File, before os.FileInfo, report func(done, total int64)) (string, error) {
	size := before.Size()
	sum := sha256.New()
	writer := snapshotprogress.Track(sum, size, report)
	count, err := io.CopyBuffer(writer, scopedReader{ctx, io.NewSectionReader(file, 0, size)}, make([]byte, 1<<20))
	if err != nil {
		return "", err
	}
	after, err := file.Stat()
	if err != nil {
		return "", err
	}
	if count != size || after.Size() != size || !after.ModTime().Equal(before.ModTime()) {
		return "", errors.New("快照文件在计算校验和时变化")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if report != nil {
		report(size, size)
	}
	return fmt.Sprintf("%x", sum.Sum(nil)), nil
}

func (store *storage) capture(ctx context.Context, state *catalog, point Snapshot, generation string, write func(context.Context, *os.File, func(int64, int64)) error, progress Progress) error {
	name := ".capture-" + point.ID
	file, err := store.root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer store.root.Remove(name)
	defer file.Close()
	if err = write(ctx, file, progress.forPhase("capture")); err != nil {
		return err
	}
	st, err := file.Stat()
	if err != nil {
		return err
	}
	if st.Size() <= 0 {
		return errors.New("空的系统快照")
	}
	digest, err := captureDigest(ctx, file, st, progress.forPhase("verify"))
	if err != nil {
		return fmt.Errorf("计算快照校验和: %w", err)
	}
	if progress != nil {
		progress("finalize", 0, st.Size())
	}
	if err = errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	final := point.ID + ".image"
	if err = store.root.Link(name, final); err != nil {
		return err
	}
	published, err := store.commitCapture(state, storedPoint{Snapshot: point, Generation: generation, Size: st.Size(), SHA256: digest}, name)
	if err != nil {
		if !published {
			if current, statErr := store.root.Lstat(final); statErr == nil && os.SameFile(st, current) {
				err = errors.Join(err, store.root.Remove(final), nativegate.SyncDir(store.root.Name()))
			}
		}
		return err
	}
	if progress != nil {
		progress("finalize", st.Size(), st.Size())
	}
	return nil
}

func (store *storage) commitCapture(state *catalog, point storedPoint, stagingName string) (bool, error) {
	if err := store.root.Remove(stagingName); err != nil {
		return false, err
	}
	if err := nativegate.SyncDir(store.root.Name()); err != nil {
		return false, err
	}
	next := *state
	next.Entries = append(next.Entries, point)
	published, err := store.publishCatalog(next)
	if published {
		*state = next
	}
	return published, err
}
