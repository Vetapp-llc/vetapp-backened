package itest

import (
	"fmt"
	"testing"
	"vetapp-backend/internal/models"
)

func createTracked(t *testing.T, name, unit string, initial float64) models.ShopProduct {
	t.Helper()
	r := call(t, vetA, "POST", "/api/shop/products", map[string]any{"name": name, "clinicalUnit": unit, "quantity": initial, "unitPrice": "15"})
	expect(t, r, 201)
	var p models.ShopProduct
	r.json(t, &p)
	if p.ClinicalUnit != unit || p.Quantity != initial {
		t.Fatal(p)
	}
	return p
}

func balance(t *testing.T, id uint, want float64) {
	t.Helper()
	var row models.ShopProduct
	must(t, db.First(&row, id).Error)
	if row.Quantity != want {
		t.Fatalf("product %d balance %v want %v", id, row.Quantity, want)
	}
}

func TestClinicalStockReversal(t *testing.T) {
	reset(t)
	p := createTracked(t, "Drontal", "აბი", 1.75)
	path := fmt.Sprintf("/api/shop/products/%d", p.ID)
	expect(t, call(t, vetA, "PUT", path, map[string]any{"serial": "s1", "expiry": "2027-06-30"}), 200)
	v := map[string]any{"uuid": fmt.Sprint(petA), "tp": 12, "date": "2026-12-10", "deh": "Drontal", "price": "15", "expiry": "2027-06-30", "quantity": "0,50", "unit": "აბი", "ser": "wrong"}
	expect(t, call(t, vetA, "POST", "/api/procedures", v), 400)
	v["ser"] = "s1"
	var created models.Procedure
	for i := 0; i < 2; i++ {
		r := callWithHeader(t, vetA, "POST", "/api/procedures", v, "Idempotency-Key", "stock-replay-12345")
		expect(t, r, 201)
		r.json(t, &created)
		balance(t, p.ID, 1.25)
	}
	expect(t, call(t, vetA, "PUT", path, map[string]any{"expectedQuantity": 1.75, "quantity": 1.75}), 409)
	expect(t, call(t, vetA, "DELETE", path, nil), 409)
	record := fmt.Sprintf("/api/procedures/%d", created.ID)
	expect(t, call(t, vetA, "PUT", record, map[string]string{"quantity": "2"}), 400)
	balance(t, p.ID, 1.25)
	expect(t, call(t, vetA, "PUT", record, map[string]string{"quantity": "0.125"}), 200)
	balance(t, p.ID, 1.625)
	expect(t, call(t, vetA, "DELETE", record, nil), 200)
	balance(t, p.ID, 1.75)
	expect(t, call(t, vetA, "DELETE", record, nil), 404)
	balance(t, p.ID, 1.75)
}

func TestPaidVetLocked(t *testing.T) {
	reset(t)
	p := insertProc(t, models.Procedure{UUID: fmt.Sprint(petA), SK: clinicA, TP: 107, Phone: "1", VetName: fmt.Sprint(vetA)})
	expect(t, call(t, vetA, "PUT", fmt.Sprintf("/api/procedures/%d", p.ID), map[string]string{"vetname": fmt.Sprint(vetA2)}), 400)
}

func TestConcurrentClinicalStock(t *testing.T) {
	reset(t)
	p := createTracked(t, "Drontal", "აბი", 1)
	v := map[string]any{"uuid": fmt.Sprint(petA), "tp": 12, "date": "2026-12-10", "deh": "Drontal", "price": "15", "quantity": "0.25", "unit": "აბი"}
	codes := raceN(t, 8, func() resp { return call(t, vetA, "POST", "/api/procedures", v) })
	if codes[201] != 4 || codes[400] != 4 {
		t.Fatal(codes)
	}
	balance(t, p.ID, 0)
	var n int64
	must(t, db.Model(&models.Procedure{}).Where("deh=?", "Drontal").Count(&n).Error)
	if n != 4 {
		t.Fatal(n)
	}
}

func TestConcurrentSaleRestock(t *testing.T) {
	reset(t)
	p := createTracked(t, "Retail", "მლ", 3.5)
	r := call(t, vetA, "POST", "/api/shop/realize", map[string]any{"productId": p.ID, "quantity": 2, "date": "2026-10-20", "method": "card"})
	expect(t, r, 201)
	var sale struct{ ID uint }
	r.json(t, &sale)
	balance(t, p.ID, 1.5)
	codes := raceN(t, 8, func() resp { return call(t, vetA, "DELETE", fmt.Sprintf("/api/shop/%d", sale.ID), nil) })
	if codes[200] != 1 || codes[404] != 7 {
		t.Fatal(codes)
	}
	balance(t, p.ID, 3.5)
}

func TestLegacyPriceDoesNotBypassEligibility(t *testing.T) {
	reset(t)
	unlockAdminMode(t, vetA)
	for _, p := range []map[string]any{{"name": "exam", "price": "1"}, {"name": "exam", "price": "2", "catalog": map[string]any{"category": "other", "vets": []uint{vetA2}}}} {
		expect(t, call(t, vetA, "POST", "/api/prices", p), 201)
	}
	body := map[string]any{"date": "2026-10-05", "time": "09:00", "vetname": fmt.Sprint(vetA), "pname": "test", "tpname": "exam"}
	expect(t, call(t, vetA, "POST", "/api/appointments", body), 422)
	body["vetname"] = fmt.Sprint(vetA2)
	expect(t, call(t, vetA, "POST", "/api/appointments", body), 201)
}

func TestDeactivationKeepsPastSalary(t *testing.T) {
	reset(t)
	unlockAdminMode(t, vetA)
	v := map[string]any{"vetId": vetA2, "name": "A", "surname": "B", "position": "vet", "email": "a@test.invalid", "phone": "5", "personal": "1", "salary": "100", "employedFrom": "2024-01-01"}
	expect(t, call(t, vetA, "PUT", "/api/staff/team", v), 200)
	var id uint
	must(t, db.Raw("SELECT id FROM vetapp_private.team WHERE vet_id=?", vetA2).Scan(&id).Error)
	v["id"] = id
	v["inactive"] = true
	expect(t, call(t, vetA, "PUT", "/api/staff/team", v), 200)
	r := call(t, vetA, "GET", "/api/staff/team?report=1&from=2024-02-01&to=2024-02-29", nil)
	expect(t, r, 200)
	var result struct {
		Profiles []struct {
			Fixed      int
			EmployedTo string
		}
	}
	r.json(t, &result)
	if len(result.Profiles) != 1 || result.Profiles[0].Fixed != 10000 || result.Profiles[0].EmployedTo == "" {
		t.Fatalf("past pay lost: %+v", result)
	}
}
