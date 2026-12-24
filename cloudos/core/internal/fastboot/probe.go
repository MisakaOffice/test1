package fastboot

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
)

type ProbeInput struct {
	PoolID, InstanceID, ESP string
	BCD, Manager            []byte
}

func RecordProbeResult(dir string, ticket []byte) error {
	tx, err := Read(dir)
	if err != nil {
		return err
	}
	if tx.Phase != Ready {
		return errors.New("probe is not awaiting a result")
	}
	if len(ticket) == 33 && hex.EncodeToString(ticket[1:]) == tx.ManifestSHA256 {
		switch ticket[0] {
		case 2:
			return Advance(dir, tx.ID, Ready, Consumed)
		case 3:
			return Advance(dir, tx.ID, Ready, Cancelled)
		}
	}
	return errors.Join(errors.New("missing or mismatched probe consumption"), Advance(dir, tx.ID, Ready, Hold))
}

func PrepareProbe(dir string, input ProbeInput) ([]byte, error) {
	if !bytes.HasPrefix(input.BCD, []byte("regf")) || !bytes.HasPrefix(input.Manager, []byte("MZ")) || len(input.BCD) > 1<<20 || len(input.Manager) > 16<<20 {
		return nil, errors.New("invalid offline BCD or EFI fixture")
	}
	var permit [136]byte
	copy(permit[:], "CLOUDQA1")
	rand.Read(permit[8:24])
	seen := make(map[string]bool)
	for index, id := range []string{input.PoolID, input.InstanceID, input.ESP} {
		raw, err := hex.DecodeString(id)
		if err != nil || len(raw) != 16 || hex.EncodeToString(raw) != id || bytes.Equal(raw, make([]byte, 16)) || seen[id] {
			return nil, errors.New("invalid or duplicate probe identity")
		}
		seen[id] = true
		copy(permit[24+16*index:], raw)
	}
	bcd, manager := sha256.Sum256(input.BCD), sha256.Sum256(input.Manager)
	copy(permit[72:], bcd[:])
	copy(permit[104:], manager[:])
	digest := sha256.Sum256(permit[:])
	var token [16]byte
	rand.Read(token[:])
	tx := Transaction{ID: hex.EncodeToString(permit[8:24]), PoolID: input.PoolID, InstanceID: input.InstanceID,
		Token: hex.EncodeToString(token[:]), ManifestSHA256: hex.EncodeToString(digest[:]), Phase: Preparing}
	if err := Start(dir, tx); err != nil {
		return nil, err
	}
	if err := Advance(dir, tx.ID, Preparing, Ready); err != nil {
		return nil, err
	}
	return permit[:], nil
}
