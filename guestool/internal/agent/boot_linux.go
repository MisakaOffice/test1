package agent

import (
	"errors"
	"os"
	"strings"
)

func bootID() (string, error) {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(data))
	if len(value) != 36 || value == "00000000-0000-0000-0000-000000000000" {
		return "", errors.New("invalid kernel boot ID")
	}
	for index, char := range value {
		switch index {
		case 8, 13, 18, 23:
			if char != '-' {
				return "", errors.New("invalid kernel boot ID")
			}
		default:
			if !strings.ContainsRune("0123456789abcdef", char) {
				return "", errors.New("invalid kernel boot ID")
			}
		}
	}
	return value, nil
}
