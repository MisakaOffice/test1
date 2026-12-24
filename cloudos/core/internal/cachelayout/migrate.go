package cachelayout

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"runtime"
	"strings"
)

type move struct{ from, to string }

func directory(root *os.Root, name string) (bool, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.IsDir() {
		return false, errors.Join(fmt.Errorf("unsafe WINCACHE directory %q", name), err)
	}
	return true, nil
}

func planMoves(root *os.Root, ids []string) ([]move, bool, error) {
	for _, name := range []string{"CloudOS", Systems, "CloudOS/Boot"} {
		if ok, err := directory(root, name); err != nil || !ok {
			return nil, false, errors.Join(fmt.Errorf("expected %s", name), err)
		}
	}
	for _, name := range []string{"CloudOS-Instances", "CloudOS-Standalone-Instances"} {
		if exists, err := directory(root, name); err != nil || exists {
			return nil, false, errors.Join(fmt.Errorf("migrate registered Windows pool %s first", name), err)
		}
	}
	moves := []move{{"CloudOS/Boot", Factory}}
	pool, err := directory(root, "CloudOS-Linux")
	if err != nil || !pool && len(ids) != 0 {
		return nil, false, errors.Join(errors.New("missing legacy Linux pool"), err)
	}
	var partial []move
	if pool {
		entries, err := fs.ReadDir(root.FS(), "CloudOS-Linux")
		for _, entry := range entries {
			id, ok := strings.CutPrefix(entry.Name(), ".lan-")
			if ok && (id == "new" || ValidID(id)) {
				partial = append(partial, move{"CloudOS-Linux/" + entry.Name(), Transfer + "/" + entry.Name()})
			}
		}
		if err != nil || len(entries) != len(ids)+len(partial) {
			return nil, false, errors.Join(errors.New("unregistered or incomplete Linux pool"), err)
		}
		seen := map[string]bool{}
		for _, id := range ids {
			if !ValidID(id) || seen[id] {
				return nil, false, errors.New("invalid or duplicate Linux ID")
			}
			seen[id] = true
			moves = append(moves, move{"CloudOS-Linux/" + id, Systems + "/" + LinuxDir(id)})
		}
	}
	for _, optional := range []move{{"CloudOS-UserData", UserData}, {"CloudOS-LAN-Receive", Transfer}} {
		if exists, err := directory(root, optional.from); err != nil {
			return nil, false, err
		} else if exists {
			moves = append(moves, optional)
		}
	}
	if len(partial) > 0 {
		if _, err := root.Lstat(Transfer); !errors.Is(err, fs.ErrNotExist) {
			return nil, false, errors.Join(errors.New("unexpected existing transfer directory"), err)
		}
	}
	moves = append(moves, partial...)
	for _, item := range moves {
		if path.Dir(item.to) == Transfer {
			if _, err := root.Lstat("CloudOS-LAN-Receive/" + path.Base(item.to)); !errors.Is(err, fs.ErrNotExist) {
				return nil, false, errors.Join(errors.New("conflicting transfer slot"), err)
			}
		}
		if ok, err := directory(root, item.from); err != nil || !ok {
			return nil, false, errors.Join(fmt.Errorf("missing %s", item.from), err)
		}
		if _, err := root.Lstat(item.to); !errors.Is(err, fs.ErrNotExist) {
			return nil, false, errors.Join(fmt.Errorf("destination conflict at %s", item.to), err)
		}
	}
	return moves, pool, nil
}

func syncParents(root *os.Root, moves []move) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	seen := map[string]bool{}
	for _, item := range moves {
		for _, dir := range []string{path.Dir(item.from), path.Dir(item.to)} {
			if seen[dir] {
				continue
			}
			file, err := root.Open(dir)
			if errors.Is(err, fs.ErrNotExist) && dir == Transfer {
				continue
			}
			if err != nil {
				return err
			}
			if err := errors.Join(file.Sync(), file.Close()); err != nil {
				return err
			}
			seen[dir] = true
		}
	}
	return nil
}

func Migrate(root *os.Root, ids []string, prepareTransfer, publish func() error) (result error) {
	if root == nil || publish == nil {
		return errors.New("missing offline cache or publication callback")
	}
	moves, pool, err := planMoves(root, ids)
	if err != nil {
		return err
	}
	committed := false
	createdTransfer := false
	var moved []move
	defer func() {
		if committed {
			return
		}
		for index := len(moved) - 1; index >= 0; index-- {
			item := moved[index]
			result = errors.Join(result, root.Rename(item.to, item.from))
		}
		result = errors.Join(result, syncParents(root, moved))
		if createdTransfer {
			result = errors.Join(result, root.Remove(Transfer))
		}
	}()
	for _, item := range moves {
		if path.Dir(item.to) == Transfer {
			if exists, err := directory(root, Transfer); err != nil {
				return err
			} else if !exists {
				if prepareTransfer == nil {
					return errors.New("missing transfer directory initializer")
				}
				if err := prepareTransfer(); err != nil {
					return err
				}
				createdTransfer = true
			}
		}
		if err := root.Rename(item.from, item.to); err != nil {
			return err
		}
		moved = append(moved, item)
	}
	if err := syncParents(root, moves); err != nil {
		return err
	}
	if err := publish(); err != nil {
		return err
	}
	committed = true
	if pool {
		if err := root.Remove("CloudOS-Linux"); err != nil {
			return fmt.Errorf("layout published; cannot remove empty legacy Linux directory: %w", err)
		}
	}
	return nil
}
