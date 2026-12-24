package disklayout

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func WriteFixtureImage(ctx context.Context, output string, sectorBytes uint64) (identity Identity, resultErr error) {
	plan, err := PreviewWithSectorSize(128_000_000_000, 12, sectorBytes)
	if err != nil {
		return Identity{}, err
	}
	if err := ctx.Err(); err != nil {
		return Identity{}, err
	}
	absolute, err := filepath.Abs(output)
	if err != nil || !strings.EqualFold(filepath.Ext(absolute), ".img") {
		return Identity{}, errors.New("fixture requires a new .img file path")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(absolute))
	if err != nil {
		return Identity{}, err
	}
	dir, err := os.OpenRoot(parent)
	if err != nil {
		return Identity{}, err
	}
	defer dir.Close()
	name := filepath.Base(absolute)
	file, err := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return Identity{}, fmt.Errorf("create new fixture image: %w", err)
	}
	defer func() {
		resultErr = errors.Join(resultErr, file.Close())
		if resultErr != nil {
			identity = Identity{}
			resultErr = errors.Join(resultErr, dir.Remove(name))
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return Identity{}, err
	}
	if !info.Mode().IsRegular() || info.Size() != 0 {
		return Identity{}, errors.New("fixture output is not a new regular file")
	}
	if err := makeSparse(file); err != nil {
		return Identity{}, fmt.Errorf("mark fixture sparse: %w", err)
	}
	if err := file.Truncate(int64(plan.TotalBytes)); err != nil {
		return Identity{}, err
	}
	ids := newGPTIDs()
	if err := writeGPT(file, plan, sectorBytes, ids); err != nil {
		return Identity{}, err
	}
	if err := ctx.Err(); err != nil {
		return Identity{}, err
	}
	return ids.Identity, file.Sync()
}
