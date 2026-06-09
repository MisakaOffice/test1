package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

var tokenSecret = []byte("tci-cloud-desktop-dev-secret")

type AdminClaims struct {
	UserID   int64  `json:"user_id"`
	Username string `json:"username"`
	Nonce    string `json:"nonce"`
}

func HashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

func CheckPassword(hash, password string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

func IssueAdminToken(userID int64, username string) (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}

	claims := AdminClaims{
		UserID:   userID,
		Username: username,
		Nonce:    base64.RawURLEncoding.EncodeToString(nonce),
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}

	payloadText := base64.RawURLEncoding.EncodeToString(payload)
	signature := sign(payloadText)
	return payloadText + "." + signature, nil
}

func ParseAdminToken(token string) (AdminClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return AdminClaims{}, errors.New("invalid token format")
	}
	if !hmac.Equal([]byte(sign(parts[0])), []byte(parts[1])) {
		return AdminClaims{}, errors.New("invalid token signature")
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return AdminClaims{}, err
	}
	var claims AdminClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return AdminClaims{}, err
	}
	if claims.UserID == 0 || claims.Username == "" {
		return AdminClaims{}, fmt.Errorf("invalid token claims")
	}
	return claims, nil
}

func sign(payload string) string {
	mac := hmac.New(sha256.New, tokenSecret)
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
