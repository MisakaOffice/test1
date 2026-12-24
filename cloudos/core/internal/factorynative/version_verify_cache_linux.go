package factorynative

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"syscall"

	"clouddesktop/cloudos/core/internal/baseline"
)

const verifyReceipt = "published-image.verify"

type versionVerifyCache struct {
	root       *os.Root
	key        [32]byte
	generation string
}

func (cache *versionVerifyCache) verify(name string, registered, observed baseline.Artifact, verify func() error) error {
	if cache == nil {
		return verify()
	}
	message, err := json.Marshal([]any{"cloudos/full-image-verification/v1", cache.generation, name, registered, observed})
	if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, cache.key[:])
	mac.Write(message)
	expected := mac.Sum(nil)
	file, err := cache.root.OpenFile(verifyReceipt, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err == nil {
		info, statErr := file.Stat()
		var receipt [sha256.Size]byte
		valid := statErr == nil && info.Mode().IsRegular() && info.Mode().Perm() == 0600 && info.Size() == sha256.Size
		if valid {
			_, err = io.ReadFull(file, receipt[:])
			valid = err == nil && hmac.Equal(receipt[:], expected)
		}
		file.Close()
		if valid {
			return nil
		}
	}
	if err := verify(); err != nil {
		return err
	}
	tmp := ".verify-" + rand.Text()
	out, err := cache.root.OpenFile(tmp, os.O_WRONLY|os.O_EXCL|os.O_CREATE, 0600)
	if err == nil {
		defer cache.root.Remove(tmp)
		if errors.Join(writeAll(out, expected), out.Sync(), out.Close()) == nil && cache.root.Rename(tmp, verifyReceipt) == nil {
			_ = syncFactoryDir(cache.root)
		}
	}
	return nil
}
