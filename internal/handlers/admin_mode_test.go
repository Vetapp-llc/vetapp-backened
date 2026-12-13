package handlers

import (
	"bytes"
	"testing"
)

func TestMaskPhone(t *testing.T) {
	for in, want := range map[string]string{
		"+995599123456": "••• ••• 456",
		"599 12 34 56":  "••• ••• 456",
		"12":            "",
		"":              "",
	} {
		if got := maskPhone(in); got != want {
			t.Errorf("maskPhone(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMaskEmail(t *testing.T) {
	for in, want := range map[string]string{
		"giorgi@gmail.com": "g•••@gmail.com",
		"@x.ge":            "",
		"plain":            "",
	} {
		if got := maskEmail(in); got != want {
			t.Errorf("maskEmail(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAdminCodeHashBindsSession(t *testing.T) {
	a := adminCodeHash("secret", "session-a", "123456")
	if !bytes.Equal(a, adminCodeHash("secret", "session-a", "123456")) {
		t.Fatal("hash is not stable")
	}
	if bytes.Equal(a, adminCodeHash("secret", "session-b", "123456")) {
		t.Fatal("a code from one session must not unlock another")
	}
	if bytes.Equal(a, adminCodeHash("secret", "session-a", "123457")) {
		t.Fatal("different codes hash the same")
	}
}

func TestMoneyCents(t *testing.T) {
	for in, want := range map[string]int64{"40": 4000, "12.5": 1250, "12.50": 1250, "0.05": 5, "abc": -1, "": -1, "-5": -1} {
		if got := moneyCents(in); got != want {
			t.Errorf("moneyCents(%q) = %d, want %d", in, got, want)
		}
	}
}
