package handlers

import (
	"testing"
	"time"
)

func TestTrialExpiry(t *testing.T) {
	cases := map[string]string{
		"2026-12-06": "2027-03-06",
		"2026-11-30": "2027-02-28", // February is shorter
		"2027-11-30": "2028-02-29", // leap year
		"2026-10-31": "2027-01-31",
		"2026-03-31": "2026-06-30",
	}
	for start, want := range cases {
		now, _ := time.ParseInLocation("2006-01-02 15:04", start+" 23:30", georgia)
		if got := trialExpiry(now).Format("2006-01-02"); got != want {
			t.Errorf("trialExpiry(%s) = %s, want %s", start, got, want)
		}
	}
	// 20:30 UTC on 5 Dec is already 6 Dec in Tbilisi.
	if got := trialExpiry(time.Date(2026, 12, 5, 20, 30, 0, 0, time.UTC)).Format("2006-01-02"); got != "2027-03-06" {
		t.Errorf("Tbilisi date not used: %s", got)
	}
	now, _ := time.ParseInLocation("2006-01-02", "2026-12-06", georgia)
	if d := trialDays(now); d != 90 {
		t.Errorf("trialDays = %d, want 90", d)
	}
}
