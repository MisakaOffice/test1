package assistance

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
)

func tool() string {
	if runtime.GOOS == "windows" {
		return `C:\Windows\System32\quickassist.exe`
	}
	return "/usr/bin/rustdesk"
}

func Available() bool {
	info, err := os.Stat(tool())
	return err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0111 != 0)
}

func Guidance() string {
	if runtime.GOOS == "windows" {
		return "双方打开快速助手，通过可信渠道核对安全代码。仅在确认对方身份后共享，控制需另行允许。在快速助手中停止共享。"
	}
	return "双方打开 RustDesk，通过可信渠道核对身份并在本机手动接受。不要开启无人值守。在 RustDesk 中断开连接。"
}

func Launch() error {
	if !Available() {
		return errors.New("未安装兼容的本机协助程序")
	}
	command := exec.Command(tool())
	if err := command.Start(); err != nil {
		return err
	}
	go command.Wait()
	return nil
}
