package guestrepair

import (
	"strings"
	"testing"
)

func TestParseIntentAccepts(t *testing.T) {
	cases := map[string]string{
		"repair:abc\n":                             "abc",
		"repair:A\n":                               "A",
		"repair:7da5c943-777c-4d8e\n":              "7da5c943-777c-4d8e",
		"repair:node_01.site-2\n":                  "node_01.site-2",
		"repair:" + strings.Repeat("x", 64) + "\n": strings.Repeat("x", 64),
	}
	for input, want := range cases {
		got, ok := ParseIntent([]byte(input))
		if !ok || got != want {
			t.Errorf("ParseIntent(%q) = %q, %v; want %q, true", input, got, ok, want)
		}
	}
}

func TestParseIntentRejects(t *testing.T) {
	cases := []string{
		"",
		"\n",
		"repair:\n",
		"repair:abc",
		"repair:abc\r\n",
		"repair:abc\n\n",
		"Repair:abc\n",
		"repair abc\n",
		"repair:-abc\n",
		"repair:.abc\n",
		"repair:a bc\n",
		"repair:a/bc\n",
		"repair:a:bc\n",
		"repair:abc\x00\n",
		"repair:ab\xc3\xa9\n",
		"repair:" + strings.Repeat("x", 65) + "\n",
		"update:abc\n",
		" repair:abc\n",
	}
	for _, input := range cases {
		if got, ok := ParseIntent([]byte(input)); ok {
			t.Errorf("ParseIntent(%q) = %q, true; want rejection", input, got)
		}
	}
}

func TestParseIntentNilAndOversized(t *testing.T) {
	if _, ok := ParseIntent(nil); ok {
		t.Fatal("nil payload accepted")
	}
	payload := append([]byte("repair:abc\n"), make([]byte, 4096)...)
	if _, ok := ParseIntent(payload); ok {
		t.Fatal("padded payload accepted")
	}
}
