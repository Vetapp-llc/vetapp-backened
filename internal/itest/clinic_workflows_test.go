package itest

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"vetapp-backend/internal/models"
)

func branchFixture(t *testing.T) {
	t.Helper()
	must(t, db.Exec(`INSERT INTO vetapp_private.team(zip,vet_id,profile) VALUES(?,?,?::jsonb)`, clinicA, vetA2, `{"shifts":[{"branch":"East","days":[0,1,2,3,4,5,6],"start":"08:00","end":"18:00"},{"branch":"West","days":[0,1,2,3,4,5,6],"start":"08:00","end":"18:00"}]}`).Error)
}
func TestExpenseLifecycleByLocation(t *testing.T) {
	reset(t)
	branchFixture(t)
	const path = "/api/expenses"
	const period = "?from=2026-12-01&to=2026-12-31"
	send := func(branch, method, suffix string, body any) resp {
		return callWithHeader(t, vetA, method, path+suffix, body, "X-Vetapp-Branch", branch)
	}
	item := map[string]string{"description": "  სახარჯი  ", "amount": "0.00", "day": "2026-12-31"}
	for _, amount := range []string{"0", "-3", "0.001", "NaN"} {
		item["amount"] = amount
		expect(t, send("East", "POST", "", item), 400)
	}
	item["amount"] = "10.05"
	expect(t, send("East", "POST", "", item), 201)
	read := func(branch string, n int) uint {
		r := send(branch, "GET", period, nil)
		expect(t, r, 200)
		var items []struct {
			ID                       uint
			Branch, Description, Day string
			Amount                   int
		}
		r.json(t, &items)
		if len(items) != n {
			t.Fatal(items)
		}
		if n == 0 {
			return 0
		}
		v := items[0]
		if v.Branch != "East" || v.Day != item["day"] || v.Amount != 1005 || v.Description != "სახარჯი" {
			t.Fatal(v)
		}
		return v.ID
	}
	id := read("East", 1)
	read("West", 0)
	read("", 1)
	suffix := fmt.Sprintf("/%d", id)
	expect(t, send("West", "DELETE", suffix, nil), 404)
	expect(t, call(t, vetB, "DELETE", path+suffix, nil), 404)
	read("East", 1)
	expect(t, send("East", "DELETE", suffix, nil), 204)
	read("", 0)
	expect(t, send("East", "DELETE", suffix, nil), 404)
}

func TestReminderDatesAndBranches(t *testing.T) {
	reset(t)
	branchFixture(t)
	for _, v := range []struct{ zip, b, day string }{{clinicA, "East", "2026-12-01"}, {clinicA, "West", "2026-12-31"}, {clinicA, "", "2026-12-20"}, {clinicA, "East", "2027-01-01"}, {clinicB, "", "2026-12-15"}} {
		insertProc(t, models.Procedure{UUID: fmt.Sprint(petA), SK: v.zip, Branch: v.b, Date2: v.day, TPName: "Exam"})
	}
	const path = "/api/reminders?from=2026-12-01&to=2026-12-31"
	for branch, days := range map[string][]string{"East": {"2026-12-01", "2026-12-20"}, "West": {"2026-12-20", "2026-12-31"}, "": {"2026-12-01", "2026-12-20", "2026-12-31"}} {
		r := callWithHeader(t, vetA, "GET", path, nil, "X-Vetapp-Branch", branch)
		expect(t, r, 200)
		var items []struct{ Day, Description, Pet string }
		r.json(t, &items)
		if len(items) != len(days) {
			t.Fatal(branch, items)
		}
		for i, x := range items {
			if x.Day != days[i] || x.Pet != fmt.Sprint(petA) || x.Description != "Exam" {
				t.Fatal(x)
			}
		}
	}
	expect(t, call(t, vetA, "GET", "/api/reminders?from=2026-12-31&to=2026-12-01", nil), 400)
}

func TestLegacyBookingAssignmentAndAlerts(t *testing.T) {
	reset(t)
	branchFixture(t)
	date := time.Now().In(time.FixedZone("Tbilisi", 14400)).Format("2006-01-02")
	pet := fmt.Sprint(petA)
	a := models.Appointment{UUID: pet, SK: clinicA, Date: date, VetName: fmt.Sprint(vetA), TPName: "Exam", Minutes: 60}
	must(t, db.Create(&a).Error)
	must(t, db.Exec("INSERT INTO vetapp_private.alerts(zip,kind,pet,vet,appointment,branch) VALUES(?,'booked',?,?,?,'')", clinicA, pet, a.VetName, a.ID).Error)
	path := fmt.Sprintf("/api/appointments/%d", a.ID)
	send := func(uid uint, b, m, p string, v any) resp {
		return callWithHeader(t, uid, m, p, v, "X-Vetapp-Branch", b)
	}
	expect(t, send(vetA, "East", "PUT", path+"/slot", map[string]string{"time": "10:00", "vetname": fmt.Sprint(vetA2)}), 200)
	slots := fmt.Sprintf("/api/appointments/slots?date=%s&vet_id=%d&duration=60", date, vetA2)
	except := fmt.Sprintf("&except=%d", a.ID)
	expect(t, send(vetA, "West", "GET", slots+except, nil), 404)
	for _, skip := range []string{"", except} {
		r := send(vetA, "East", "GET", slots+skip, nil)
		expect(t, r, 200)
		var list []struct {
			Time      string
			Available bool
		}
		r.json(t, &list)
		found := false
		for _, v := range list {
			if v.Time == "10:30" {
				found = true
				if v.Available != (skip != "") {
					t.Fatal(skip, v)
				}
			}
		}
		if !found {
			t.Fatal("missing slot")
		}
	}
	expect(t, send(vetA, "East", "PUT", path, map[string]string{"time": "10:30"}), 200)
	events := func(b string, uid uint, kind string, want int) {
		r := send(uid, b, "GET", "/api/staff/alerts", nil)
		expect(t, r, 200)
		var list []struct{ Kind, Pet string }
		r.json(t, &list)
		n := 0
		for _, v := range list {
			if v.Kind == kind && v.Pet == pet {
				n++
			}
		}
		if n != want {
			t.Errorf("%s %d got %d %s alerts, want %d", b, uid, n, kind, want)
		}
	}
	events("East", vetA2, "booked", 1)
	events("West", vetA2, "booked", 0)
	events("East", vetA, "booked", 0)
	expect(t, send(vetA, "East", "POST", "/api/staff/alerts", map[string]string{"kind": "waiting", "pet": pet, "vet": fmt.Sprint(vetA2)}), 200)
	events("East", vetA2, "waiting", 1)
	expect(t, send(vetA2, "East", "POST", path+"/start", nil), 200)
	for _, k := range []string{"waiting", "booked", "late"} {
		events("East", vetA2, k, 0)
	}
}

func TestClinicAdminCodeSessionLifecycle(t *testing.T) {
	reset(t)
	const path = "/api/auth/admin-mode"
	must(t, db.Model(&models.User{}).Where("id=?", vetA).Update("phone", "555000001").Error)
	bearer := "Bearer " + token(t, vetA)
	invoke := func(m, p string, v any) resp { return callWithHeader(t, 0, m, p, v, "Authorization", bearer) }
	state := func(want bool) {
		r := invoke("GET", path, nil)
		expect(t, r, 200)
		var result struct {
			Unlocked bool
			Role     string
		}
		r.json(t, &result)
		if result.Role != "owner" || result.Unlocked != want {
			t.Fatal(result)
		}
	}
	state(false)
	expect(t, call(t, vetA2, "POST", path+"/code", nil), 403)
	expect(t, invoke("POST", path+"/code", nil), 200)
	code := regexp.MustCompile("[0-9]{6}").FindString(lastSMS.Load().(string))
	if code == "" {
		t.Fatal("no code at local gateway")
	}
	input := map[string]string{"code": code}
	expect(t, call(t, vetA, "POST", path+"/unlock", input), 401)
	expect(t, invoke("POST", path+"/unlock", input), 200)
	state(true)
	expect(t, invoke("GET", "/api/staff/team", nil), 200)
	expect(t, invoke("DELETE", path, nil), 200)
	state(false)
	expect(t, invoke("GET", "/api/staff/team", nil), 403)
	expect(t, invoke("POST", path+"/unlock", input), 401)
}

func TestClinicQuickPinLifecycle(t *testing.T) {
	reset(t)
	h, err := auth.HashPassword("local-test-password")
	must(t, err)
	must(t, db.Model(&models.User{}).Where("id=?", vetA2).Update("password_hash", h).Error)
	const path = "/api/auth/pin"
	setup := map[string]string{"current_password": "local-test-password", "pin": "1234"}
	expect(t, call(t, vetA2, "PUT", path, setup), 400)
	setup["pin"] = "5926"
	expect(t, call(t, vetA2, "PUT", path, setup), 200)
	r := call(t, vetA2, "GET", path, nil)
	expect(t, r, 200)
	if !strings.Contains(string(r.Body), `"has_pin":true`) {
		t.Fatal("missing PIN status")
	}
	var d struct {
		Token string `json:"device_token"`
	}
	r = call(t, vetA, "POST", "/api/auth/device", map[string]string{})
	expect(t, r, 200)
	r.json(t, &d)
	r = call(t, 0, "POST", "/api/auth/device/staff", map[string]string{"device_token": d.Token})
	expect(t, r, 200)
	var people struct {
		Staff []struct {
			ID  uint
			Has bool `json:"has_pin"`
		}
	}
	r.json(t, &people)
	if len(people.Staff) != 2 {
		t.Fatal(people)
	}
	for _, p := range people.Staff {
		if p.ID == vetB || p.Has != (p.ID == vetA2) {
			t.Fatal(people)
		}
	}
	login := func() resp {
		return call(t, 0, "POST", "/api/auth/pin-login", map[string]any{"user_id": vetA2, "pin": setup["pin"], "device_token": d.Token})
	}
	expect(t, login(), 200)
	expect(t, call(t, vetA2, "DELETE", path, nil), 204)
	expect(t, login(), 401)
}

func TestClinicRevenueReportsByBranch(t *testing.T) {
	reset(t)
	branchFixture(t)
	unlockAdminMode(t, vetA)
	const date = "2026-12-14"
	for _, b := range []string{"East", "West"} {
		amount := "10.05"
		method := "card"
		if b == "West" {
			amount = "21.95"
			method = "cash"
		}
		p := insertProc(t, models.Procedure{TP: 116, TPName: "Lab", UUID: fmt.Sprint(petA), Date: date, SK: clinicA, Price: amount, Phone: "0", Branch: b})
		data := map[string]any{"uuid": p.UUID, "date": date, "amount": amount, "method": method, "procedure_ids": []uint{p.ID}}
		expect(t, callWithHeader(t, vetA, "POST", "/api/payments/record", data, "X-Vetapp-Branch", b), 201)
	}
	for b, want := range map[string]float64{"East": 10.05, "West": 21.95, "": 32} {
		read := func(path string) resp { return callWithHeader(t, vetA, "GET", "/api/"+path, nil, "X-Vetapp-Branch", b) }
		for _, suffix := range []string{"payments/daily?date=" + date, "stats/clinic/daily?date=" + date, "stats/clinic/monthly?month=2026-12", "stats/clinic/yearly?year=2026"} {
			r := read(suffix)
			expect(t, r, 200)
			var v struct{ Total string }
			r.json(t, &v)
			if n, err := strconv.ParseFloat(v.Total, 64); err != nil || n != want {
				t.Errorf("%s %s got %s want %.2f", b, suffix, r.Body, want)
			}
		}
		r := read("payments/history?date_from=" + date + "&date_to=" + date)
		expect(t, r, 200)
		var v struct {
			Data []struct{ Method, Amount string }
		}
		r.json(t, &v)
		if b == "" && len(v.Data) != 2 || b != "" && len(v.Data) != 1 {
			t.Fatal(b, v)
		}
		if b != "" {
			n, err := strconv.ParseFloat(v.Data[0].Amount, 64)
			must(t, err)
			if n != want {
				t.Fatal(b, v)
			}
		}
	}
}
func TestClinicFormOptionsAndFileAvailability(t *testing.T) {
	reset(t)
	for _, name := range []string{"types", "vaccine-options", "test-options", "dehel-options", "ecto-options"} {
		r := call(t, vetA, "GET", "/api/procedures/"+name, nil)
		expect(t, r, 200)
		if len(r.Body) < 10 {
			t.Fatal(name)
		}
	}
	path := fmt.Sprintf("/api/pets/%d/files/availability", petA)
	expect(t, call(t, vetA, "GET", path, nil), 200)
	expect(t, call(t, 0, "GET", path, nil), 401)
}
