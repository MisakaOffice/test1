package lanservice

import (
	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type sectionIndex struct {
	Algorithm string             `json:"algorithm"`
	Manifest  distchunk.Manifest `json:"manifest"`
	Root      distchunk.Hash     `json:"root"`
}

const sectionIndexAlgorithm = distchunk.ChunkerAlgorithm

type indexProgress struct {
	read, reused, total int64
}

type indexReader struct {
	io.ReaderAt
	read func(int64)
}

func (reader indexReader) ReadAt(buffer []byte, offset int64) (int, error) {
	count, err := reader.ReaderAt.ReadAt(buffer, offset)
	if count > 0 {
		reader.read(int64(count))
	}
	return count, err
}

func trimIndexes(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var indexes []os.FileInfo
	for _, entry := range entries {
		base, ok := strings.CutSuffix(entry.Name(), ".index")
		if !ok {
			continue
		}
		if _, err := distchunk.ParseHash(base); err != nil {
			continue
		}
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
			indexes = append(indexes, info)
		}
	}
	sort.Slice(indexes, func(a, b int) bool { return indexes[a].ModTime().After(indexes[b].ModTime()) })
	var used int64
	for n, info := range indexes {
		used += info.Size()
		if n >= 8 || used > 128<<20 {
			_ = os.Remove(filepath.Join(dir, info.Name()))
		}
	}
}

func elements(req imagebundle.ExportRequest) []distchunk.SectionSource {
	out := []distchunk.SectionSource{{Name: distchunk.V0, Reader: req.V0.Reader, Size: req.V0.Size}}
	if req.V1 != nil {
		out = append(out, distchunk.SectionSource{Name: distchunk.V1, Reader: req.V1.Reader, Size: req.V1.Size})
	}
	return out
}
func cachedSection(ctx context.Context, dir, digest string, s distchunk.SectionSource) (distchunk.Section, error) {
	return cachedSectionProgress(ctx, dir, digest, s, nil, nil)
}

func cachedSectionProgress(ctx context.Context, dir, digest string, s distchunk.SectionSource, read, reuse func(int64)) (distchunk.Section, error) {
	var result distchunk.Section
	if err := ctx.Err(); err != nil {
		return result, err
	}
	hash, e := distchunk.ParseHash(digest)
	if e != nil || s.Reader == nil {
		return result, errors.New("源文件缺少已封存的摘要或只读句柄")
	}
	name := filepath.Join(dir, hash.String()+".index")
	if dir != "" {
		if f, e := os.Open(name); e == nil {
			var saved sectionIndex
			e = json.NewDecoder(io.LimitReader(f, 64<<20)).Decode(&saved)
			f.Close()
			if e == nil && saved.Algorithm == sectionIndexAlgorithm && saved.Manifest.Verify(saved.Root) == nil && len(saved.Manifest.Sections) == 1 && saved.Manifest.Sections[0].Digest == hash && saved.Manifest.Sections[0].Size == s.Size {
				if err := ctx.Err(); err != nil {
					return result, err
				}
				result = saved.Manifest.Sections[0]
				result.Name = s.Name
				if reuse != nil {
					reuse(result.Size)
				}
				return result, nil
			}
		}
	}
	temp := s
	temp.Name = distchunk.V0
	if read != nil {
		temp.Reader = indexReader{ReaderAt: temp.Reader, read: read}
	}
	manifest, e := distchunk.BuildManifestContext(ctx, temp)
	if e != nil {
		return result, e
	}
	result = manifest.Sections[0]
	if result.Digest != hash {
		return result, fmt.Errorf("%s 与本地封存摘要不一致", s.Name)
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if dir != "" {
		if err := os.MkdirAll(dir, 0700); err == nil {
			if f, e := os.CreateTemp(dir, ".index-"); e == nil {
				p := f.Name()
				err = json.NewEncoder(f).Encode(sectionIndex{sectionIndexAlgorithm, manifest, manifest.Root()})
				err = errors.Join(err, f.Sync(), f.Close())
				if err == nil && ctx.Err() == nil {
					if os.Rename(p, name) == nil {
						trimIndexes(dir)
					}
				}
				_ = os.Remove(p)
			}
		}
	}
	result.Name = s.Name
	return result, ctx.Err()
}
func indexed(ctx context.Context, dir string, req imagebundle.ExportRequest, shared *distchunk.Section) (distchunk.Manifest, *distchunk.Source, error) {
	return indexedProgress(ctx, dir, req, shared, nil)
}

func indexedProgress(ctx context.Context, dir string, req imagebundle.ExportRequest, shared *distchunk.Section, notify func(indexProgress)) (distchunk.Manifest, *distchunk.Source, error) {
	sources := elements(req)
	result := distchunk.Manifest{Version: distchunk.ManifestVersion}
	var status indexProgress
	var read, reuse func(int64)
	if notify != nil {
		for _, source := range sources {
			status.total += source.Size
		}
		notify(status)
		read = func(bytes int64) {
			status.read += bytes
			notify(status)
		}
		reuse = func(bytes int64) {
			status.reused += bytes
			notify(status)
		}
	}
	for i, s := range sources {
		if err := ctx.Err(); err != nil {
			return result, nil, err
		}
		digest := req.V0.SHA256
		if i > 0 {
			digest = req.V1.SHA256
		}
		if i == 0 && shared != nil && digest == shared.Digest.String() && s.Size == shared.Size {
			result.Sections = append(result.Sections, *shared)
			if reuse != nil {
				reuse(s.Size)
			}
			continue
		}
		section, e := cachedSectionProgress(ctx, dir, digest, s, read, reuse)
		if e != nil {
			return result, nil, e
		}
		result.Sections = append(result.Sections, section)
	}
	src, e := distchunk.NewSource(result, result.Root(), sources...)
	if e == nil {
		e = ctx.Err()
	}
	return result, src, e
}
