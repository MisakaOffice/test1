package vhdhandoff

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	PendingName = "pending.json"
	MaxBytes    = 4096
	MaxLifetime = 15 * time.Minute
)

var (
	uuidText  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	ownerText = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	sidText   = regexp.MustCompile(`^S-1-5-21(-[1-9][0-9]{0,9}){4}$`)
	nonceText = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

type Claim struct {
	CachePARTUUID string `json:"cache_partuuid"`
	OwnerID       string `json:"owner_id"`
	WindowsSID    string `json:"windows_sid"`
	DiskID        string `json:"disk_id"`
	DataPARTUUID  string `json:"data_partuuid"`
	Nonce         string `json:"nonce"`
	ExpiresUnix   int64  `json:"expires_unix"`
}

type packet struct {
	Protocol int    `json:"protocol"`
	Claim    Claim  `json:"claim"`
	MAC      string `json:"mac"`
}

func ValidUUID(value string) bool {
	return uuidText.MatchString(value) && value != "00000000-0000-0000-0000-000000000000"
}

func ValidOwner(value string) bool { return ownerText.MatchString(value) }

func ValidSID(value string) bool {
	if !sidText.MatchString(value) {
		return false
	}
	for _, number := range strings.Split(value, "-")[4:] {
		if _, err := strconv.ParseUint(number, 10, 32); err != nil {
			return false
		}
	}
	return true
}

func NewNonce() string {
	var entropy [16]byte
	_, _ = rand.Read(entropy[:])
	return hex.EncodeToString(entropy[:])
}

func validate(claim Claim, key []byte, now time.Time) error {
	if len(key) != sha256.Size || bytes.Equal(key, make([]byte, sha256.Size)) {
		return errors.New("invalid terminal handoff key")
	}
	if !ValidUUID(claim.CachePARTUUID) || !ValidUUID(claim.DiskID) || !ValidUUID(claim.DataPARTUUID) ||
		claim.CachePARTUUID == claim.DataPARTUUID || !ValidOwner(claim.OwnerID) || !ValidSID(claim.WindowsSID) || !nonceText.MatchString(claim.Nonce) {
		return errors.New("invalid handoff identities")
	}
	if claim.ExpiresUnix <= now.Unix() || claim.ExpiresUnix > now.Add(MaxLifetime).Unix() {
		return errors.New("expired or out-of-window data disk handoff")
	}
	return nil
}

func authenticate(claim Claim, key []byte) []byte {
	payload, _ := json.Marshal(claim)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("cloudos-native-personal-disk/v1\x00"))
	_, _ = mac.Write(payload)
	return mac.Sum(nil)
}

func Encode(claim Claim, key []byte, now time.Time) ([]byte, error) {
	if err := validate(claim, key, now); err != nil {
		return nil, err
	}
	return json.Marshal(packet{Protocol: 1, Claim: claim, MAC: hex.EncodeToString(authenticate(claim, key))})
}

func Decode(data, key []byte, now time.Time) (Claim, error) {
	var message packet
	if len(data) > MaxBytes || json.Unmarshal(data, &message) != nil || message.Protocol != 1 {
		return Claim{}, errors.New("invalid data disk handoff packet")
	}
	canonical, _ := json.Marshal(message)
	if !bytes.Equal(data, canonical) {
		return Claim{}, errors.New("noncanonical data disk handoff packet")
	}
	if err := validate(message.Claim, key, now); err != nil {
		return Claim{}, err
	}
	if !hmac.Equal([]byte(message.MAC), []byte(hex.EncodeToString(authenticate(message.Claim, key)))) {
		return Claim{}, errors.New("data disk handoff authentication failed")
	}
	return message.Claim, nil
}
