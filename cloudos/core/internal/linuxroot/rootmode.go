package linuxroot

import (
	"errors"
	"io/fs"
)

func rootPermissions(mode fs.FileMode) (fs.FileMode, error) {
	perm := mode.Perm()
	if perm&0022 != 0 || perm&0111 != 0111 {
		return 0, errors.New("published root must be searchable and not writable by group or others")
	}
	return perm, nil
}
