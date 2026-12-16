package itest

import (
	"fmt"
	"net/http"
	"sync"
	"testing"

	"vetapp-backend/internal/models"
)

type petCard struct {
	Weight string  `json:"weight"`
	Died   bool    `json:"died"`
	DiedOn *string `json:"diedOn"`
	Notes  string  `json:"notes"`
}

func getPetCard(t *testing.T, as uint, path string) petCard {
	t.Helper()
	r := call(t, as, "GET", path, nil)
	expect(t, r, http.StatusOK)
	var c petCard
	r.json(t, &c)
	return c
}

func TestPetCardFields(t *testing.T) {
	reset(t)
	path := fmt.Sprintf("/api/pets/%d", petA)

	expect(t, call(t, vetA, "PUT", path, map[string]interface{}{
		"name": "იოში", "weight": "4,50", "died": true, "diedOn": "2026-01-02", "notes": "  იკბინება  ",
	}), http.StatusOK)
	c := getPetCard(t, vetA, path)
	if c.Weight != "4.5" || !c.Died || c.DiedOn == nil || *c.DiedOn != "2026-01-02" || c.Notes != "იკბინება" {
		t.Fatalf("clinic A card = %+v", c)
	}

	// Weight and death are the pet's; the note is clinic A's alone.
	other := getPetCard(t, vetB, path+"?owner_id="+ownerID)
	if other.Weight != "4.5" || !other.Died || other.Notes != "" {
		t.Errorf("clinic B card = %+v", other)
	}
	if a := getPetCard(t, admin, path); a.Notes != "" || a.Weight != "4.5" {
		t.Errorf("admin card = %+v", a)
	}

	for _, bad := range []map[string]interface{}{
		{"weight": "0"},
		{"weight": "4.555"},
		{"weight": "1200"},
		{"died": true, "diedOn": "2999-01-01"},
		{"died": true, "diedOn": "02.01.2026"},
	} {
		expect(t, call(t, vetA, "PUT", path, bad), http.StatusBadRequest)
	}
	expect(t, call(t, admin, "PUT", path, map[string]interface{}{"notes": "x"}), http.StatusBadRequest)

	// Alive again clears the date; an empty weight and note clear them.
	expect(t, call(t, vetA, "PUT", path, map[string]interface{}{"died": false, "weight": "", "notes": ""}), http.StatusOK)
	c = getPetCard(t, vetA, path)
	if c.Died || c.DiedOn != nil || c.Weight != "" || c.Notes != "" {
		t.Errorf("cleared card = %+v", c)
	}
	var n int64
	db.Raw(`SELECT COUNT(*) FROM vetapp_private.clinic_pet_notes`).Scan(&n)
	if n != 0 {
		t.Errorf("%d note rows after clearing", n)
	}

	// A pet the clinic cannot open cannot be changed either.
	expect(t, call(t, vetB, "PUT", path, map[string]interface{}{"weight": "9"}), http.StatusNotFound)
}

type ownerCard struct {
	AdditionalPhones []string `json:"additionalPhones"`
	Name             string   `json:"name"`
	Phone            string   `json:"phone"`
	Email            string   `json:"email"`
	HasAccount       bool     `json:"hasAccount"`
	Address          string   `json:"address"`
	Discount         int      `json:"discount"`
	Notes            string   `json:"notes"`
	Summary          *struct {
		FirstVisit *string `json:"firstVisit"`
		LastVisit  *string `json:"lastVisit"`
		Procedures int     `json:"procedures"`
		Paid       string  `json:"paid"`
		Debt       string  `json:"debt"`
	} `json:"summary"`
}

func getOwnerCard(t *testing.T, as uint, id string) ownerCard {
	t.Helper()
	r := call(t, as, "GET", "/api/owners/"+id, nil)
	expect(t, r, http.StatusOK)
	var c ownerCard
	r.json(t, &c)
	return c
}

func TestOwnerCardClinicFieldsAndSummary(t *testing.T) {
	reset(t)
	insertProc(t, models.Procedure{UUID: fmt.Sprint(petA), TP: 1, SK: clinicA, Phone: "1", Price: "30", Date: "2026-03-01", Owner: ownerID})
	insertProc(t, models.Procedure{UUID: fmt.Sprint(petA), TP: 1, SK: clinicA, Phone: "0", Price: "20.5", Date: "2026-05-10", Owner: ownerID})
	insertProc(t, models.Procedure{UUID: fmt.Sprint(petB), TP: 1, SK: clinicB, Phone: "0", Price: "99", Date: "2025-01-01", Owner: ownerID})
	// The pet's earlier owner's visit stays theirs (pet transferred since).
	insertProc(t, models.Procedure{UUID: fmt.Sprint(petA), TP: 1, SK: clinicA, Phone: "0", Price: "42", Date: "2025-06-01", Owner: "01010101010"})
	// Paid is the money taken (a 10% discount on the 30), not the price;
	// a payment on a day without this owner's visit is not theirs.
	must(t, db.Create(&models.Payment{UUID: fmt.Sprint(petA), Date: "2026-03-01", SK: clinicA, Amount: "27", Method: models.PayMethodCash}).Error)
	must(t, db.Create(&models.Payment{UUID: fmt.Sprint(petA), Date: "2025-06-01", SK: clinicA, Amount: "42", Method: models.PayMethodCash}).Error)

	c := getOwnerCard(t, vetA, ownerID)
	if !c.HasAccount || c.Summary == nil || c.Summary.Procedures != 2 || c.Summary.Paid != "27" || c.Summary.Debt != "20.5" ||
		c.Summary.FirstVisit == nil || *c.Summary.FirstVisit != "2026-03-01" || *c.Summary.LastVisit != "2026-05-10" {
		t.Fatalf("clinic A owner card = %+v summary %+v", c, c.Summary)
	}

	// The clinic's own fields save even though the owner has an account.
	expect(t, call(t, vetA, "PUT", "/api/owners/"+ownerID, map[string]interface{}{
		"address": "თბილისი, ვაჟა-ფშაველას 1", "discount": 10, "notes": "VIP",
	}), http.StatusOK)
	c = getOwnerCard(t, vetA, ownerID)
	if c.Address != "თბილისი, ვაჟა-ფშაველას 1" || c.Discount != 10 || c.Notes != "VIP" {
		t.Errorf("saved clinic fields = %+v", c)
	}
	if b := getOwnerCard(t, vetB, ownerID); b.Address != "" || b.Discount != 0 || b.Notes != "" || b.Summary.Procedures != 1 {
		t.Errorf("clinic B sees clinic A's fields: %+v", b)
	}

	expect(t, call(t, vetA, "PUT", "/api/owners/"+ownerID, map[string]interface{}{"discount": 101}), http.StatusBadRequest)
	expect(t, call(t, vetA, "PUT", "/api/owners/"+ownerID, map[string]interface{}{"discount": -1}), http.StatusBadRequest)

	// Unchanged contacts pass; changing them is the app user's call.
	expect(t, call(t, vetA, "PUT", "/api/owners/"+ownerID, map[string]interface{}{"name": "დავით აბაიაძე"}), http.StatusOK)
	r := call(t, vetA, "PUT", "/api/owners/"+ownerID, map[string]interface{}{"name": "სხვა სახელი"})
	expect(t, r, http.StatusConflict)
	var e struct{ Code string }
	r.json(t, &e)
	if e.Code != "owner_has_account" {
		t.Errorf("code = %q", e.Code)
	}
	var renamed int64
	db.Model(&models.Pet{}).Where("first_name = ?", "სხვა სახელი").Count(&renamed)
	if renamed != 0 {
		t.Errorf("%d pets renamed despite the account", renamed)
	}
}

func TestOwnerContactsWithoutAccount(t *testing.T) {
	reset(t)
	const walkIn = "01024065699"
	must(t, db.Create(&models.Pet{UUID: walkIn, Name: "ბობი", Pet: "ძაღლი", Vet: clinicA, Status: 1,
		FirstName: "ნინო", Phone: "599111111"}).Error)
	must(t, db.Create(&models.Pet{UUID: "1024065699", Name: "მურკა", Pet: "კატა", Vet: clinicA, Status: 1,
		FirstName: "ნინო", Phone: "599111111"}).Error)

	if c := getOwnerCard(t, vetA, walkIn); c.HasAccount {
		t.Fatal("walk-in owner reported as having an account")
	}
	expect(t, call(t, vetA, "PUT", "/api/owners/"+walkIn, map[string]interface{}{
		"name": "  ნინო   ბერიძე ", "phone": "+995 599 22-22-22", "email": "nino@example.ge",
	}), http.StatusOK)
	var pets []models.Pet
	must(t, db.Where("TRIM(uuid) IN ?", []string{walkIn, "1024065699"}).Find(&pets).Error)
	for _, p := range pets {
		if p.FirstName != "ნინო ბერიძე" || p.Phone != "599222222" || p.Email != "nino@example.ge" {
			t.Errorf("pet %d = %q %q %q", p.ID, p.FirstName, p.Phone, p.Email)
		}
	}

	for _, bad := range []map[string]interface{}{
		{"phone": ""},
		{"phone": "12"},
		{"name": "   "},
		{"email": "not an email"},
		{"email": "Nino <nino@example.ge>"},
	} {
		expect(t, call(t, vetA, "PUT", "/api/owners/"+walkIn, bad), http.StatusBadRequest)
	}

	// Clinic B never treated these pets: it may read the card, not change it.
	getOwnerCard(t, vetB, walkIn)
	expect(t, call(t, vetB, "PUT", "/api/owners/"+walkIn, map[string]interface{}{"notes": "x"}), http.StatusForbidden)
	expect(t, call(t, vetA, "PUT", "/api/owners/99999999999", map[string]interface{}{"notes": "x"}), http.StatusNotFound)
	// Owners cannot use the clinic route.
	expect(t, call(t, owner, "PUT", "/api/owners/"+walkIn, map[string]interface{}{"notes": "x"}), http.StatusForbidden)
}

func TestOwnerIDSpellingsAndDeletedOwners(t *testing.T) {
	reset(t)
	// Document numbers: a leading zero is part of the number.
	must(t, db.Create(&models.Pet{UUID: "A12345", Name: "ა", Pet: "ძაღლი", Vet: clinicA, Status: 1, FirstName: "Anna"}).Error)
	must(t, db.Create(&models.Pet{UUID: "0A12345", Name: "ბ", Pet: "ძაღლი", Vet: clinicB, Status: 1, FirstName: "Boris"}).Error)
	expect(t, call(t, vetA, "PUT", "/api/owners/0A12345", map[string]interface{}{"name": "X"}), http.StatusForbidden)
	var boris models.Pet
	must(t, db.Where("uuid = ?", "0A12345").First(&boris).Error)
	if boris.FirstName != "Boris" {
		t.Errorf("clinic A renamed clinic B's owner: %q", boris.FirstName)
	}

	// A legacy row without the leading zero still belongs to the account
	// holder: changing contacts through that spelling is refused too.
	must(t, db.Create(&models.Pet{UUID: "1024065601", Name: "გ", Pet: "კატა", Vet: clinicA, Status: 1, FirstName: "დავით აბაიაძე"}).Error)
	expect(t, call(t, vetA, "PUT", "/api/owners/1024065601", map[string]interface{}{"name": "სხვა"}), http.StatusConflict)

	// Pets of deleted accounts have a blank owner: no card to edit.
	must(t, db.Create(&models.Pet{UUID: "", Name: "დ", Pet: "კატა", Vet: clinicA, Status: 1}).Error)
	expect(t, call(t, vetA, "PUT", "/api/owners/%20", map[string]interface{}{"name": "X"}), http.StatusNotFound)
	expect(t, call(t, vetA, "GET", "/api/owners/%20", nil), http.StatusNotFound)
}

func TestCardEditsDoNotLoseEachOther(t *testing.T) {
	reset(t)
	path := fmt.Sprintf("/api/pets/%d", petA)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := map[string]interface{}{"weight": "7"}
			if i%2 == 1 {
				body = map[string]interface{}{"died": true, "diedOn": "2026-01-02"}
			}
			if r := call(t, vetA, "PUT", path, body); r.Code != http.StatusOK {
				t.Errorf("pet edit %d: %d %s", i, r.Code, r.Body)
			}
		}(i)
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := map[string]interface{}{"discount": 15}
			if i%2 == 1 {
				body = map[string]interface{}{"notes": "VIP"}
			}
			if r := call(t, vetA, "PUT", "/api/owners/"+ownerID, body); r.Code != http.StatusOK {
				t.Errorf("owner edit %d: %d %s", i, r.Code, r.Body)
			}
		}(i)
	}
	wg.Wait()
	if c := getPetCard(t, vetA, path); c.Weight != "7" || !c.Died {
		t.Errorf("pet card after concurrent edits = %+v", c)
	}
	if c := getOwnerCard(t, vetA, ownerID); c.Discount != 15 || c.Notes != "VIP" {
		t.Errorf("owner card after concurrent edits = %+v", c)
	}

	// Death before birth is refused in either order of edits.
	expect(t, call(t, vetA, "PUT", path, map[string]interface{}{"date": "2026-06-01"}), http.StatusBadRequest)
	expect(t, call(t, vetA, "PUT", path, map[string]interface{}{"date": "2020-06-01"}), http.StatusOK)
	expect(t, call(t, vetA, "PUT", path, map[string]interface{}{"diedOn": "2019-01-01"}), http.StatusBadRequest)

	// NUL cannot be stored in Postgres text: 400, not 500.
	expect(t, call(t, vetA, "PUT", path, map[string]interface{}{"notes": "a\u0000b"}), http.StatusBadRequest)
	expect(t, call(t, vetA, "PUT", "/api/owners/"+ownerID, map[string]interface{}{"notes": "a\u0000b"}), http.StatusBadRequest)
}

func TestOwnerContactsSyncEveryRow(t *testing.T) {
	reset(t)
	const id = "01024065688"
	must(t, db.Create(&models.Pet{UUID: id, Name: "ა", Pet: "ძაღლი", Vet: clinicA, Status: 1, FirstName: "ნინო", Phone: "599111111"}).Error)
	must(t, db.Create(&models.Pet{UUID: id, Name: "ბ", Pet: "ძაღლი", Vet: clinicA, Status: 1, FirstName: "ნინო", Phone: "599999999"}).Error)
	// Saving the number the card shows (the larger) aligns both rows.
	expect(t, call(t, vetA, "PUT", "/api/owners/"+id, map[string]interface{}{"phone": "599999999"}), http.StatusOK)
	var phones []string
	must(t, db.Model(&models.Pet{}).Where("uuid = ?", id).Distinct().Pluck("phone", &phones).Error)
	if len(phones) != 1 || phones[0] != "599999999" {
		t.Errorf("phones after save = %v", phones)
	}
}

func TestOwnerAdditionalPhones(t *testing.T) {
	reset(t)
	must(t, db.Model(&models.Pet{}).Where("uuid = ?", ownerID).Update("phone", "599000000").Error)
	path := "/api/owners/" + ownerID
	for _, numbers := range [][]string{{"+995599000000"}, {"555111222", "0555111222"}, {"bad"}} {
		expect(t, call(t, vetA, "PUT", path, map[string]any{"additionalPhones": numbers}), 400)
	}
	expect(t, call(t, vetA, "PUT", path, map[string]any{"additionalPhones": []string{"+995 555 11 12 22", "555333444"}}), 200)
	expect(t, call(t, vetA, "PUT", path, map[string]any{"notes": "note"}), 200)
	c := getOwnerCard(t, vetA, ownerID)
	if c.Phone != "599000000" || len(c.AdditionalPhones) != 2 || c.AdditionalPhones[0] != "555111222" || c.AdditionalPhones[1] != "555333444" {
		t.Fatalf("bad phones: %+v", c)
	}
	if len(getOwnerCard(t, vetB, ownerID).AdditionalPhones) != 0 {
		t.Fatal("shared numbers across clinics")
	}
	expect(t, call(t, vetA, "PUT", path, map[string]any{"additionalPhones": []string{}}), 200)
	if len(getOwnerCard(t, vetA, ownerID).AdditionalPhones) != 0 {
		t.Fatal("not cleared")
	}
}
