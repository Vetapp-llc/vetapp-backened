package itest

import (
	"fmt"
	"testing"
)

func TestTemplateScope(t *testing.T) {
	reset(t)
	path := "/api/templates"
	v := map[string]any{"name": "example", "species": "dog", "kind": "diagnosis", "data": map[string]any{"notes": []string{"one", "two", "three"}}}
	expect(t, call(t, vetA, "POST", path, v), 200)
	list := func(uid uint, n int) {
		r := call(t, uid, "GET", path, nil)
		expect(t, r, 200)
		var rows []map[string]any
		r.json(t, &rows)
		if len(rows) != n {
			t.Fatalf("got %d for %d", len(rows), uid)
		}
	}
	list(vetA2, 0)
	list(vetA, 1)
	v["shared"] = true
	expect(t, call(t, vetA, "PUT", path+"/1", v), 200)
	list(vetA2, 1)
	list(vetB, 0)
	expect(t, call(t, vetA2, "PUT", path+"/1", v), 404)
	expect(t, call(t, vetB, "DELETE", path+"/1", nil), 404)
	expect(t, call(t, vetA, "DELETE", path+"/1", nil), 200)
	list(vetA, 0)
}

func TestPriceCatalogScope(t *testing.T) {
	reset(t)
	unlockAdminMode(t, vetA)
	c := map[string]any{"category": "drug", "unit": "აბი", "vets": []uint{vetB}}
	v := map[string]any{"name": "Generic", "price": "12", "catalog": c}
	expect(t, call(t, vetA, "POST", "/api/prices", v), 400)
	c["vets"] = []uint{vetA}
	expect(t, call(t, vetA, "POST", "/api/prices", v), 201)
	r := call(t, vetA2, "GET", "/api/prices", nil)
	var rows []struct {
		Catalog struct {
			Unit string
			Vets []uint
		}
	}
	r.json(t, &rows)
	if len(rows) != 1 || rows[0].Catalog.Unit != "აბი" || len(rows[0].Catalog.Vets) != 1 {
		t.Fatalf("incorrect catalog %+v", rows)
	}
	c["category"] = "other"
	v["name"] = "ვაქცინაცია"
	expect(t, call(t, vetA, "POST", "/api/prices", v), 400)
}

func TestVisitLineTotals(t *testing.T) {
	reset(t)
	small := createTracked(t, "Item", "ml", 0.125)
	stock := createTracked(t, "Item", "ml", 2.875)
	unlockAdminMode(t, vetA)
	r := call(t, vetA, "POST", "/api/prices", map[string]any{"name": "Item", "price": "15.50", "catalog": map[string]any{"category": "drug", "unit": "ml"}})
	expect(t, r, 201)
	var item struct{ ID uint }
	r.json(t, &item)
	a := map[string]any{"id": item.ID, "name": "Item", "quantity": "0.25", "unit": "ml", "unitPrice": "15.50"}
	b := map[string]any{"id": item.ID, "name": "Item", "quantity": "2", "unit": "ml", "unitPrice": "15.50", "excluded": true}
	v := map[string]any{"uuid": fmt.Sprint(petA), "tp": 107, "price": "40", "lines": []any{a, b}, "visitKey": "unique"}
	r = call(t, vetA, "POST", "/api/procedures", v)
	expect(t, r, 201)
	var row struct {
		ID              uint
		Price, VisitKey string
		Lines           []struct{ Excluded bool }
	}
	r.json(t, &row)
	r = call(t, vetA, "GET", fmt.Sprintf("/api/procedures/%d", row.ID), nil)
	row.Price = ""
	row.Lines = nil
	row.VisitKey = ""
	r.json(t, &row)
	if row.Price != "43.88" || row.VisitKey != "unique" || len(row.Lines) != 2 || !row.Lines[1].Excluded {
		t.Fatalf("%+v", row)
	}
	balance(t, small.ID, 0)
	balance(t, stock.ID, 0.75)
	path := fmt.Sprintf("/api/procedures/%d/lines", row.ID)
	edit := map[string]any{"visitKey": "unique", "base": "40", "previous": []any{a, b}, "lines": []any{b}}
	expect(t, call(t, vetA, "PUT", path, edit), 200)
	expect(t, call(t, vetA, "PUT", path, edit), 200)
	balance(t, stock.ID, 1)
	var amount string
	must(t, db.Raw("SELECT price FROM vaccination WHERE id=?", row.ID).Scan(&amount).Error)
	if amount != "40.00" {
		t.Fatal(amount)
	}
	edit["lines"] = []any{a}
	expect(t, call(t, vetA, "PUT", path, edit), 409)
	edit["previous"] = []any{b}
	edit["base"] = "1"
	expect(t, call(t, vetA, "PUT", path, edit), 409)
	edit["base"] = "40"
	a["quantity"] = "invalid"
	expect(t, call(t, vetA, "PUT", path, edit), 400)
	a["quantity"] = "0.25"
	// A pre-ledger visit has no historical withdrawals to debit or return.
	must(t, db.Exec("DELETE FROM vetapp_private.stock_usage WHERE procedure_id=?", row.ID).Error)
	expect(t, call(t, vetA, "PUT", path, edit), 200)
	balance(t, stock.ID, 1)
	edit["previous"] = []any{a}
	edit["lines"] = []any{a, a}
	expect(t, call(t, vetA, "PUT", path, edit), 200)
	balance(t, stock.ID, 0.75)
	must(t, db.Exec("UPDATE vaccination SET phone='1' WHERE id=?", row.ID).Error)
	expect(t, call(t, vetA, "PUT", path, edit), 409)
	a["unitPrice"] = "0"
	expect(t, call(t, vetA, "POST", "/api/procedures", v), 400)
}

func TestTeamAccessAndLeave(t *testing.T) {
	reset(t)
	path := "/api/staff/team"
	expect(t, call(t, vetA, "GET", path, nil), 403)
	unlockAdminMode(t, vetA)
	v := map[string]any{"vetId": vetA2, "name": "A", "surname": "B", "position": "vet", "email": "example@test.invalid", "phone": "5", "personal": "1", "from": "2027-01-01", "to": "2027-01-05", "salary": "100", "percent": "10"}
	expect(t, call(t, vetA, "PUT", path, v), 200)
	expect(t, call(t, vetA2, "GET", path, nil), 403)
	expect(t, call(t, vetA, "GET", path+"?from=2027-01-01&to=2027-01-31", nil), 200)
	for date, ok := range map[string]bool{"2027-01-05": false, "2027-01-06": true} {
		r := call(t, vetA, "GET", fmt.Sprintf("/api/appointments/slots?date=%s&vet_id=%d", date, vetA2), nil)
		expect(t, r, 200)
		var slots []struct{ Available bool }
		r.json(t, &slots)
		if len(slots) == 0 || slots[0].Available != ok {
			t.Fatalf("wrong availability %s", date)
		}
	}
}

func TestCatalogImportRollback(t *testing.T) {
	reset(t)
	unlockAdminMode(t, vetA)
	rows := []map[string]any{{"name": "First", "price": "5"}, {"name": "Second", "price": "20", "catalog": map[string]any{"category": "deworm", "unit": "bad"}}}
	expect(t, call(t, vetA, "POST", "/api/prices/import", rows), 400)
	var count int64
	must(t, db.Table("prices").Where("zip=?", clinicA).Count(&count).Error)
	if count != 0 {
		t.Fatal("partial import")
	}
	expect(t, call(t, vetA, "POST", "/api/prices/import", rows[:1]), 200)
}

func TestOperationsScope(t *testing.T) {
	reset(t)
	unlockAdminMode(t, vetA)
	path := "/api/staff/operations"
	expect(t, call(t, vetA2, "GET", path, nil), 403)
	expect(t, call(t, vetA, "PUT", path, map[string]any{"alerts": map[string]any{"waiting": map[string]any{"text": "Ready", "recipients": []uint{vetA2}}}}), 200)
	alerts := "/api/staff/alerts"
	expect(t, call(t, vetA, "POST", alerts, map[string]string{"kind": "waiting", "pet": fmt.Sprint(petA), "vet": fmt.Sprint(vetA2)}), 200)
	for uid, count := range map[uint]int{vetA: 0, vetA2: 1, vetB: 0} {
		r := call(t, uid, "GET", alerts, nil)
		expect(t, r, 200)
		var events []struct{ Text string }
		r.json(t, &events)
		if len(events) != count || count == 1 && events[0].Text != "Ready" {
			t.Fatalf("alerts %d %+v", uid, events)
		}
	}
	expect(t, call(t, vetA, "PUT", path, map[string]any{"rules": []map[string]any{{"network": "192.168.1.*", "role": "vet", "allow": true}}}), 200)
	expect(t, call(t, vetA2, "GET", alerts, nil), 403)
	expect(t, call(t, vetA, "GET", path, nil), 200)
}

func TestStaffSelfService(t *testing.T) {
	reset(t)
	unlockAdminMode(t, vetA)
	v := map[string]any{"vetId": vetA2, "name": "A", "surname": "B", "position": "vet", "email": "abc@test.invalid", "phone": "5", "personal": "private", "salary": "600", "account": "private"}
	expect(t, call(t, vetA, "PUT", "/api/staff/team", v), 200)
	path := "/api/staff/profile"
	r := call(t, vetA2, "GET", path, nil)
	expect(t, r, 200)
	var p map[string]any
	r.json(t, &p)
	if len(p) != 8 || p["salary"] != nil || p["personal"] != nil || p["account"] != nil {
		t.Fatal("private information exposed")
	}
	p["salary"] = "100"
	expect(t, call(t, vetA2, "PUT", path, p), 400)
	delete(p, "salary")
	p["bio"] = "new"
	expect(t, call(t, vetA2, "PUT", path, p), 200)
	expect(t, call(t, vetB, "PUT", path, p), 404)
	var team []map[string]any
	call(t, vetA, "GET", "/api/staff/team", nil).json(t, &team)
	if len(team) != 1 || team[0]["salary"] != "600" || team[0]["bio"] != "new" {
		t.Fatal("unexpected profile merge")
	}
}

func TestBranchBooking(t *testing.T) {
	reset(t)
	unlockAdminMode(t, vetA)
	v := map[string]any{"vetId": vetA2, "name": "A", "surname": "B", "position": "vet", "email": "abc@test.invalid", "phone": "5", "personal": "private", "shifts": []map[string]any{{"branch": "A", "start": "09:00", "end": "11:00", "days": []int{1}}, {"branch": "B", "start": "11:00", "end": "13:00", "days": []int{1}}}}
	expect(t, call(t, vetA, "PUT", "/api/staff/team", v), 200)
	path := "/api/appointments"
	body := map[string]any{"date": "2026-10-05", "time": "09:00", "vetname": fmt.Sprint(vetA2), "pname": "test", "tpname": "exam", "branch": "B"}
	expect(t, call(t, vetA, "POST", path, body), 422)
	delete(body, "branch")
	expect(t, call(t, vetA, "POST", path, body), 400)
	body["branch"] = "A"
	r := call(t, vetA, "POST", path, body)
	expect(t, r, 201)
	var a struct {
		ID     uint
		Branch string
	}
	r.json(t, &a)
	if a.Branch != "A" {
		t.Fatal("branch not returned")
	}
	var list struct{ Data []struct{ Branch string } }
	call(t, vetA, "GET", path+"?date=2026-10-05", nil).json(t, &list)
	if len(list.Data) == 0 || list.Data[0].Branch != "A" {
		t.Fatal("branch not persisted")
	}
	expect(t, call(t, vetA, "DELETE", path+"/"+fmt.Sprint(a.ID), nil), 200)
}

func TestWarehouseAndAssignmentGuards(t *testing.T) {
	reset(t)
	unlockAdminMode(t, vetA)
	path := "/api/staff/team"
	v := map[string]any{"vetId": vetA2, "name": "A", "surname": "B", "position": "vet", "email": "abc@test.invalid", "phone": "5", "personal": "private", "assignments": []map[string]any{{"id": 999999, "add": true}}}
	expect(t, call(t, vetA, "PUT", path, v), 400)
	delete(v, "assignments")
	expect(t, call(t, vetA, "PUT", path, v), 200)
	var rows []struct{ ID uint }
	call(t, vetA, "GET", path, nil).json(t, &rows)
	if len(rows) != 1 {
		t.Fatal("team write was not atomic")
	}
	v["id"] = rows[0].ID
	v["inactive"] = true
	expect(t, call(t, vetA, "PUT", "/api/staff/operations", map[string]any{"warehouse": rows[0].ID}), 200)
	expect(t, call(t, vetA, "PUT", path, v), 409)
	expect(t, call(t, vetA, "DELETE", fmt.Sprintf("/api/staff/%d", vetA2), nil), 409)
	expect(t, call(t, vetA, "PUT", "/api/staff/operations", map[string]any{"warehouse": 0}), 200)
	expect(t, call(t, vetA, "PUT", path, v), 200)
	v["inactive"] = false
	expect(t, call(t, vetA, "PUT", path, v), 200)
}

func TestStockBatch(t *testing.T) {
	reset(t)
	path := "/api/shop/products"
	v := map[string]any{"name": "Test", "quantity": 1, "unitPrice": "1.50", "serial": "abc", "expiry": "2027-02-29"}
	expect(t, call(t, vetA, "POST", path, v), 400)
	v["expiry"] = "2028-02-29"
	r := call(t, vetA, "POST", path, v)
	expect(t, r, 201)
	var row struct {
		ID             uint
		Serial, Expiry string
	}
	r.json(t, &row)
	if row.Serial != "abc" || row.Expiry != "2028-02-29" {
		t.Fatal("batch fields lost")
	}
	path += fmt.Sprint("/", row.ID)
	expect(t, call(t, vetB, "PUT", path, map[string]string{"serial": "bad"}), 404)
	r = call(t, vetA, "PUT", path, map[string]string{"serial": "xyz"})
	expect(t, r, 200)
	r.json(t, &row)
	if row.Serial != "xyz" || row.Expiry != "2028-02-29" {
		t.Fatal("partial update lost batch")
	}
}
