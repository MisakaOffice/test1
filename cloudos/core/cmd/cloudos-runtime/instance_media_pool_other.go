//go:build !linux

package main

import (
	"context"
	"errors"
)

func withInstalledLinuxMedia(context.Context, bool, func(linuxMediaPool) error) error {
	return errors.New("注册的 Linux 系统池仅在已安装的 CloudOS 上可用")
}
