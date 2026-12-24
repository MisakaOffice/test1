package main

import (
	"context"
	"fmt"
	"os"

	"clouddesktop/cloudos/core/internal/factorynative"
)

func main() {
	if len(os.Args) != 6 || os.Args[1] != "--offline-copy" || os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, "root only: cloudos-cache-migrate --offline-copy P3 WINCACHE ESP NEW_HELPER_DIR")
		os.Exit(2)
	}
	if err := factorynative.MigrateOfflineCache(context.Background(), os.Args[2], os.Args[3], os.Args[4], os.Args[5]); err != nil {
		fmt.Fprintln(os.Stderr, "migration failed; discard offline copy:", err)
		os.Exit(1)
	}
	fmt.Println("WINCACHE_LAYOUT_VERIFIED")
}
