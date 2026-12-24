package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

func checkVMX(input io.Reader) error {
	scanner := bufio.NewScanner(input)
	efi := false
	for scanner.Scan() {
		key, value, found := strings.Cut(strings.TrimSpace(scanner.Text()), "=")
		if !found {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "bios.bootorder", "efi.bootorder":
			return fmt.Errorf("%s 强制指定了启动设备，可能盖过来宾的 BootNext。正常关机并备份 VMX 后移除此项；不要改成硬盘优先", strings.TrimSpace(key))
		case "firmware":
			if efi || !strings.EqualFold(strings.TrimSpace(value), `"efi"`) {
				return errors.New("VMX 未唯一指定 EFI 固件")
			}
			efi = true
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if !efi {
		return errors.New("未找到 EFI 固件设置")
	}
	return nil
}

func main() {
	path := flag.String("vmx", "", "只读检查待部署终端的 VMware Workstation .vmx 配置")
	flag.Parse()
	if *path == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	file, err := os.Open(*path)
	if err == nil {
		err = checkVMX(file)
		file.Close()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("通过：VMX 使用 EFI，未强制启动设备。仍须验证一次实际 Windows 启动。")
}
