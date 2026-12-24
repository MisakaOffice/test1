//go:build !windows && !linux

package linuxlan

func availableBytes(string) uint64 { return 0 }
