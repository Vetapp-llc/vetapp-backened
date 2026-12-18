package itest

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"vetapp-backend/internal/models"
)

func TestFinishAndBranchPayment(t *testing.T) {
	reset(t)
	must(t, db.Exec(`INSERT INTO vetapp_private.team(zip,vet_id,profile) VALUES(?,?,?::jsonb)`, clinicA, vetA2, `{"shifts":[{"branch":"North"},{"branch":"South"}],"access":{"North":{"role":"admin"}}}`).Error)
	pet := fmt.Sprint(petA)
	p := insertProc(t, models.Procedure{UUID: pet, SK: clinicA, Price: "40", Phone: "0", Branch: "South", Date: "2026-09-24", VetName: fmt.Sprint(vetA)})
	path := fmt.Sprintf("/api/procedures/%d/finish", p.ID)
	expect(t, call(t, vetB, "POST", path, nil), 404)
	expect(t, callWithHeader(t, vetA, "POST", path, nil, "X-Vetapp-Branch", "North"), 404)
	for range 2 {
		expect(t, call(t, vetA, "POST", path, nil), 200)
	}
	must(t, db.Exec("UPDATE vetapp_private.alerts SET due=date_trunc('day',now() AT TIME ZONE 'Asia/Tbilisi') AT TIME ZONE 'Asia/Tbilisi' WHERE procedure_id=?", p.ID).Error)
	alerts := func() string {
		r := call(t, vetA, "GET", "/api/staff/alerts", nil)
		expect(t, r, 200)
		return string(r.Body)
	}
	if got := alerts(); strings.Count(got, "checkout") != 1 || !strings.Contains(got, "procedureId") {
		t.Fatal(got)
	}
	pay := map[string]any{"uuid": pet, "date": p.Date, "method": "cash", "amount": "40", "procedure_ids": []uint{p.ID}}
	expect(t, callWithHeader(t, vetA, "POST", "/api/payments/record", pay, "X-Vetapp-Branch", "North"), 409)
	expect(t, callWithHeader(t, vetA, "POST", "/api/payments/record", pay, "X-Vetapp-Branch", "South"), 201)
	if got := alerts(); strings.Contains(got, "checkout") {
		t.Fatal(got)
	}
}
func TestAppointmentOpenIsPerBooking(t *testing.T) {
	reset(t)
	now := time.Now().In(time.FixedZone("Tbilisi", 4*3600))
	a := models.Appointment{UUID: fmt.Sprint(petA), Date: now.Format("2006-01-02"), Time: "00:00", SK: clinicA, VetName: fmt.Sprint(vetA)}
	must(t, db.Create(&a).Error)
	p := fmt.Sprintf("/api/appointments/%d/start", a.ID)
	expect(t, call(t, vetB, "POST", p, nil), 404)
	expect(t, call(t, vetA2, "POST", p, nil), 403)
	late := func() bool {
		r := call(t, vetA, "GET", "/api/staff/alerts", nil)
		expect(t, r, 200)
		return strings.Contains(string(r.Body), "late")
	}
	if !late() {
		t.Fatal("missing due appointment")
	}
	expect(t, call(t, vetA, "POST", p, nil), 200)
	if late() {
		t.Fatal("opened appointment still late")
	}
	a.ID = 0
	must(t, db.Create(&a).Error)
	if !late() {
		t.Fatal("another appointment suppressed")
	}
}

func TestGroupedVisitFinish(t *testing.T) {
	reset(t)
	var first uint
	for i, price := range []string{"0", "10", "20"} {
		p := insertProc(t, models.Procedure{UUID: fmt.Sprint(petA), SK: clinicA, Price: price, Phone: "0", Date: "2026-09-24"})
		if i == 0 {
			first = p.ID
		}
		must(t, db.Exec("INSERT INTO vetapp_private.visit_lines(procedure_id,visit_key,lines) VALUES(?, 'together','[]')", p.ID).Error)
	}
	for range 2 {
		expect(t, call(t, vetA, "POST", fmt.Sprintf("/api/procedures/%d/finish", first), nil), 200)
	}
	var n int64
	must(t, db.Table("vetapp_private.visit_completion").Count(&n).Error)
	if n != 3 {
		t.Fatalf("completed %d rows", n)
	}
	must(t, db.Table("vetapp_private.alerts").Where("kind='checkout'").Count(&n).Error)
	if n != 1 {
		t.Fatalf("queued %d checkouts", n)
	}
}

func TestPayrollOnCollection(t *testing.T) {
	reset(t)
	unlockAdminMode(t, vetA)
	const path = "/api/staff/team"
	v := map[string]any{"vetId": vetA2, "name": "A", "surname": "B", "position": "vet", "email": "example@test.invalid", "phone": "5", "personal": "1", "salary": "3000", "percent": "10", "employedFrom": "2026-04-16"}
	expect(t, call(t, vetA, "PUT", path, v), 200)
	pet := fmt.Sprint(petA)
	p := insertProc(t, models.Procedure{UUID: pet, SK: clinicA, Price: "100", Phone: "0", Date: "2026-04-23", VetName: fmt.Sprint(vetA2)})
	check := func(dates string, total int64) {
		r := call(t, vetA, "GET", path+"?from="+dates, nil)
		expect(t, r, 200)
		var rows []struct{ Earnings int64 }
		r.json(t, &rows)
		if len(rows) != 1 || rows[0].Earnings != total {
			t.Fatalf("payroll %s got %+v expected %d", dates, rows, total)
		}
	}
	check("2026-04-01&to=2026-04-30", 150000)
	expect(t, call(t, vetA, "POST", "/api/payments/record", map[string]any{"uuid": pet, "date": "2026-05-02", "method": "card", "amount": "80", "procedure_ids": []uint{p.ID}}), 201)
	check("2026-04-01&to=2026-04-30", 150000)
	check("2026-05-01&to=2026-05-31", 300800)
	// One cash/card split must never count the supply or its second payment twice.
	other := insertProc(t, models.Procedure{UUID: pet, SK: clinicA, Price: "100", Phone: "0", Date: "2026-05-03", VetName: fmt.Sprint(vetA2)})
	must(t, db.Exec(`INSERT INTO vetapp_private.visit_lines(procedure_id,visit_key,lines) VALUES(?, 'line','[{"unitPrice":"20","quantity":"1","excluded":false}]')`, other.ID).Error)
	expect(t, call(t, vetA, "POST", "/api/payments/record", map[string]any{"uuid": pet, "date": "2026-05-03", "method": "mixed", "amount": "100", "cash_amount": "60", "card_amount": "40", "procedure_ids": []uint{other.ID}}), 201)
	check("2026-05-01&to=2026-05-31", 301600)
	r := call(t, vetA, "GET", path+"?report=1&from=2026-05-01&to=2026-05-31", nil)
	expect(t, r, 200)
	if !strings.Contains(string(r.Body), `"unlinked":0`) {
		t.Fatal("split payment falsely marked unlinked")
	}
}

func TestTemporaryCardAccessWithBooking(t *testing.T) {
	reset(t)
	path := fmt.Sprintf("/api/pets/%d", petB)
	expect(t, call(t, vetA, "GET", path, nil), 404)
	a := models.Appointment{UUID: fmt.Sprint(petB), SK: clinicA, Date: "2099-01-01", VetName: fmt.Sprint(vetA)}
	must(t, db.Create(&a).Error)
	expect(t, call(t, vetA, "GET", path, nil), 200)
	expect(t, call(t, vetA, "POST", "/api/staff/alerts", map[string]string{"kind": "waiting", "pet": a.UUID, "vet": a.VetName}), 200)
	must(t, db.Delete(&a).Error)
	expect(t, call(t, vetA, "GET", path, nil), 404)
}
