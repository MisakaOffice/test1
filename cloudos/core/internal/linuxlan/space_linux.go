package linuxlan

import (
	"math"
	"syscall"
)

func availableBytes(dir string) uint64 {
	var stat syscall.Statfs_t
	if syscall.Statfs(dir, &stat) != nil || stat.Bsize <= 0 || stat.Bavail > stat.Blocks || stat.Bavail > math.MaxUint64/uint64(stat.Bsize) {
		return 0
	}
	return stat.Bavail * uint64(stat.Bsize)
}
