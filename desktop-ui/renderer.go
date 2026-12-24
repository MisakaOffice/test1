package desktopui

import (
	"os"
	"runtime"
)

func PrepareRenderer() { prepareRenderer(runtime.GOOS) }

func prepareRenderer(platform string) {
	if platform == "linux" && os.Getenv("MYGO_GPU") == "" {
		os.Setenv("MYGO_GPU", "1")
	}
}
