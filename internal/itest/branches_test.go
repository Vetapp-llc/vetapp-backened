package itest

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"vetapp-backend/internal/models"
)

func TestBranchAccess(t *testing.T) {
	reset(t)
	must(t, db.Exec(`INSERT INTO vetapp_private.team(zip,vet_id,profile) VALUES(?,?,?::jsonb)`, clinicA, vetA2, `{"shifts":[{"branch":"North"},{"branch":"South"}],"access":{"North":{"role":"vet","exceptions":{"bookings":false}},"South":{"role":"admin","exceptions":{"payments":false}}}}`).Error)
	request := func(b, m, path string, data any) resp {
		return callWithHeader(t, vetA2, m, "/api/"+path, data, "X-Vetapp-Branch", b)
	}
	north := insertProc(t, models.Procedure{UUID: fmt.Sprint(petA), TP: 108, SK: clinicA, Branch: "North"})
	path := fmt.Sprintf("procedures/%d", north.ID)
	expect(t, request("South", "GET", path, nil), 200)
	expect(t, request("South", "PUT", path, map[string]string{"coment": "wrong branch"}), 404)
	expect(t, request("South", "DELETE", path, nil), 404)
	unlockAdminMode(t, vetA2)
	expect(t, request("South", "GET", "staff/team", nil), 403)
	expect(t, request("North", "POST", "prices", map[string]string{"name": "North", "price": "12"}), 403)
	expect(t, request("South", "POST", "prices", map[string]any{"name": "South", "price": "12", "catalog": map[string]any{"category": "lab", "duration": 20}}), 201)
	expect(t, request("South", "GET", "stats/clinic", nil), 200)
	var scoped []struct {
		ID   uint
		Name string
	}
	request("South", "GET", "prices", nil).json(t, &scoped)
	var localID uint
	for _, p := range scoped {
		if p.Name == "South" {
			localID = p.ID
		}
	}
	if localID == 0 {
		t.Fatal("missing branch price")
	}
	expect(t, request("South", "PUT", fmt.Sprintf("prices/%d", localID), map[string]string{"price": "13"}), 200)
	if !strings.Contains(string(request("South", "GET", "prices", nil).Body), `"duration":20`) {
		t.Fatal("lost catalog metadata")
	}
	if strings.Contains(string(request("North", "GET", "prices", nil).Body), "South") {
		t.Fatal("price outside branch")
	}
	path = "expenses?from=2026-01-01&to=2026-12-31"
	expect(t, request("West", "GET", "appointments", nil), 403)
	expect(t, request("North", "GET", "appointments?branch=South", nil), 403)
	expect(t, request("North", "POST", "appointments", nil), 403)
	expect(t, request("South", "POST", "payments/record", nil), 403)
	expect(t, request("", "GET", path, nil), 403)
	expect(t, request("South", "POST", "expenses", map[string]string{"day": "2026-01-05", "amount": "12.34", "description": "rent"}), 201)
	r := request("South", "GET", path, nil)
	expect(t, r, 200)
	var list []struct{ Amount int }
	r.json(t, &list)
	if len(list) != 1 || list[0].Amount != 1234 {
		t.Fatal(list)
	}
	for _, id := range []uint{vetA, vetB} {
		r = callWithHeader(t, id, "GET", "/api/"+path, nil, "X-Vetapp-Branch", map[uint]string{vetA: "North", vetB: ""}[id])
		expect(t, r, 200)
		r.json(t, &list)
		if len(list) != 0 {
			t.Fatal("expense escaped branch")
		}
	}
	insertProc(t, models.Procedure{UUID: fmt.Sprint(petA), TP: 12, SK: clinicA, Date2: "2026-10-05", TPName: "visible"})
	insertProc(t, models.Procedure{UUID: fmt.Sprint(petA), TP: 12, SK: clinicB, Date2: "2026-10-05", TPName: "private"})
	for _, b := range []string{"North", "South"} {
		r = request(b, "GET", strings.Replace(path, "expenses", "reminders", 1), nil)
		expect(t, r, 200)
		var rows []struct{ Description string }
		r.json(t, &rows)
		if len(rows) != 1 || rows[0].Description != "visible" {
			t.Fatal(rows)
		}
	}
}

func TestBranchCoverage(t *testing.T) {
	reset(t)
	unlockAdminMode(t, vetA)
	profile := map[string]any{"vetId": vetA2, "name": "A", "surname": "B", "position": "vet", "email": "abc@test.invalid", "phone": "5", "personal": "private", "shifts": []map[string]any{{"branch": "A", "start": "09:00", "end": "11:00", "days": []int{1}}, {"branch": "B", "start": "11:00", "end": "13:00", "days": []int{1}}}, "access": map[string]any{"B": map[string]any{"role": "admin"}}}
	expect(t, call(t, vetA, "PUT", "/api/staff/team", profile), 200)
	expect(t, callWithHeader(t, vetA, "GET", "/api/expenses", nil, "X-Vetapp-Branch", "fake"), 403)
	booking := map[string]any{"date": "2026-10-05", "time": "09:00", "vetname": fmt.Sprint(vetA), "pname": "legacy", "tpname": "exam"}
	expect(t, call(t, vetA, "POST", "/api/appointments", booking), 201)
	booking["pname"] = "branch-B"
	booking["time"] = "10:00"
	expect(t, callWithHeader(t, vetA2, "POST", "/api/appointments", booking, "X-Vetapp-Branch", "B"), 201)
	for _, branch := range []string{"A", "B"} {
		r := callWithHeader(t, vetA2, "GET", "/api/appointments?date_from=2026-10-05&date_to=2026-10-05", nil, "X-Vetapp-Branch", branch)
		expect(t, r, 200)
		if !strings.Contains(string(r.Body), "legacy") || strings.Contains(string(r.Body), "branch-B") != (branch == "B") {
			t.Fatal(string(r.Body))
		}
	}
	must(t, db.Exec(`INSERT INTO vetapp_private.operations(zip,settings) VALUES(?,?::jsonb)`, clinicA, `{"rules":[{"branch":"A","role":"vet","network":"0.0.0.0/0","allow":false},{"branch":"A","role":"vet","network":"::/0","allow":false}]}`).Error)
	expect(t, callWithHeader(t, vetA2, "GET", "/api/appointments", nil, "X-Vetapp-Branch", "A"), 403)
	r := call(t, vetA2, "GET", "/api/staff", nil)
	expect(t, r, 200)
	if !strings.Contains(string(r.Body), `"activeBranch":"B"`) {
		t.Fatalf("did not select accessible branch: %s", r.Body)
	}
}

func TestOwnerFollowup(t *testing.T) {
	reset(t)
	unlockAdminMode(t, vetA)
	v := map[string]any{"vetId": vetA2, "name": "A", "surname": "B", "position": "vet", "email": "a@test.invalid", "phone": "5", "personal": "private", "public": true, "shifts": []map[string]any{{"branch": "East", "start": "09:00", "end": "11:00", "days": []int{0, 1, 2, 3, 4, 5, 6}}}}
	expect(t, call(t, vetA, "PUT", "/api/staff/team", v), 200)
	proc := insertProc(t, models.Procedure{UUID: fmt.Sprint(petA), TP: 12, SK: clinicA, VetName: fmt.Sprint(vetA2)})
	path := fmt.Sprintf("/api/owner/pets/%d/procedures/%d/followup?day=%s", petA, proc.ID, time.Now().UTC().AddDate(0, 0, 2).Format("2006-01-02"))
	service := map[string]any{"name": "Exam", "price": "15", "catalog": map[string]any{"category": "other", "vets": []uint{vetA2}, "duration": 75}}
	r := call(t, vetA, "POST", "/api/prices", service)
	expect(t, r, 201)
	var price struct{ ID uint }
	r.json(t, &price)
	r = call(t, owner, "GET", path, nil)
	expect(t, r, 200)
	if !strings.Contains(string(r.Body), "09:30") || strings.Contains(string(r.Body), "private") {
		t.Fatal(string(r.Body))
	}
	input := map[string]any{"service": price.ID, "time": "09:30", "branch": "West", "price": "1"}
	expect(t, call(t, owner, "POST", path, input), 409)
	input["branch"] = "East"
	input["expectedPrice"] = "1"
	expect(t, call(t, owner, "POST", path, input), 409)
	input["expectedPrice"] = "15"
	expect(t, call(t, owner, "POST", path, input), 201)
	expect(t, call(t, owner, "POST", path, input), 409)
	var a models.Appointment
	must(t, db.Where("uuid=? AND sk=?", fmt.Sprint(petA), clinicA).First(&a).Error)
	if a.Minutes != 75 {
		t.Fatal("missing visit duration")
	}
	for _, slot := range []string{"09:00", "10:00", "10:30"} {
		input["time"] = slot
		expect(t, call(t, owner, "POST", path, input), 409)
	}
	expect(t, call(t, vetA, "POST", "/api/appointments", map[string]any{"vetname": a.VetName, "tpname": "Other", "pname": "overlap", "date": a.Date, "time": "10:00", "branch": "East"}), 409)
	slotsPath := fmt.Sprintf("/api/appointments/slots?date=%s&vet_id=%s&branch=East&duration=75&except=%d", a.Date, a.VetName, a.ID)
	expect(t, call(t, vetB, "GET", slotsPath, nil), 404)
	available := call(t, vetA, "GET", slotsPath, nil)
	expect(t, available, 200)
	var slots []struct {
		Time      string
		Available bool
	}
	available.json(t, &slots)
	free := map[string]bool{}
	for _, s := range slots {
		free[s.Time] = s.Available
	}
	if !free["09:00"] || !free["09:30"] || free["10:00"] {
		t.Fatal(free)
	}
	must(t, db.Exec("DELETE FROM vetapp_private.booking_branch WHERE appointment=?", a.ID).Error)
	move := fmt.Sprintf("/api/appointments/%d?branch=", a.ID)
	expect(t, call(t, vetA, "PUT", move+"Unknown", map[string]string{"time": "09:00"}), 400)
	expect(t, call(t, vetA, "PUT", move+"East", map[string]string{"time": "09:00"}), 200)
	var branch string
	must(t, db.Raw("SELECT branch FROM vetapp_private.booking_branch WHERE appointment=?", a.ID).Scan(&branch).Error)
	if branch != "East" {
		t.Fatal(branch)
	}
	if a.Price != "15" || a.VetName != fmt.Sprint(vetA2) {
		t.Fatal("booking ignored catalog")
	}
	must(t, db.Exec("UPDATE vetapp_private.team SET profile=profile || '{\"public\":false}'::jsonb WHERE vet_id=?", vetA2).Error)
	expect(t, call(t, owner, "GET", path, nil), 404)
}

func TestEmployeeAccess(t *testing.T) {
	reset(t)
	unlockAdminMode(t, vetA)
	login := map[string]string{"email": "employee@example.test", "password": "local-test-only"}
	p := map[string]any{"employee": true, "name": "A", "surname": "B", "personal": "private", "phone": "5", "position": "Reception", "email": login["email"], "password": login["password"], "shifts": []map[string]any{{"branch": "East", "days": []int{1}, "start": "09:00", "end": "17:00"}}}
	expect(t, call(t, vetA, "PUT", "/api/staff/team", p), 200)
	expect(t, call(t, 0, "POST", "/api/auth/login", login), 200)
	var account models.User
	must(t, db.Where("email=?", login["email"]).First(&account).Error)
	if account.GroupID != models.RoleEmployee {
		t.Fatal("wrong role")
	}
	expect(t, call(t, account.ID, "GET", "/api/staff", nil), 200)
	expect(t, call(t, account.ID, "GET", "/api/staff/team", nil), 403)
	expect(t, call(t, account.ID, "POST", "/api/procedures", nil), 403)
	expect(t, call(t, account.ID, "POST", "/api/payments/record", nil), 403)
	expect(t, call(t, account.ID, "POST", "/api/appointments", map[string]any{"vetname": fmt.Sprint(vetA), "tpname": "Exam", "pname": "booking", "date": "2026-10-05", "time": "11:00"}), 201)
	expect(t, call(t, account.ID, "POST", "/api/appointments", map[string]any{"tpname": "Exam", "pname": "booking", "date": "2026-10-05", "time": "11:00"}), 400)
	r := call(t, vetA, "GET", "/api/staff/team", nil)
	if strings.Contains(string(r.Body), login["password"]) {
		t.Fatal("credential in profile")
	}
	var list []map[string]any
	r.json(t, &list)
	list[0]["password"] = "new-local-test-pass"
	expect(t, call(t, vetA, "PUT", "/api/staff/team", list[0]), 200)
	expect(t, call(t, 0, "POST", "/api/auth/login", login), 401)
	login["password"] = "new-local-test-pass"
	delete(list[0], "password")
	list[0]["inactive"] = true
	expect(t, call(t, vetA, "PUT", "/api/staff/team", list[0]), 200)
	expect(t, call(t, 0, "POST", "/api/auth/login", login), 401)
	list[0]["inactive"] = false
	expect(t, call(t, vetA, "PUT", "/api/staff/team", list[0]), 200)
	expect(t, call(t, 0, "POST", "/api/auth/login", login), 200)
}

func TestBranchIDsAndRoleSync(t *testing.T) {
	reset(t)
	for _, pair := range []struct {
		zip    string
		member uint
	}{{clinicA, vetA2}, {clinicB, vetB}} {
		must(t, db.Exec(`INSERT INTO vetapp_private.team(zip,vet_id,profile) VALUES(?,?,?::jsonb)`, pair.zip, pair.member, `{"shifts":[{"branch":"Central"},{"branch":"Central"}],"access":{"Central":{"role":"vet","exceptions":{"bookings":false}}}}`).Error)
	}
	find := func(zip string) string {
		var id uint
		must(t, db.Raw("SELECT id FROM vetapp_private.branches WHERE zip=? AND code='Central'", zip).Scan(&id).Error)
		if id == 0 {
			t.Fatal("missing location")
		}
		return fmt.Sprint(id)
	}
	a, b := find(clinicA), find(clinicB)
	if a == b {
		t.Fatal("hospitals share a branch")
	}
	req := func(id string) resp {
		return callWithHeader(t, vetA2, "GET", "/api/appointments", nil, "X-Vetapp-Branch-Id", id)
	}
	expect(t, req(a), 200)
	expect(t, req(b), 403)
	menu := callWithHeader(t, vetA2, "GET", "/api/staff", nil, "X-Vetapp-Branch-Id", b)
	expect(t, menu, 200)
	if !strings.Contains(string(menu.Body), `"Central":`+a+`}`) {
		t.Fatal("missing local branch ID")
	}
	expect(t, callWithHeader(t, vetA2, "POST", "/api/appointments", nil, "X-Vetapp-Branch-Id", b), 403)
	expect(t, callWithHeaders(t, vetA2, "GET", "/api/appointments", nil, map[string]string{"X-Vetapp-Branch-Id": a, "X-Vetapp-Branch": "Elsewhere"}), 403)
	var n int64
	must(t, db.Table("vetapp_private.branch_grants").Where("user_id=? AND branch_id=?", vetA2, a).Count(&n).Error)
	if n != 1 {
		t.Fatalf("duplicate shifts produced %d grants", n)
	}
	must(t, db.Exec(`UPDATE vetapp_private.team SET profile='{"shifts":[{"branch":"West"}]}' WHERE zip=?`, clinicA).Error)
	expect(t, req(a), 403)
	must(t, db.Exec(`UPDATE vetapp_private.team SET profile='{"shifts":[{"branch":"Central"}]}' WHERE zip=?`, clinicA).Error)
	if find(clinicA) != a {
		t.Fatal("branch identity changed")
	}
	expect(t, req(a), 200)
}

func TestPortalBranchChoice(t *testing.T) {
	reset(t)
	hash, err := auth.HashPassword("test-password")
	must(t, err)
	must(t, db.Model(&models.User{}).Where("id=?", vetA2).Update("password_hash", hash).Error)
	insert := func(profile string) {
		must(t, db.Exec("INSERT INTO vetapp_private.team(zip,vet_id,profile) VALUES(?,?,?::jsonb) ON CONFLICT(zip,vet_id) DO UPDATE SET profile=excluded.profile", clinicA, vetA2, profile).Error)
	}
	input := map[string]any{"email": "vet-a2@test", "password": "test-password", "select_branch": true}
	login := func() resp { return call(t, 0, "POST", "/api/auth/login", input) }
	expect(t, login(), 200)
	insert(`{"shifts":[{"branch":"North"}]}`)
	type branch struct {
		ID   uint
		Name string
	}
	var out struct {
		Branch   branch
		Branches []branch
		Token    string `json:"access_token"`
	}
	r := login()
	expect(t, r, 200)
	r.json(t, &out)
	if out.Branch.Name != "North" || out.Token == "" {
		t.Fatal("single branch failed")
	}
	insert(`{"shifts":[{"branch":"North"},{"branch":"South"}]}`)
	input["password"] = "wrong"
	expect(t, login(), 401)
	input["password"] = "test-password"
	out.Token = ""
	r = login()
	expect(t, r, 409)
	r.json(t, &out)
	if len(out.Branches) != 2 || out.Branches[1].Name != "South" || out.Token != "" {
		t.Fatal("invalid choice response")
	}
	input["branch_id"] = 9999999
	expect(t, login(), 403)
	input["branch_id"] = out.Branches[1].ID
	r = login()
	expect(t, r, 200)
	r.json(t, &out)
	if out.Branch.Name != "South" || out.Token == "" {
		t.Fatal("wrong branch")
	}
	var n int64
	must(t, db.Raw("SELECT count(*) FROM vetapp_private.login_log WHERE member=? AND branch='South'", vetA2).Scan(&n).Error)
	if n != 1 {
		t.Fatal("login journal")
	}
	var device struct {
		Token string `json:"device_token"`
	}
	d := call(t, vetA, "POST", "/api/auth/device", map[string]string{})
	expect(t, d, 200)
	d.json(t, &device)
	pinHash, err := auth.HashPassword("6831")
	must(t, err)
	must(t, db.Exec("INSERT INTO vetapp_private.staff_pins(user_id,pin_hash,failed_attempts,updated_at) VALUES(?,?,0,now())", vetA2, pinHash).Error)
	payload := map[string]any{"device_token": device.Token, "pin": "6831", "user_id": vetA2}
	quick := func() resp { return call(t, 0, "POST", "/api/auth/pin-login", payload) }
	r = quick()
	expect(t, r, 409)
	out.Token = ""
	r.json(t, &out)
	if out.Token != "" || len(out.Branches) != 2 {
		t.Fatal("PIN chooser")
	}
	payload["branch_id"] = 9999999
	expect(t, quick(), 403)
	payload["branch_id"] = out.Branches[1].ID
	r = quick()
	expect(t, r, 200)
	out.Branch.Name = ""
	r.json(t, &out)
	if out.Token == "" || out.Branch.Name != "South" {
		t.Fatal("PIN branch")
	}
	must(t, db.Raw("SELECT count(*) FROM vetapp_private.login_log WHERE member=? AND branch='South'", vetA2).Scan(&n).Error)
	if n != 2 {
		t.Fatal("PIN login journal")
	}
	insert(`{"shifts":[{"branch":"North"}]}`)
	expect(t, login(), 403)
}
