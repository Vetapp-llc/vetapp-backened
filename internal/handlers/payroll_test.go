package handlers

import "testing"

func TestFixedPay(t *testing.T) {
	p := teamProfile{Salary: "3000", EmployedFrom: "2026-04-16"}
	if got := fixedPay(p, "2026-04-01", "2026-04-30"); got != 150000 {
		t.Fatal(got)
	}
	if got := fixedPay(p, "2026-04-01", "2026-05-31"); got != 450000 {
		t.Fatal(got)
	}
	if got := fixedPay(p, "2026-05-01", "2026-05-12") + fixedPay(p, "2026-05-13", "2026-05-31"); got != 300000 {
		t.Fatal(got)
	}
	p.Inactive = true
	if got := fixedPay(p, "2026-04-01", "2026-04-30"); got != 0 {
		t.Fatal(got)
	}
	p.EmployedTo = "2026-04-20"
	if got := fixedPay(p, "2026-04-01", "2026-05-31"); got != 50000 {
		t.Fatal(got)
	}
}

func TestNegativeCommissionRounding(t *testing.T) {
	if commission(-105, 1000) != -11 {
		t.Fatal("refund did not reverse commission")
	}
}
