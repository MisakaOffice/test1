package imagegrant

import (
	"errors"
	"io/fs"
	"os"
	"testing"
	"time"
)

func TestSingleUseBoundGrant(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	now := time.Unix(1800000000, 0)
	if err := issue(root, "win", "publish", now); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range [][2]string{{"win", "discard"}, {"other", "publish"}, {"../win", "publish"}} {
		if consume(root, invalid[0], invalid[1], now) == nil {
			t.Fatal(invalid)
		}
	}
	if err := consume(root, "win", "publish", now); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(consume(root, "win", "publish", now), fs.ErrNotExist) {
		t.Fatal("replayed grant")
	}
	if err := issue(root, "win", "update", now); err != nil {
		t.Fatal(err)
	}
	if consume(root, "win", "update", now.Add(121*time.Second)) == nil {
		t.Fatal("expired grant")
	}
}
