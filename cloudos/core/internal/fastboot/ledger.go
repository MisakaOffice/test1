package fastboot

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

type Phase string

const (
	Preparing   Phase = "PREPARING"
	Ready       Phase = "READY"
	Cancelled   Phase = "CANCELLED"
	Consumed    Phase = "CONSUMED"
	Reconciling Phase = "RECONCILING"
	Done        Phase = "DONE"
	Hold        Phase = "HOLD"
)

type Transaction struct {
	ID, InstanceID, PoolID, Token, ManifestSHA256 string
	Phase                                         Phase
}

func (tx Transaction) valid() bool {
	for _, value := range []string{tx.ID, tx.InstanceID, tx.PoolID, tx.Token} {
		if len(value) != 32 || value == strings.Repeat("0", 32) || strings.ToLower(value) != value {
			return false
		}
		if _, err := hex.DecodeString(value); err != nil {
			return false
		}
	}
	if len(tx.ManifestSHA256) != 64 || tx.ManifestSHA256 == strings.Repeat("0", 64) || strings.ToLower(tx.ManifestSHA256) != tx.ManifestSHA256 {
		return false
	}
	_, err := hex.DecodeString(tx.ManifestSHA256)
	return err == nil
}

func canAdvance(from, to Phase) bool {
	switch from {
	case Preparing:
		return to == Ready || to == Hold
	case Ready:
		return to == Consumed || to == Cancelled || to == Hold
	case Consumed:
		return to == Reconciling || to == Hold
	case Reconciling:
		return to == Done || to == Hold
	}
	return false
}

func Start(dir string, tx Transaction) error {
	if tx.Phase != Preparing || !tx.valid() {
		return errors.New("invalid initial fastboot transaction")
	}
	root, err := openControl(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	count, err := ledgerSize(root)
	if err != nil {
		return err
	}
	if count != 0 {
		return errors.New("fastboot control directory already in use")
	}
	return appendRecord(root, 1, tx)
}

func Read(dir string) (Transaction, error) {
	root, err := openControl(dir)
	if err != nil {
		return Transaction{}, err
	}
	defer root.Close()
	tx, _, err := replay(root)
	return tx, err
}

func Advance(dir, id string, from, to Phase) error {
	if !canAdvance(from, to) {
		return errors.New("invalid fastboot transition")
	}
	root, err := openControl(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	tx, count, err := replay(root)
	if err != nil {
		return err
	}
	if tx.ID != id || tx.Phase != from {
		return errors.New("fastboot transaction or phase mismatch")
	}
	tx.Phase = to
	return appendRecord(root, count+1, tx)
}

func openControl(dir string) (*os.Root, error) {
	if dir == "" {
		return nil, errors.New("missing fastboot control directory")
	}
	dir = filepath.Clean(dir)
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("expected a real fastboot control directory")
	}
	return os.OpenRoot(dir)
}

const (
	maxRecords     = 5
	maxRecordBytes = 512
)

func recordNames(step int) (intent, commit string) {
	name := fmt.Sprintf("%02d", step)
	return name + ".intent", name + ".commit"
}

func ledgerSize(root *os.Root) (int, error) {
	dir, err := root.Open(".")
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	var names []string
	for len(names) <= 2*maxRecords {
		batch, err := dir.Readdirnames(2*maxRecords + 1 - len(names))
		names = append(names, batch...)
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
	}
	if len(names)%2 != 0 || len(names) > 2*maxRecords {
		return 0, errors.New("incomplete or unexpected fastboot ledger entries")
	}
	slices.Sort(names)
	for index := 0; index < len(names); index += 2 {
		intent, commit := recordNames(index/2 + 1)
		if names[index] != commit || names[index+1] != intent {
			return 0, errors.New("unexpected fastboot ledger names or gap")
		}
	}
	return len(names) / 2, nil
}

func replay(root *os.Root) (Transaction, int, error) {
	count, err := ledgerSize(root)
	if err != nil {
		return Transaction{}, 0, err
	}
	if count == 0 {
		return Transaction{}, 0, errors.New("empty fastboot ledger")
	}
	var current Transaction
	for step := 1; step <= count; step++ {
		next, err := readRecord(root, step)
		if err != nil {
			return Transaction{}, 0, fmt.Errorf("fastboot step %d: %w", step, err)
		}
		if step == 1 {
			if next.Phase != Preparing || !next.valid() {
				return Transaction{}, 0, errors.New("invalid fastboot origin")
			}
			current = next
			continue
		}
		if !canAdvance(current.Phase, next.Phase) {
			return Transaction{}, 0, errors.New("invalid fastboot history")
		}
		current.Phase = next.Phase
		if next != current {
			return Transaction{}, 0, errors.New("fastboot transaction changed")
		}
	}
	return current, count, nil
}

func recordBytes(step int, tx Transaction) string {
	body := fmt.Sprintf("P3v1 %d %s %s %s %s %s %s", step, tx.ID, tx.InstanceID, tx.PoolID, tx.Token, tx.ManifestSHA256, tx.Phase)
	return fmt.Sprintf("%s %x\n", body, sha256.Sum256([]byte(body)))
}

func readRecord(root *os.Root, step int) (Transaction, error) {
	intentName, commitName := recordNames(step)
	intent, err := root.Lstat(intentName)
	if err != nil {
		return Transaction{}, err
	}
	commit, err := root.Lstat(commitName)
	if err != nil {
		return Transaction{}, err
	}
	if !intent.Mode().IsRegular() || !commit.Mode().IsRegular() || !os.SameFile(intent, commit) {
		return Transaction{}, errors.New("unmatched fastboot commit")
	}
	file, err := root.Open(commitName)
	if err != nil {
		return Transaction{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxRecordBytes+1))
	if err != nil {
		return Transaction{}, err
	}
	fields := strings.Split(string(data), " ")
	if len(data) > maxRecordBytes || len(fields) != 9 {
		return Transaction{}, errors.New("invalid fastboot record size or fields")
	}
	tx := Transaction{ID: fields[2], InstanceID: fields[3], PoolID: fields[4], Token: fields[5], ManifestSHA256: fields[6], Phase: Phase(fields[7])}
	if string(data) != recordBytes(step, tx) {
		return Transaction{}, errors.New("invalid fastboot record version, sequence or checksum")
	}
	return tx, nil
}

func syncPublication(root *os.Root, file *os.File) error {
	if runtime.GOOS == "windows" {
		return file.Sync()
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func appendRecord(root *os.Root, step int, tx Transaction) error {
	intent, commit := recordNames(step)
	file, err := root.OpenFile(intent, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(recordBytes(step, tx))
	if err == nil {
		err = file.Sync()
	}
	if err == nil && runtime.GOOS != "windows" {
		err = syncPublication(root, file)
	}
	if err == nil {
		err = root.Link(intent, commit)
	}
	if err == nil {
		err = syncPublication(root, file)
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	got, err := readRecord(root, step)
	if err != nil {
		return err
	}
	if got != tx {
		return errors.New("fastboot commit readback mismatch")
	}
	return nil
}
