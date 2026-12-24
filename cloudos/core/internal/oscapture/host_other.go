//go:build !linux

package oscapture

import "context"

func List(context.Context) (Inventory, error) { return Inventory{}, errUnsupportedHost }

func Export(context.Context, Request) (Result, error) { return Result{}, errUnsupportedHost }
