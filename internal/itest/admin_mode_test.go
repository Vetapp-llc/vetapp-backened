package itest

import (
	"fmt"
	"net/http"
	"testing"
)

// Revenue, prices, promo and staff changes need the clinic owner (or an
// admin they promoted) in an unlocked session; viewing staff does not.
func TestClinicAdminModeGate(t *testing.T) {
	reset(t)

	r := call(t, vetA, "GET", "/api/stats/clinic", nil)
	expect(t, r, http.StatusForbidden)
	if c := errCode(t, r); c != "admin_mode_required" {
		t.Errorf("owner, locked: code %q", c)
	}
	r = call(t, vetA2, "GET", "/api/stats/clinic", nil)
	expect(t, r, http.StatusForbidden)
	if c := errCode(t, r); c != "clinic_admin_only" {
		t.Errorf("plain vet: code %q", c)
	}
	expect(t, call(t, vetA2, "GET", "/api/staff", nil), http.StatusOK)
	expect(t, call(t, vetA2, "POST", "/api/prices", map[string]string{"name": "x", "price": "1"}), http.StatusForbidden)

	unlockAdminMode(t, vetA)
	expect(t, call(t, vetA, "GET", "/api/stats/clinic", nil), http.StatusOK)

	// The owner promotes vetA2; vetA2 still has to unlock their own session.
	expect(t, call(t, vetA, "PUT", fmt.Sprintf("/api/staff/%d/admin", vetA2), map[string]bool{"admin": true}), http.StatusOK)
	r = call(t, vetA2, "GET", "/api/stats/clinic", nil)
	expect(t, r, http.StatusForbidden)
	if c := errCode(t, r); c != "admin_mode_required" {
		t.Errorf("promoted, locked: code %q", c)
	}
	unlockAdminMode(t, vetA2)
	expect(t, call(t, vetA2, "GET", "/api/stats/clinic", nil), http.StatusOK)
	// A promoted admin cannot promote or demote; only the owner can.
	expect(t, call(t, vetA2, "PUT", fmt.Sprintf("/api/staff/%d/admin", vetA2), map[string]bool{"admin": false}), http.StatusForbidden)

	// Another clinic's owner is not this clinic's admin.
	unlockAdminMode(t, vetB)
	expect(t, call(t, vetB, "PUT", fmt.Sprintf("/api/staff/%d/admin", vetA2), map[string]bool{"admin": false}), http.StatusNotFound)
}
