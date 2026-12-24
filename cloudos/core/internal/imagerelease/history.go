package imagerelease

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const MaxRecords = 1024

var systemIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

type Record struct {
	SystemID  string `json:"systemID"`
	V0Digest  string `json:"v0Digest"`
	LineageID string `json:"lineageID"`
	Revision  uint64 `json:"revision"`
	ParentID  string `json:"parentID"`
	V1Digest  string `json:"v1Digest"`
	ID        string `json:"id,omitempty"`
}

type History struct {
	Records []Record `json:"records"`
}

func ValidSystemID(systemID string) bool { return systemIDPattern.MatchString(systemID) }

func New(systemID, v0Digest, lineageID, v1Digest string) (History, error) {
	record := Record{SystemID: systemID, V0Digest: v0Digest, LineageID: lineageID, Revision: 1, V1Digest: v1Digest}
	record.ID = record.canonicalID()
	history := History{Records: []Record{record}}
	if err := history.Validate(); err != nil {
		return History{}, err
	}
	return history, nil
}

func (history History) Append(v1Digest string) (History, error) {
	if err := history.Validate(); err != nil {
		return History{}, err
	}
	head, ok := history.Latest()
	if !ok || len(history.Records) >= MaxRecords || !validHex(v1Digest, sha256.Size) {
		return History{}, errors.New("cannot append release: missing parent, invalid V1 digest, or history limit reached")
	}
	head.Revision, head.ParentID, head.V1Digest = head.Revision+1, head.ID, v1Digest
	head.ID = head.canonicalID()
	return History{Records: append(slices.Clone(history.Records), head)}, nil
}

func (history History) Latest() (Record, bool) {
	if len(history.Records) == 0 {
		return Record{}, false
	}
	return history.Records[len(history.Records)-1], true
}

func (history History) Clone() History { return History{Records: slices.Clone(history.Records)} }

func (history History) Equal(other History) bool { return slices.Equal(history.Records, other.Records) }

func (history History) Validate() error {
	if len(history.Records) > MaxRecords {
		return errors.New("release history limit reached")
	}
	var prior Record
	for index, record := range history.Records {
		if index == 0 && (!ValidSystemID(record.SystemID) || !validHex(record.V0Digest, sha256.Size) || !validHex(record.LineageID, 16)) ||
			index > 0 && (record.SystemID != prior.SystemID || record.V0Digest != prior.V0Digest || record.LineageID != prior.LineageID) ||
			record.Revision != uint64(index)+1 || record.ParentID != prior.ID || !validHex(record.V1Digest, sha256.Size) || record.ID != record.canonicalID() {
			return fmt.Errorf("invalid release record at revision %d", index+1)
		}
		prior = record
	}
	return nil
}

func (history History) Match(systemID, v0Digest, v1Digest string) error {
	if err := history.MatchImage(systemID, v1Digest); err != nil {
		return err
	}
	if head, _ := history.Latest(); head.V0Digest != v0Digest {
		return errors.New("release head does not match the V0 lineage")
	}
	return nil
}

// MatchImage verifies the system and the V1 digest of the head record without
// comparing V0. The V0 lineage recorded in the history is compared separately
// by callers because a compacted V0 keeps its lineage but not its file digest.
func (history History) MatchImage(systemID, v1Digest string) error {
	if err := history.Validate(); err != nil {
		return err
	}
	if head, ok := history.Latest(); !ok || head.SystemID != systemID || head.V1Digest != v1Digest {
		return errors.New("release head does not match system and V1 digest")
	}
	return nil
}

func (record Record) canonicalID() string {
	record.ID = ""
	data, _ := json.Marshal(record)
	digest := sha256.Sum256(append([]byte("cloudos/image-release/v1\x00"), data...))
	return hex.EncodeToString(digest[:])
}

func validHex(value string, size int) bool {
	if len(value) != 2*size || value != strings.ToLower(value) || value == strings.Repeat("0", 2*size) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

type Relation string

const (
	Unknown       Relation = "unknown"
	Same          Relation = "same"
	Behind        Relation = "behind"
	Ahead         Relation = "ahead"
	Conflict      Relation = "conflict"
	DifferentBase Relation = "different-base"
)

type Comparison struct {
	Relation Relation `json:"relation"`
	Distance uint64   `json:"distance"`
}

func Compare(local, target History) Comparison {
	current, currentOK := local.Latest()
	wanted, wantedOK := target.Latest()
	if !currentOK || !wantedOK || local.Validate() != nil || target.Validate() != nil {
		return Comparison{Relation: Unknown}
	}
	if current.SystemID != wanted.SystemID || current.V0Digest != wanted.V0Digest {
		return Comparison{Relation: DifferentBase}
	}
	if current.ID == wanted.ID {
		return Comparison{Relation: Same}
	}
	if current.Revision < wanted.Revision && target.Records[current.Revision-1].ID == current.ID {
		return Comparison{Relation: Behind, Distance: wanted.Revision - current.Revision}
	}
	if current.Revision > wanted.Revision && local.Records[wanted.Revision-1].ID == wanted.ID {
		return Comparison{Relation: Ahead, Distance: current.Revision - wanted.Revision}
	}
	return Comparison{Relation: Conflict}
}
