package bootpolicy

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
)

func Binding(system, machine, disk, esp, cache, base, blank string) string {
	identity := strings.ToLower(strings.Join([]string{machine, disk, esp, cache, base, blank}, "\x00"))
	return fmt.Sprintf("%x", sha256.Sum256([]byte(system+"\x00"+identity)))
}

type Policy struct {
	SchemaVersion int    `json:"schemaVersion"`
	Binding       string `json:"binding"`
	Mode          string `json:"mode"`
}

func Rebind(root *os.Root, before, after string) error {
	if before == "" || after == "" || before == after {
		return errors.New("invalid policy binding transition")
	}
	for _, name := range []string{"mode.json", "boot-policy.json"} {
		if err := rebindFile(root, name, before, after); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func rebindFile(root *os.Root, name, before, after string) error {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > 4096 {
		return errors.New("invalid boot policy file")
	}
	file, err := root.Open(name)
	if err != nil {
		return err
	}
	stat, err := file.Stat()
	if err != nil || !os.SameFile(info, stat) {
		return errors.Join(errors.New("boot policy changed"), err, file.Close())
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	err = errors.Join(err, file.Close())
	if err != nil {
		return err
	}
	var policy Policy
	if len(data) > 4096 || json.Unmarshal(data, &policy) != nil || policy.SchemaVersion != 1 || policy.Mode != "keep" && policy.Mode != "restore" || policy.Binding != before && policy.Binding != after {
		return errors.New("boot policy does not match authenticated transition")
	}
	canonical, err := json.Marshal(policy)
	var compact bytes.Buffer
	if err != nil || json.Compact(&compact, data) != nil || !bytes.Equal(canonical, compact.Bytes()) {
		return errors.New("unexpected boot policy encoding")
	}
	if policy.Binding == after {
		return nil
	}
	policy.Binding = after
	tmp := ".policy-" + rand.Text()
	out, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	if err := errors.Join(json.NewEncoder(out).Encode(policy), out.Sync(), out.Close()); err != nil {
		return err
	}
	if err := root.Rename(tmp, name); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
