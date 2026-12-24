//go:build !linux

package main

import (
	"context"
	"errors"
)

func runPortableCommand(context.Context, portableRequest) (any, error) {
	return nil, errors.New("系统映像迁移仅可在 CloudOS Linux 维护环境运行")
}
func portableWorker(string) int { return 2 }
