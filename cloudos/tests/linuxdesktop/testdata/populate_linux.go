package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
)

func copyImage(source, target string, size int64) (string, error) {
	input, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer input.Close()
	file, err := os.OpenFile(target, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer file.Close()
	buffer := make([]byte, 1<<20)
	zero := make([]byte, len(buffer))
	digest := sha256.New()
	for offset := int64(0); offset < size; {
		chunk := buffer[:min(int64(len(buffer)), size-offset)]
		if _, err := io.ReadFull(input, chunk); err != nil {
			return "", err
		}
		digest.Write(chunk)
		if !bytes.Equal(chunk, zero[:len(chunk)]) {
			if _, err := file.WriteAt(chunk, offset); err != nil {
				return "", err
			}
		}
		offset += int64(len(chunk))
	}
	if err := file.Truncate(size); err != nil {
		return "", err
	}
	if err := file.Sync(); err != nil {
		return "", err
	}
	check := sha256.New()
	n, err := io.Copy(check, file)
	if err != nil || n != size || !bytes.Equal(check.Sum(nil), digest.Sum(nil)) {
		return "", errors.New("population readback mismatch")
	}
	return hex.EncodeToString(check.Sum(nil)), nil
}

func main() {
	if len(os.Args) != 4 {
		os.Exit(2)
	}
	size, err := strconv.ParseInt(os.Args[3], 10, 64)
	if err != nil || size <= 0 {
		os.Exit(2)
	}
	sum, err := copyImage(os.Args[1], os.Args[2], size)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("QA_POPULATED_FILE", os.Args[2], size, sum)
}
