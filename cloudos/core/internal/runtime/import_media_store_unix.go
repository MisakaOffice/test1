//go:build !windows

package runtime

func importMediaPlatformDiskFull(_ error) bool { return false }
