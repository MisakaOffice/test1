package auth

import "testing"

func TestHashPasswordVerifiesMatchingPassword(t *testing.T) {
	hash, err := HashPassword("admin123")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}

	if !CheckPassword(hash, "admin123") {
		t.Fatal("expected password to verify")
	}
}

func TestHashPasswordRejectsDifferentPassword(t *testing.T) {
	hash, err := HashPassword("admin123")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}

	if CheckPassword(hash, "wrong") {
		t.Fatal("expected different password to fail verification")
	}
}

func TestIssueAndParseAdminToken(t *testing.T) {
	token, err := IssueAdminToken(42, "admin")
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}

	claims, err := ParseAdminToken(token)
	if err != nil {
		t.Fatalf("parse token: %v", err)
	}

	if claims.UserID != 42 || claims.Username != "admin" {
		t.Fatalf("unexpected claims: %+v", claims)
	}
}
