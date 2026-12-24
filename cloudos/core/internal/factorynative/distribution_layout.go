package factorynative

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/imagebundle"
)

const distributionJournal = "chunks.state"

var errNoDistributionScratch = errors.New("no staging directory for this manifest")

type distributionDirCheck func(*os.Root, bool) error

func distributionChild(parent *os.Root, name string, create bool, check distributionDirCheck) (*os.Root, error) {
	if !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." {
		return nil, errors.New("invalid cache directory component")
	}
	before, err := parent.Lstat(name)
	fresh := errors.Is(err, os.ErrNotExist)
	if fresh {
		if !create {
			return nil, errNoDistributionScratch
		}
		if err := parent.Mkdir(name, 0700); err != nil {
			return nil, err
		}
		before, err = parent.Lstat(name)
	}
	if err != nil || !before.IsDir() {
		return nil, errors.Join(fmt.Errorf("not a cache directory: %q", name), err)
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	after, err := child.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		return nil, errors.Join(fmt.Errorf("cache directory changed: %q", name), err, child.Close())
	}
	if err := check(child, fresh); err != nil {
		return nil, errors.Join(err, child.Close())
	}
	if fresh {
		if err := syncCompositionDir(parent); err != nil {
			return nil, errors.Join(err, child.Close())
		}
	}
	return child, nil
}

func distributionScratch(point string, manifest imagebundle.Manifest, create bool, check distributionDirCheck, use func(*os.Root, string) error) (result error) {
	parent, err := os.OpenRoot(point)
	if err != nil {
		return err
	}
	defer parent.Close()
	for _, name := range []string{filepath.Dir(cachelayout.Transfer), filepath.Base(cachelayout.Transfer), distributionManifestHash(manifest)} {
		child, err := distributionChild(parent, name, create, check)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, child.Close()) }()
		parent = child
	}
	if err := checkDistributionSlot(parent); err != nil {
		return err
	}
	err = use(parent, parent.Name())
	if create {
		err = errors.Join(err, syncCompositionDir(parent))
	}
	return err
}

func checkDistributionSlot(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(4)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	for _, name := range names {
		if name != distributionJournal && name != imagebundle.V0Filename && name != imagebundle.V1Filename {
			return fmt.Errorf("unrecognized receive staging entry %q", name)
		}
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			return errors.Join(fmt.Errorf("invalid receive staging file %q", name), err)
		}
	}
	return nil
}

func checkBlankDistribution(point string, check distributionDirCheck) error {
	root, err := os.OpenRoot(point)
	if err != nil {
		return err
	}
	defer root.Close()
	var inspect func(*os.Root, string) error
	inspect = func(parent *os.Root, relative string) error {
		dir, err := parent.Open(".")
		if err != nil {
			return err
		}
		defer dir.Close()
		for {
			names, err := dir.Readdirnames(64)
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			for _, name := range names {
				childPath := filepath.ToSlash(filepath.Join(relative, name))
				slot := relative == cachelayout.Transfer && validSealGeneration(name)
				if !slot && childPath != filepath.Dir(cachelayout.Transfer) && childPath != cachelayout.Control && childPath != cachelayout.Transfer {
					return fmt.Errorf("first install refused unregistered WINCACHE entry %q", childPath)
				}
				child, err := distributionChild(parent, name, false, check)
				if err != nil {
					return err
				}
				if slot {
					err = checkDistributionSlot(child)
				} else {
					err = inspect(child, childPath)
				}
				if err := errors.Join(err, child.Close()); err != nil {
					return err
				}
			}
		}
	}
	return inspect(root, "")
}
