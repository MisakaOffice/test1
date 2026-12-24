package factorynative

import (
	"errors"
	"io/fs"
	"testing"
)

type bootTimeoutFixture struct {
	*efiFixture
	timeout  *uint16
	readErr  error
	writeErr error
	setValue *uint16
}

func (store *bootTimeoutFixture) bootMenuTimeout() (uint16, error) {
	if store.readErr != nil {
		return 0, store.readErr
	}
	if store.timeout == nil {
		return 0, fs.ErrNotExist
	}
	return *store.timeout, nil
}

func (store *bootTimeoutFixture) setBootMenuTimeout(value uint16) error {
	if store.writeErr != nil {
		return store.writeErr
	}
	store.setValue = &value
	if store.timeout != nil {
		*store.timeout = value
	}
	return nil
}

func TestNormalizeFirmwareTimeout(t *testing.T) {
	for _, test := range []struct {
		name     string
		current  *uint16
		readErr  error
		writeErr error
		changed  bool
		wantErr  bool
		want     *uint16
	}{
		{name: "missing", want: nil},
		{name: "already zero", current: uint16Ptr(0), want: uint16Ptr(0)},
		{name: "lower two", current: uint16Ptr(2), changed: true, want: uint16Ptr(0)},
		{name: "read failure", readErr: errors.New("efi"), wantErr: true},
		{name: "write failure", current: uint16Ptr(2), writeErr: errors.New("efi"), wantErr: true, want: uint16Ptr(2)},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &bootTimeoutFixture{efiFixture: &efiFixture{}, timeout: test.current}
			if test.readErr != nil {
				store.readErr = test.readErr
			}
			if test.writeErr != nil {
				store.writeErr = test.writeErr
			}
			changed, err := normalizeFirmwareTimeout(store)
			if (err != nil) != test.wantErr || changed != test.changed {
				t.Fatalf("changed=%t err=%v", changed, err)
			}
			if test.current == nil {
				if store.timeout != nil || store.setValue != nil {
					t.Fatalf("missing variable was created: %v %v", store.timeout, store.setValue)
				}
				return
			}
			if *test.current != *test.want {
				t.Fatalf("timeout=%d want=%d", *test.current, *test.want)
			}
			if test.changed && (store.setValue == nil || *store.setValue != 0) {
				t.Fatalf("set value=%v", store.setValue)
			}
		})
	}
}

func uint16Ptr(value uint16) *uint16 { return &value }
