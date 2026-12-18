package itest

import (
	"fmt"
	"strings"
	"testing"

	"vetapp-backend/internal/models"
)

// Regression tests for the pre-deploy review (Neon, Dec 2026).

// Old owners often have pets under different numbers. Any known number
// (or none) registers the next pet; only a brand-new number is refused.
func TestPetCreateOwnerWithSeveralPhones(t *testing.T) {
	reset(t)
	const owner = "12312312312"
	for _, phone := range []string{"599111111", "599222222"} {
		must(t, db.Create(&models.Pet{Name: "old " + phone, UUID: owner, Phone: phone, Vet: clinicA, Pet: "ძაღლი"}).Error)
	}
	create := func(phone string) resp {
		return call(t, vetA, "POST", "/api/pets", map[string]any{"name": "new", "uuid": owner, "pet": "ძაღლი", "phone": phone})
	}
	expect(t, create("599111111"), 201)
	expect(t, create("599222222"), 201)
	r := create("")
	expect(t, r, 201)
	var p struct{ ID string }
	r.json(t, &p)
	var stored models.Pet
	must(t, db.Where("id = ?", p.ID).Take(&stored).Error)
	if stored.Phone == "" {
		t.Fatal("an empty phone should take one of the owner's numbers")
	}
	r = create("599333333")
	expect(t, r, 409)
	if !strings.Contains(string(r.Body), "primary_phone_required") {
		t.Fatal(string(r.Body))
	}
}

// App-only columns on synced tables must not mark a MySQL row as edited.
func TestSyncIgnoresAppOnlyColumns(t *testing.T) {
	reset(t)
	legacy := insertProc(t, models.Procedure{ID: 500777, UUID: fmt.Sprint(petA), TP: 12, SK: clinicA})
	must(t, db.Exec(`DELETE FROM app_changes WHERE table_name='vaccination' AND row_id=?`, legacy.ID).Error)
	must(t, db.Exec(`UPDATE vaccination SET vetapp_branch='East', vetapp_start='10:00' WHERE id=?`, legacy.ID).Error)
	var n int64
	must(t, db.Raw(`SELECT count(*) FROM app_changes WHERE table_name='vaccination' AND row_id=?`, legacy.ID).Scan(&n).Error)
	if n != 0 {
		t.Fatal("an app-only column change was tracked for the nightly push")
	}
	must(t, db.Exec(`UPDATE vaccination SET coment='edited' WHERE id=?`, legacy.ID).Error)
	must(t, db.Raw(`SELECT count(*) FROM app_changes WHERE table_name='vaccination' AND row_id=?`, legacy.ID).Scan(&n).Error)
	if n != 1 {
		t.Fatal("a real edit must still be tracked")
	}
	// No foreign keys from app tables to synced ones: the sync renumbers rows.
	var fks int64
	must(t, db.Raw(`SELECT count(*) FROM pg_constraint c JOIN pg_class s ON s.oid=c.conrelid JOIN pg_namespace n ON n.oid=s.relnamespace
		JOIN pg_class d ON d.oid=c.confrelid WHERE c.contype='f' AND n.nspname='vetapp_private'
		AND d.relname IN ('vaccination','operationdate','paymethod','shop','pets','memberlogin_members')`).Scan(&fks).Error)
	if fks != 0 {
		t.Fatalf("%d foreign keys from vetapp_private to synced tables", fks)
	}
}

// A branch admin's phone receives admin-mode codes: changing it needs admin mode.
func TestBranchAdminPhoneChangeNeedsAdminMode(t *testing.T) {
	reset(t)
	must(t, db.Exec(`INSERT INTO vetapp_private.team(zip,vet_id,profile) VALUES(?,?,?::jsonb)`, clinicA, vetA2,
		`{"shifts":[{"branch":"North"},{"branch":"South"}],"access":{"North":{"role":"vet"},"South":{"role":"admin"}}}`).Error)
	for _, branch := range []string{"North", "South", ""} {
		r := callWithHeader(t, vetA2, "PUT", "/api/auth/me", map[string]string{"phone": "599888777"}, "X-Vetapp-Branch", branch)
		expect(t, r, 403)
	}
	// Other fields stay editable.
	expect(t, call(t, vetA2, "PUT", "/api/auth/me", map[string]string{"first_name": "ნინო"}), 200)
}

// The password lock applies to PIN sign-in for a legacy account without email.
func TestPinLoginHonoursLockWithoutEmail(t *testing.T) {
	reset(t)
	h, err := auth.HashPassword("local-test-password")
	must(t, err)
	must(t, db.Model(&models.User{}).Where("id=?", vetA2).Updates(map[string]any{"password_hash": h, "email": ""}).Error)
	var u models.User
	must(t, db.Take(&u, vetA2).Error)
	pid := strings.TrimSpace(u.LastName)
	expect(t, call(t, vetA2, "PUT", "/api/auth/pin", map[string]string{"current_password": "local-test-password", "pin": "5926"}), 200)
	var d struct {
		Token string `json:"device_token"`
	}
	r := call(t, vetA, "POST", "/api/auth/device", map[string]string{})
	expect(t, r, 200)
	r.json(t, &d)
	pin := func() resp {
		return call(t, 0, "POST", "/api/auth/pin-login", map[string]any{"user_id": vetA2, "pin": "5926", "device_token": d.Token})
	}
	expect(t, pin(), 200)
	for i := 0; i < 5; i++ {
		call(t, 0, "POST", "/api/auth/login", map[string]string{"email": pid, "password": "wrong"})
	}
	expect(t, call(t, 0, "POST", "/api/auth/login", map[string]string{"email": pid, "password": "local-test-password"}), 429)
	expect(t, pin(), 429)
}

// Without a mail service the SMS code alone resets the password.
func TestClinicRecoveryWithoutEmail(t *testing.T) {
	reset(t)
	mailEnabled.Store(false)
	must(t, db.Model(&models.User{}).Where("id = ?", vetA).Update("phone", "555000002").Error)
	const path = "/api/auth/clinic-recovery"
	r := call(t, 0, "POST", path, map[string]string{"stage": "start", "email": "vet-a@test", "phone": "555000002"})
	expect(t, r, 202)
	var rec struct {
		ID    string
		Email bool
	}
	r.json(t, &rec)
	if rec.Email {
		t.Fatal("email step announced without a mail service")
	}
	code := strings.TrimPrefix(lastSMS.Load().(string), "VetApp: ")
	data := map[string]string{"stage": "sms", "id": rec.ID, "code": code}
	expect(t, call(t, 0, "POST", path, data), 400) // the password is required now
	data["password"] = "new-test-secret"
	expect(t, call(t, 0, "POST", path, data), 200)
	expect(t, call(t, 0, "POST", path, data), 400) // used up
	expect(t, call(t, 0, "POST", "/api/auth/login", map[string]string{"email": "vet-a@test", "password": "new-test-secret"}), 200)
	// Unknown account: same answer, nothing sent.
	lastSMS.Store("")
	expect(t, call(t, 0, "POST", path, map[string]string{"stage": "start", "email": "nobody@test", "phone": "555000009"}), 202)
	if lastSMS.Load().(string) != "" {
		t.Fatal("SMS sent for an unknown account")
	}
}
