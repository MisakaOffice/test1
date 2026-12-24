package main

import (
	"fmt"
	"os"

	"clouddesktop/cloudos/core/internal/imagegrant"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: cloudos-image-authorize <system-id> <update|resume|publish|discard|rollback|import|export>")
		os.Exit(2)
	}
	if err := imagegrant.Issue(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("已授权该系统的这一项操作；两分钟内在 CloudOS 菜单执行一次。")
}
