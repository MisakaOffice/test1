package autojoin

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
)

var ErrPending = errors.New("awaiting administrator approval")

type Request struct {
	Secret     string `json:"secret"`
	Name       string `json:"name"`
	MAC        string `json:"mac"`
	OS         string `json:"os"`
	InstanceID string `json:"instance_id,omitempty"`
	Ticket     string `json:"ticket,omitempty"`
}

type Binding struct {
	InstanceID string `json:"instance_id,omitempty"`
	URL        string `json:"-"`
	Pin        string `json:"-"`
	Token      string `json:"terminal_token"`
	TerminalID int64  `json:"terminal_id"`
}

func NewSecret() string {
	var data [32]byte
	rand.Read(data[:])
	return hex.EncodeToString(data[:])
}
