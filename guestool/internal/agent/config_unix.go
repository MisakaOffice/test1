//go:build !windows

package agent

import "os"

func privateTemp(dir string) (*os.File, error) {
	return os.CreateTemp(dir, ".guestool-*")
}
