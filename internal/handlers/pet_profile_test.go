package handlers

import (
	"strings"
	"testing"
	"time"
)

func TestParseWeight(t *testing.T) {
	ok := map[string]string{
		"":       "",
		" ":      "",
		"4":      "4",
		"4.5":    "4.5",
		"4,5":    "4.5",
		"4.50":   "4.5",
		"12.00":  "12",
		"0.3":    "0.3",
		"0,05":   "0.05",
		"007":    "7",
		"999.99": "999.99",
		" 30 ":   "30",
	}
	for in, want := range ok {
		got, err := parseWeight(in)
		if err != nil || got != want {
			t.Errorf("parseWeight(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"0", "0.0", "00", "1000", "4.555", "-3", "abc", "4kg", "4.5.1", "1e3", ".5"} {
		if got, err := parseWeight(in); err == nil {
			t.Errorf("parseWeight(%q) = %q; want an error", in, got)
		}
	}
}

func TestCleanNotes(t *testing.T) {
	if got, err := cleanNotes("  bites  \n"); err != nil || got != "bites" {
		t.Errorf("cleanNotes trimmed = %q, %v", got, err)
	}
	// The limit counts characters, not bytes: Georgian letters are 3 bytes.
	if _, err := cleanNotes(strings.Repeat("ა", maxCardNotes)); err != nil {
		t.Errorf("2000 Georgian letters rejected: %v", err)
	}
	if _, err := cleanNotes(strings.Repeat("a", maxCardNotes+1)); err == nil {
		t.Error("2001 characters accepted")
	}
}

func TestValidDeathDate(t *testing.T) {
	today := time.Now().In(georgia)
	for _, s := range []string{"", "2020-01-31", today.Format("2006-01-02")} {
		if !validDeathDate(s) {
			t.Errorf("validDeathDate(%q) = false", s)
		}
	}
	for _, s := range []string{"2020-13-01", "31.01.2020", "tomorrow", today.AddDate(0, 0, 3).Format("2006-01-02")} {
		if validDeathDate(s) {
			t.Errorf("validDeathDate(%q) = true", s)
		}
	}
}

func TestPersonalIDForms(t *testing.T) {
	cases := map[string][]string{
		"01001000000":   {"1001000000", "01001000000"},
		" 01001000000 ": {"1001000000", "01001000000"},
		"1001000000":    {"1001000000", "01001000000"},
		"61001000000":   {"61001000000"},
		"000":           {"000"},
		"P1234567":      {"P1234567"},
		// Letters make a document number: a leading zero is significant.
		"0A12345": {"0A12345"},
		"   ":     nil,
		"":        nil,
	}
	for in, want := range cases {
		got := personalIDForms(in)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("personalIDForms(%q) = %v; want %v", in, got, want)
		}
	}
	// Both spellings of one ID share a profile row.
	if ownerKey("01001000000") != ownerKey("1001000000") {
		t.Error("ownerKey differs between spellings of one ID")
	}
	if ownerKey("0A12345") == ownerKey("A12345") {
		t.Error("two document numbers share a key")
	}
	if _, err := cleanNotes("a\x00b"); err == nil {
		t.Error("NUL accepted in notes")
	}
}
