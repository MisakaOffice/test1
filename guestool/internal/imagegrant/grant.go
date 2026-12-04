package imagegrant

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const lifetime = 120 * time.Second

var systemID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func grantName(system, action string) (string, error) {
	switch action {
	case "update", "resume", "publish", "discard", "rollback", "import", "export":
		if systemID.MatchString(system) {
			return system + "+" + action + ".permit", nil
		}
	}
	return "", errors.New("invalid system or image update operation")
}

func uniqueName() (string, error) {
	var nonce [16]byte
	_, err := rand.Read(nonce[:])
	return ".grant-" + hex.EncodeToString(nonce[:]), err
}

func issue(root *os.Root, system, action string, now time.Time) error {
	name, err := grantName(system, action)
	if err != nil {
		return err
	}
	tmp, err := uniqueName()
	if err != nil {
		return err
	}
	file, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = fmt.Fprintf(file, "%s\n%d\n", name, now.Unix())
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	return root.Rename(tmp, name)
}

func consume(root *os.Root, system, action string, now time.Time) error {
	name, err := grantName(system, action)
	if err != nil {
		return err
	}
	claim, err := uniqueName()
	if err != nil {
		return err
	}
	if err = root.Rename(name, claim); err != nil {
		return err
	}
	defer root.Remove(claim)
	stat, err := root.Lstat(claim)
	if err != nil || !stat.Mode().IsRegular() || stat.Size() > 256 {
		return errors.New("invalid maintenance grant")
	}
	file, err := root.Open(claim)
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 257))
	if err != nil {
		return err
	}
	parts := strings.Split(string(data), "\n")
	if len(parts) != 3 || parts[0] != name || parts[2] != "" {
		return errors.New("invalid maintenance grant payload")
	}
	seconds, err := strconv.ParseInt(parts[1], 10, 64)
	issued := time.Unix(seconds, 0)
	if err != nil || now.Before(issued) || !now.Before(issued.Add(lifetime)) {
		return errors.New("maintenance authorization expired")
	}
	return nil
}
