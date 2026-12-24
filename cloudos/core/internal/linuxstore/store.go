package linuxstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/linuxbundle"
)

const maxReceiptSize = 128 << 10

type Draft struct {
	BaseSlot     string `json:"baseSlot"`
	BaseRevision uint64 `json:"baseRevision"`
	BaseDigest   string `json:"baseDigest"`
}

type Row struct {
	InstanceID, Name, SystemID, LineageID, PoolPARTUUID, FSUUID, CachePARTUUID, DefaultSlot string
	DefaultMode                                                                             string
	DataDiskID                                                                              string
	Draft                                                                                   *Draft
	HasPendingTx                                                                            bool
	Revision                                                                                uint64
	Members                                                                                 []linuxbundle.Member
	BundleSHA256                                                                            string
}

var instance = regexp.MustCompile(`^[0-9a-f]{32}$`)
var uuid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func validID(id string) bool { return instance.MatchString(id) && strings.Trim(id, "0") != "" }
func validName(name string) bool {
	return name != "" && utf8.ValidString(name) && strings.TrimSpace(name) == name && utf8.RuneCountInString(name) <= 64 && strings.IndexFunc(name, unicode.IsControl) < 0
}
func validPool(part, fsid string) bool {
	return uuid.MatchString(part) && uuid.MatchString(fsid) && part != fsid && strings.Trim(part, "0-") != "" && strings.Trim(fsid, "0-") != ""
}

type receipt struct {
	InstanceID  string                `json:"instanceId"`
	Name        string                `json:"name"`
	Part        string                `json:"poolPartuuid"`
	FS          string                `json:"fsUuid"`
	CachePart   string                `json:"cachePartuuid,omitempty"`
	DefaultSlot string                `json:"defaultSlot,omitempty"`
	DefaultMode string                `json:"defaultMode,omitempty"`
	DataDiskID  string                `json:"dataDiskId,omitempty"`
	Draft       *Draft                `json:"draft,omitempty"`
	Digest      string                `json:"bundleSHA256"`
	Manifest    linuxbundle.Manifest  `json:"manifest"`
	Source      *linuxbundle.Manifest `json:"sourceManifest,omitempty"`
	Ancestors   []string              `json:"lanAncestors,omitempty"`
}

func (entry receipt) row() Row {
	slot := entry.DefaultSlot
	if slot == "" {
		slot = "v0"
		if len(entry.Manifest.Members) == 6 {
			slot = "v1"
		}
	}
	mode := entry.DefaultMode
	if mode == "" {
		mode = "restore"
	}
	var draftCopy *Draft
	if entry.Draft != nil {
		d := *entry.Draft
		draftCopy = &d
	}
	return Row{
		InstanceID:    entry.InstanceID,
		Name:          entry.Name,
		SystemID:      entry.Manifest.Release.SystemID,
		LineageID:     entry.Manifest.Release.LineageID,
		PoolPARTUUID:  entry.Part,
		FSUUID:        entry.FS,
		CachePARTUUID: entry.CachePart,
		DefaultSlot:   slot,
		DefaultMode:   mode,
		DataDiskID:    entry.DataDiskID,
		Draft:         draftCopy,
		Revision:      entry.Manifest.Release.Revision,
		Members:       entry.Manifest.Members,
		BundleSHA256:  entry.Digest,
	}
}

func Get(root *os.Root, id string) (Row, error) {
	return getInDirectory(root, id, id)
}

func getInDirectory(root *os.Root, id, dir string) (Row, error) {
	if !validID(id) {
		return Row{}, errors.New("invalid Linux instance ID")
	}
	stat, err := root.Lstat(dir)
	if err != nil {
		return Row{}, err
	}
	if !stat.IsDir() {
		return Row{}, errors.New("invalid Linux instance directory")
	}
	name := path.Join(dir, "instance.json")
	stat, err = root.Lstat(name)
	if err != nil {
		return Row{}, err
	}
	if !stat.Mode().IsRegular() || stat.Size() > maxReceiptSize {
		return Row{}, errors.New("invalid instance receipt")
	}
	file, err := root.Open(name)
	if err != nil {
		return Row{}, err
	}
	defer file.Close()
	pinned, err := file.Stat()
	if err != nil || !os.SameFile(pinned, stat) {
		return Row{}, errors.New("instance receipt changed")
	}
	var entry receipt
	decoder := json.NewDecoder(io.LimitReader(file, maxReceiptSize))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&entry); err != nil {
		return Row{}, err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return Row{}, errors.New("trailing receipt data")
	}
	digest, err := linuxbundle.ManifestDigest(entry.Manifest)
	if err != nil {
		return Row{}, err
	}
	if entry.InstanceID != id || !validName(entry.Name) || !validPool(entry.Part, entry.FS) || hex.EncodeToString(digest[:]) != entry.Digest || len(entry.Manifest.Members) != 3 && len(entry.Manifest.Members) != 6 {
		return Row{}, errors.New("invalid published Linux instance receipt")
	}
	if len(entry.Ancestors) > 0 && (len(entry.Ancestors) >= imagerelease.MaxRecords || uint64(len(entry.Ancestors))+1 != entry.Manifest.Release.Revision) {
		return Row{}, errors.New("invalid Linux ancestor count")
	}
	if entry.CachePart != "" && (!uuid.MatchString(entry.CachePart) || strings.Trim(entry.CachePart, "0-") == "" || entry.CachePart == entry.Part || entry.CachePart == entry.FS) {
		return Row{}, errors.New("invalid Linux WINCACHE partition UUID")
	}
	if source := entry.Source; source != nil {
		local := entry.Manifest
		if _, err := linuxbundle.ManifestDigest(*source); err != nil || len(source.Members) != len(local.Members) ||
			source.Release.SystemID != local.Release.SystemID || source.Release.LineageID != local.Release.LineageID ||
			source.Release.Revision != local.Release.Revision {
			return Row{}, errors.New("invalid Linux source manifest")
		}
		for index, member := range source.Members {
			if entry.CachePart != "" && member.Kind != "kernel" {
				continue
			}
			if member.Size != local.Members[index].Size || member.SHA256 != local.Members[index].SHA256 {
				return Row{}, errors.New("Linux source manifest content mismatch")
			}
		}
	}
	if entry.DefaultSlot != "" && entry.DefaultSlot != "v0" && (entry.DefaultSlot != "v1" || len(entry.Manifest.Members) != 6) {
		return Row{}, errors.New("invalid Linux default slot")
	}
	if entry.DefaultMode != "" && entry.DefaultMode != "restore" && entry.DefaultMode != "persist" {
		return Row{}, errors.New("invalid Linux default mode")
	}
	if entry.DataDiskID != "" && !validID(entry.DataDiskID) {
		return Row{}, errors.New("invalid bound Linux data disk ID")
	}
	if entry.Draft != nil {
		if (entry.Draft.BaseSlot != "v0" && entry.Draft.BaseSlot != "v1") || (entry.Draft.BaseSlot == "v1" && len(entry.Manifest.Members) != 6) || entry.Draft.BaseRevision == 0 || len(entry.Draft.BaseDigest) != 64 {
			return Row{}, errors.New("invalid Linux update draft metadata")
		}
	}
	for index, member := range entry.Manifest.Members {
		if member.Kind != []string{"kernel", "initrd", "root.ext4"}[index%3] || member.Slot != []string{"V0", "V1"}[index/3] || member.Size <= 0 {
			return Row{}, errors.New("unexpected published Linux member")
		}
	}
	out := entry.row()
	if _, txErr := root.Lstat(path.Join(dir, txFileName)); txErr == nil {
		out.HasPendingTx = true
	}
	return out, nil
}

func List(root *os.Root) ([]Row, error) {
	directory, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	items, err := directory.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	rows := []Row{}
	for _, item := range items {
		if !validID(item.Name()) {
			continue
		}
		row, err := Get(root, item.Name())
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(left, right int) bool { return rows[left].InstanceID < rows[right].InstanceID })
	return rows, nil
}

type sparse struct {
	file *os.File
	size int64
}

func (output *sparse) Write(data []byte) (int, error) {
	if bytes.Count(data, []byte{0}) == len(data) {
		_, err := output.file.Seek(int64(len(data)), io.SeekCurrent)
		if err != nil {
			return 0, err
		}
		output.size += int64(len(data))
		return len(data), nil
	}
	count, err := output.file.Write(data)
	output.size += int64(count)
	return count, err
}

func Import(ctx context.Context, root *os.Root, part, fsid, name string, source io.ReaderAt, size int64, approved [32]byte, available int64) (Row, error) {
	return importSingle(ctx, root, part, fsid, name, source, size, approved, available, nil)
}

func importSingle(ctx context.Context, root *os.Root, part, fsid, name string, source io.ReaderAt, size int64, approved [32]byte, available int64, history *imagerelease.History) (Row, error) {
	if err := ctx.Err(); err != nil {
		return Row{}, err
	}
	if !validPool(part, fsid) || !validName(name) {
		return Row{}, errors.New("invalid registered pool or system name")
	}
	info, err := linuxbundle.Preview(ctx, source, size)
	if err != nil {
		return Row{}, err
	}
	if info.Digest != approved {
		return Row{}, linuxbundle.ErrApproval
	}
	for _, member := range info.Manifest.Members {
		if member.Size <= 0 || available < member.Size {
			return Row{}, errors.New("insufficient space for verified Linux publication")
		}
		available -= member.Size
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return Row{}, err
	}
	id := hex.EncodeToString(random[:])
	if !validID(id) {
		return Row{}, errors.New("invalid generated ID")
	}
	stage := ".import-" + id
	if err := root.Mkdir(stage, 0700); err != nil {
		return Row{}, err
	}
	defer root.RemoveAll(stage)
	var outputs []*sparse
	var writers []io.Writer
	defer func() {
		for _, output := range outputs {
			if output.file != nil {
				output.file.Close()
			}
		}
	}()
	for index, member := range info.Manifest.Members {
		dir := path.Join(stage, strings.ToLower(member.Slot))
		if index%3 == 0 {
			if err := root.Mkdir(dir, 0700); err != nil {
				return Row{}, err
			}
		}
		file, err := root.OpenFile(path.Join(dir, member.Kind), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			return Row{}, err
		}
		output := &sparse{file: file}
		outputs = append(outputs, output)
		writers = append(writers, output)
	}
	if err := linuxbundle.ExtractTo(ctx, source, size, approved, writers); err != nil {
		return Row{}, err
	}
	for index, output := range outputs {
		if output.size != info.Manifest.Members[index].Size {
			return Row{}, errors.New("truncated Linux publication")
		}
		if err := output.file.Truncate(output.size); err != nil {
			return Row{}, err
		}
		if err := output.file.Sync(); err != nil {
			return Row{}, err
		}
		if err := output.file.Close(); err != nil {
			return Row{}, err
		}
		output.file = nil
	}
	entry := receipt{InstanceID: id, Name: name, Part: part, FS: fsid, Digest: hex.EncodeToString(approved[:]), Manifest: info.Manifest}
	if history != nil {
		if err := importLANHistory(ctx, root, nil, stage, &entry, *history); err != nil {
			return Row{}, err
		}
	}
	body, err := json.Marshal(entry)
	if err != nil {
		return Row{}, err
	}
	file, err := root.OpenFile(stage+"/instance.json", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return Row{}, err
	}
	_, err = file.Write(body)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return Row{}, err
	}
	for _, directory := range []string{stage + "/v0", stage + "/v1", stage} {
		if directory == stage+"/v1" && len(info.Manifest.Members) == 3 {
			continue
		}
		if err := syncDirectory(root, directory); err != nil {
			return Row{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return Row{}, err
	}
	if _, err := root.Lstat(id); !errors.Is(err, os.ErrNotExist) {
		return Row{}, errors.New("instance ID collision")
	}
	if err := root.Rename(stage, id); err != nil {
		return Row{}, err
	}
	if err := syncDirectory(root, "."); err != nil {
		return entry.row(), err
	}
	return entry.row(), nil
}
