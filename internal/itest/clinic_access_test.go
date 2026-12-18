package itest

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"vetapp-backend/internal/models"
)

var lastSMS, lastMail atomic.Value
var mailEnabled atomic.Bool

type testMailer struct{}

func (testMailer) Enabled() bool { return mailEnabled.Load() }
func (testMailer) SendHTML(to, subject, html, text string) (string, error) {
	lastMail.Store(text)
	return "test", nil
}

func TestClinicApproval(t *testing.T) {
	reset(t)
	app := map[string]any{"clinic": "Test Clinic", "contact": "New Doctor", "address": "Test Street", "phone": "555000001", "email": "doctor@example.test", "password": "random-test-pass"}
	const path = "/api/auth/clinic-application"
	const review = "/api/admin/clinic-applications"
	expect(t, call(t, 0, "POST", path, app), 400)
	app["consent"] = true
	expect(t, call(t, 0, "POST", path, app), 202)
	expect(t, call(t, 0, "POST", path, app), 202)
	expect(t, call(t, 0, "POST", "/api/auth/login", app), 401)
	expect(t, call(t, vetA, "GET", review, nil), 403)
	res := call(t, admin, "GET", review, nil)
	expect(t, res, 200)
	var rows []map[string]any
	res.json(t, &rows)
	if len(rows) != 1 || strings.Contains(fmt.Sprint(rows), "password") {
		t.Fatal("unexpected application data")
	}
	url := fmt.Sprintf("%s/%v", review, rows[0]["id"])
	decision := map[string]string{"decision": "approve"}
	expect(t, call(t, vetA, "POST", url, decision), 403)
	expect(t, call(t, admin, "POST", url, decision), 200)
	expect(t, call(t, admin, "POST", url, decision), 409)
	expect(t, call(t, 0, "POST", "/api/auth/login", app), 200)
	var u models.User
	must(t, db.Where("email=?", app["email"]).Take(&u).Error)
	if len(u.Password) == 0 || !u.IsVet() || u.Zip == "" || u.Zip == clinicA || u.Zip == clinicB {
		t.Fatal("invalid clinic")
	}
	app["email"] = "rejected@example.test"
	expect(t, call(t, 0, "POST", path, app), 202)
	call(t, admin, "GET", review, nil).json(t, &rows)
	expect(t, call(t, admin, "POST", fmt.Sprintf("%s/%v", review, rows[0]["id"]), map[string]string{"decision": "reject"}), 200)
	expect(t, call(t, 0, "POST", "/api/auth/login", app), 401)
}
func TestClinicLock(t *testing.T) {
	reset(t)
	hash, err := auth.HashPassword("test-password")
	must(t, err)
	must(t, db.Model(&models.User{}).Where("id IN ?", []uint{vetA, vetA2}).Update("password_hash", hash).Error)
	login := func(email, password string, status int) {
		expect(t, call(t, 0, "POST", "/api/auth/login", map[string]string{"email": email, "password": password}), status)
	}
	for i := 0; i < 4; i++ {
		login("vet-a@test", "wrong", 401)
	}
	login("vet-a@test", "test-password", 200)
	for i := 0; i < 4; i++ {
		login("vet-a@test", "wrong", 401)
	}
	login(" VET-A@test ", "wrong", 429)
	login("vet-a@test", "test-password", 429)
	login("11111111111", "test-password", 429)
	login("vet-a2@test", "test-password", 200)
	var device struct {
		Token string `json:"device_token"`
	}
	result := call(t, vetA2, "POST", "/api/auth/device", map[string]string{})
	expect(t, result, 200)
	result.json(t, &device)
	expect(t, call(t, 0, "POST", "/api/auth/pin-login", map[string]any{"device_token": device.Token, "user_id": vetA, "pin": "1234"}), 429)
	var n int64
	must(t, db.Raw("SELECT count(*) FROM vetapp_private.login_failures WHERE until_at BETWEEN now()+interval '14 minutes' AND now()+interval '15 minutes'").Scan(&n).Error)
	if n != 1 {
		t.Fatal(n)
	}
	must(t, db.Exec("UPDATE vetapp_private.login_failures SET until_at=now()-interval '1 second'").Error)
	login("vet-a@test", "test-password", 200)
}
func TestClinicRecovery(t *testing.T) {
	reset(t)
	mailEnabled.Store(true)
	defer mailEnabled.Store(false)
	must(t, db.Model(&models.User{}).Where("id IN ?", []uint{vetA, vetA2}).Update("phone", "555000002").Error)
	const path = "/api/auth/clinic-recovery"
	data := map[string]string{"stage": "start", "email": "vet-a@test", "phone": "555000002"}
	r := call(t, 0, "POST", path, data)
	expect(t, r, 202)
	var rec struct{ ID string }
	r.json(t, &rec)
	data = map[string]string{"stage": "email", "id": rec.ID, "code": strings.TrimPrefix(lastSMS.Load().(string), "VetApp: "), "password": "new-test-secret"}
	expect(t, call(t, 0, "POST", path, data), 400)
	data["stage"] = "sms"
	expect(t, call(t, 0, "POST", path, data), 200)
	expect(t, call(t, 0, "POST", path, data), 400)
	data["stage"] = "email"
	data["code"] = strings.TrimPrefix(lastMail.Load().(string), "VetApp · ")
	expect(t, call(t, 0, "POST", path, data), 200)
	expect(t, call(t, 0, "POST", path, data), 400)
	data["email"] = "vet-a@test"
	expect(t, call(t, 0, "POST", "/api/auth/login", data), 200)
	data["email"] = "vet-a2@test"
	expect(t, call(t, 0, "POST", "/api/auth/login", data), 401)
}

func TestClinicParallelLoginLock(t *testing.T) {
	reset(t)
	hash, err := auth.HashPassword("test-password")
	must(t, err)
	must(t, db.Model(&models.User{}).Where("id=?", vetA).Update("password_hash", hash).Error)
	responses := make(chan int, 8)
	for i := 0; i < 8; i++ {
		identifier := []string{"vet-a@test", "11111111111"}[i%2]
		go func() {
			responses <- call(t, 0, "POST", "/api/auth/login", map[string]string{"email": identifier, "password": "wrong"}).Code
		}()
	}
	counts := map[int]int{}
	for i := 0; i < 8; i++ {
		counts[<-responses]++
	}
	if counts[401] != 4 || counts[429] != 4 {
		t.Fatal(counts)
	}
}

func TestClinicUnicodeApplication(t *testing.T) {
	reset(t)
	const path = "/api/auth/clinic-application"
	app := map[string]any{"clinic": strings.Repeat("ა", 200), "contact": strings.Repeat("Я", 200), "address": strings.Repeat("ბ", 250), "phone": "555000003", "email": "new@example.test", "consent": true}
	for _, bad := range []string{strings.Repeat("ა", 9), strings.Repeat("ა", 25), strings.Repeat("Я", 37)} {
		app["password"] = bad
		expect(t, call(t, 0, "POST", path, app), 400)
	}
	app["password"] = strings.Repeat("ა", 24)
	for _, field := range []string{"clinic", "contact", "address"} {
		old := app[field].(string)
		app[field] = old + "ა"
		expect(t, call(t, 0, "POST", path, app), 400)
		app[field] = old
	}
	expect(t, call(t, 0, "POST", path, app), 202)
	var rows []struct {
		ID                       uint
		Clinic, Contact, Address string
	}
	call(t, admin, "GET", "/api/admin/clinic-applications", nil).json(t, &rows)
	if len(rows) != 1 || rows[0].Clinic != app["clinic"] || rows[0].Contact != app["contact"] || rows[0].Address != app["address"] {
		t.Fatal("application text was lost")
	}
	expect(t, call(t, admin, "POST", fmt.Sprintf("/api/admin/clinic-applications/%d", rows[0].ID), map[string]string{"decision": "approve"}), 200)
	expect(t, call(t, 0, "POST", "/api/auth/login", map[string]any{"email": app["email"], "password": app["password"]}), 200)
}
