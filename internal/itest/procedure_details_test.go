package itest

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
)

type procWithDetails struct {
	ID       uint   `json:"id"`
	TP       int    `json:"tp"`
	Vac      string `json:"vac"`
	Ser      string `json:"ser"`
	Expiry   string `json:"expiry"`
	Quantity string `json:"quantity"`
	Unit     string `json:"unit"`
	Phone    string `json:"phone"`
}

func detailCount(t *testing.T) int64 {
	t.Helper()
	var n int64
	must(t, db.Raw(`SELECT COUNT(*) FROM vetapp_private.procedure_details`).Scan(&n).Error)
	return n
}

// Expiry date and amount are saved beside the legacy row, returned on
// create / get / list / update, editable on their own, and removed with
// the procedure.
func TestProcedureExpiryAndQuantity(t *testing.T) {
	reset(t)
	pet := fmt.Sprint(petA)

	r := call(t, vetA, "POST", "/api/procedures", map[string]interface{}{
		"uuid": pet, "tp": 12, "date": "2026-12-10", "date2": "2027-03-10", "deh": "Drontal", "price": "15",
		"expiry": "2027-06-30", "quantity": "0,50", "unit": "აბი",
	})
	expect(t, r, http.StatusCreated)
	var created procWithDetails
	r.json(t, &created)
	if created.Expiry != "2027-06-30" || created.Quantity != "0.5" || created.Unit != "აბი" {
		t.Fatalf("created = %+v", created)
	}

	path := fmt.Sprintf("/api/procedures/%d", created.ID)
	var got procWithDetails
	r = call(t, vetA, "GET", path, nil)
	expect(t, r, http.StatusOK)
	r.json(t, &got)
	if got.Quantity != "0.5" || got.Expiry != "2027-06-30" {
		t.Fatalf("get = %+v", got)
	}

	var list struct{ Data []procWithDetails }
	r = call(t, vetA, "GET", "/api/procedures?pet_id="+pet, nil)
	expect(t, r, http.StatusOK)
	r.json(t, &list)
	if len(list.Data) != 1 || list.Data[0].Unit != "აბი" {
		t.Fatalf("list = %+v", list.Data)
	}

	// Only the quantity changes; expiry and unit keep their values.
	r = call(t, vetA, "PUT", path, map[string]interface{}{"quantity": "2"})
	expect(t, r, http.StatusOK)
	r.json(t, &got)
	if got.Quantity != "2" || got.Unit != "აბი" || got.Expiry != "2027-06-30" {
		t.Fatalf("after quantity edit = %+v", got)
	}

	for _, bad := range []map[string]interface{}{
		{"quantity": "0"},
		{"quantity": "-1"},
		{"quantity": "1.2345"},
		{"unit": "საყელო"}, // an ectoparasite unit on a dehelminization
		{"expiry": "30.06.2027"},
		{"expiry": "2026-12-09"},
		{"date": "2027-07-01"},
		{"expiry": "0000-01-01"}, // Go parses it; a Postgres DATE does not
		{"quantity": 2},
		{"quantity": "", "unit": "აბი"}, // a unit without an amount
	} {
		expect(t, call(t, vetA, "PUT", path, bad), http.StatusBadRequest)
	}
	// Leading zeros come back the way Postgres stores them.
	r = call(t, vetA, "PUT", path, map[string]interface{}{"quantity": "00,50"})
	expect(t, r, http.StatusOK)
	r.json(t, &got)
	if got.Quantity != "0.5" {
		t.Fatalf("quantity 00,50 saved as %q", got.Quantity)
	}
	expect(t, call(t, vetA, "PUT", path, map[string]interface{}{"quantity": "2"}), http.StatusOK)
	// A failed edit changes nothing.
	r = call(t, vetA, "GET", path, nil)
	r.json(t, &got)
	if got.Quantity != "2" || got.Unit != "აბი" {
		t.Fatalf("after rejected edits = %+v", got)
	}

	// Another clinic can neither read nor change them.
	expect(t, call(t, vetB, "PUT", path, map[string]interface{}{"quantity": "1"}), http.StatusNotFound)

	// Clearing all three removes the row.
	expect(t, call(t, vetA, "PUT", path, map[string]interface{}{"expiry": "", "quantity": "", "unit": ""}), http.StatusOK)
	if n := detailCount(t); n != 0 {
		t.Fatalf("%d detail rows after clearing", n)
	}

	// Types without an amount refuse the fields.
	expect(t, call(t, vetA, "POST", "/api/procedures", map[string]interface{}{
		"uuid": pet, "tp": 108, "price": "30", "quantity": "1",
	}), http.StatusBadRequest)
	surgery := call(t, vetA, "POST", "/api/procedures", map[string]interface{}{"uuid": pet, "tp": 108, "price": "30"})
	expect(t, surgery, http.StatusCreated)
	var s procWithDetails
	surgery.json(t, &s)
	expect(t, call(t, vetA, "PUT", fmt.Sprintf("/api/procedures/%d", s.ID), map[string]interface{}{"expiry": "2027-01-01"}), http.StatusBadRequest)
	// …but empty ones are accepted, as on create.
	expect(t, call(t, vetA, "PUT", fmt.Sprintf("/api/procedures/%d", s.ID), map[string]interface{}{"expiry": "", "coment": "ok"}), http.StatusOK)

	// A vaccine with every field, then deleted: the details go too.
	r = call(t, vetA, "POST", "/api/procedures", map[string]interface{}{
		"uuid": pet, "tp": 1, "date": "2026-12-10", "date2": "2027-12-10", "vac": "ცოფის საწინააღმდეგო ვაქცინა",
		"vacn": "Rabisin", "ser": "L1234", "coment": "routine", "price": "25", "expiry": "2027-01-31", "quantity": "1", "unit": "დოზა",
	})
	expect(t, r, http.StatusCreated)
	var vac procWithDetails
	r.json(t, &vac)
	if detailCount(t) != 1 {
		t.Fatal("vaccine details not saved")
	}
	expect(t, call(t, vetA, "DELETE", fmt.Sprintf("/api/procedures/%d", vac.ID), nil), http.StatusOK)
	if n := detailCount(t); n != 0 {
		t.Fatalf("%d detail rows after deleting the procedure", n)
	}

	// A paid procedure keeps its details editable (no money changes).
	paid := call(t, vetA, "POST", "/api/procedures", map[string]interface{}{
		"uuid": pet, "tp": 11, "price": "35", "vac1": "Advantix", "quantity": "1", "unit": "პიპეტი",
	})
	expect(t, paid, http.StatusCreated)
	var e procWithDetails
	paid.json(t, &e)
	must(t, db.Exec(`UPDATE vaccination SET phone = '1' WHERE id = ?`, e.ID).Error)
	expect(t, call(t, vetA, "PUT", fmt.Sprintf("/api/procedures/%d", e.ID), map[string]interface{}{"expiry": "2028-01-01"}), http.StatusOK)
	expect(t, call(t, vetA, "DELETE", fmt.Sprintf("/api/procedures/%d", e.ID), nil), http.StatusConflict)
	if n := detailCount(t); n != 1 {
		t.Fatalf("%d detail rows; the paid procedure's must stay", n)
	}
}

// The forms carry the new fields: required serial and next visit on
// vaccines, units and quick periods.
func TestProcedureFormsDetails(t *testing.T) {
	reset(t)
	type field struct {
		Column   string   `json:"column"`
		Kind     string   `json:"kind"`
		Required bool     `json:"required"`
		Units    []string `json:"units"`
		Presets  []string `json:"presets"`
	}
	var forms []struct {
		TP     int     `json:"tp"`
		Fields []field `json:"fields"`
	}
	r := call(t, vetA, "GET", "/api/procedures/forms?species=dog", nil)
	expect(t, r, http.StatusOK)
	r.json(t, &forms)
	find := func(tp int, col string) *field {
		for _, f := range forms {
			if f.TP != tp {
				continue
			}
			for i := range f.Fields {
				if f.Fields[i].Column == col {
					return &f.Fields[i]
				}
			}
		}
		return nil
	}
	if f := find(1, "ser"); f == nil || !f.Required {
		t.Errorf("vaccine serial = %+v", f)
	}
	if f := find(1, "date2"); f == nil || !f.Required || fmt.Sprint(f.Presets) != "[21d 28d 1y 3y]" {
		t.Errorf("vaccine next visit = %+v", f)
	}
	if f := find(12, "quantity"); f == nil || f.Kind != "quantity" || fmt.Sprint(f.Units) != "[აბი წვეთი მლ]" {
		t.Errorf("dehelminization quantity = %+v", f)
	}
	if f := find(11, "date2"); f == nil || f.Required || fmt.Sprint(f.Presets) != "[28d 30d 84d 6m 8m]" {
		t.Errorf("ecto next visit = %+v", f)
	}
	if f := find(11, "expiry"); f == nil || f.Kind != "date" {
		t.Errorf("ecto expiry = %+v", f)
	}
}

// Two partial edits of a record without details yet must not erase each
// other, and an edit racing a delete must not deadlock.
func TestProcedureDetailsConcurrentEdits(t *testing.T) {
	reset(t)
	pet := fmt.Sprint(petA)
	for round := 0; round < 5; round++ {
		r := call(t, vetA, "POST", "/api/procedures", map[string]interface{}{"uuid": pet, "tp": 12, "deh": "Drontal", "price": "15"})
		expect(t, r, http.StatusCreated)
		var p procWithDetails
		r.json(t, &p)
		path := fmt.Sprintf("/api/procedures/%d", p.ID)

		var wg sync.WaitGroup
		codes := make([]int, 2)
		for i, body := range []map[string]interface{}{{"expiry": "2028-02-02"}, {"quantity": "3", "unit": "აბი"}} {
			wg.Add(1)
			go func(i int, body map[string]interface{}) {
				defer wg.Done()
				codes[i] = call(t, vetA, "PUT", path, body).Code
			}(i, body)
		}
		wg.Wait()
		if codes[0] != http.StatusOK || codes[1] != http.StatusOK {
			t.Fatalf("round %d: codes %v", round, codes)
		}
		var got procWithDetails
		call(t, vetA, "GET", path, nil).json(t, &got)
		if got.Expiry != "2028-02-02" || got.Quantity != "3" || got.Unit != "აბი" {
			t.Fatalf("round %d: lost an edit: %+v", round, got)
		}

		// Edit and delete at once: each ends cleanly (no 500 from a deadlock).
		codes = make([]int, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			codes[0] = call(t, vetA, "PUT", path, map[string]interface{}{"quantity": "4"}).Code
		}()
		go func() { defer wg.Done(); codes[1] = call(t, vetA, "DELETE", path, nil).Code }()
		wg.Wait()
		if codes[1] != http.StatusOK || (codes[0] != http.StatusOK && codes[0] != http.StatusNotFound) {
			t.Fatalf("round %d: edit/delete codes %v", round, codes)
		}
		if n := detailCount(t); n != 0 {
			t.Fatalf("round %d: %d detail rows left after delete", round, n)
		}
	}
}
