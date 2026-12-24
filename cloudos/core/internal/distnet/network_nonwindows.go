//go:build !windows

package distnet

import "syscall"

const connectionRefused = syscall.ECONNREFUSED
