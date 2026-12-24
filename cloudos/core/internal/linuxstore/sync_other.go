//go:build !linux

package linuxstore

import "os"

func syncDirectory(*os.Root, string) error { return nil }
