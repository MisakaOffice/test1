package guestrepair

import "strings"

const (
	ServiceName        = "CloudOSGuestRepair"
	IntentVariableName = "CloudOSBootIntent"
	IntentVendorGUID   = "{7c1f5a2e-3d8b-4e61-9f0a-5b2c8d4e1a37}"

	intentPrefix      = "repair:"
	maxSystemIDLength = 64
)

func ParseIntent(data []byte) (string, bool) {
	if len(data) > len(intentPrefix)+maxSystemIDLength+1 {
		return "", false
	}
	for _, octet := range data {
		if octet >= 0x80 {
			return "", false
		}
	}
	text := string(data)
	if !strings.HasPrefix(text, intentPrefix) || !strings.HasSuffix(text, "\n") {
		return "", false
	}
	systemID := text[len(intentPrefix) : len(text)-1]
	if !validSystemID(systemID) {
		return "", false
	}
	return systemID, true
}

func validSystemID(systemID string) bool {
	if len(systemID) == 0 || len(systemID) > maxSystemIDLength {
		return false
	}
	for index := 0; index < len(systemID); index++ {
		char := systemID[index]
		alnum := (char >= 'A' && char <= 'Z') || (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9')
		if alnum {
			continue
		}
		if index == 0 {
			return false
		}
		if char != '.' && char != '_' && char != '-' {
			return false
		}
	}
	return true
}
