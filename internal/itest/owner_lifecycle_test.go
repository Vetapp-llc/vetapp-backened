package itest

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"vetapp-backend/internal/models"
)

func TestLoginWithPersonalID(t *testing.T) {
	reset(t)
	addOwner2(t)
	login := func(id, pw string) resp {
		return call(t, 0, "POST", "/api/auth/login", map[string]string{"email": id, "password": pw})
	}
	r := login(" "+owner2ID+" ", "secret-pass-2")
	expect(t, r, http.StatusOK)
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	r.json(t, &tok)
	claims, err := auth.ValidateAccessToken(tok.AccessToken)
	must(t, err)
	if claims.UserID != owner2 {
		t.Errorf("logged in as %d, want %d", claims.UserID, owner2)
	}
	expect(t, login(owner2ID, "wrong"), http.StatusUnauthorized)
	expect(t, login("00000000000", "secret-pass-2"), http.StatusUnauthorized)
	// Email still works.
	expect(t, login("O2@test.ge", "secret-pass-2"), http.StatusOK)
	// A blank identifier never matches accounts without a personal ID.
	expect(t, login("   ", "secret-pass-2"), http.StatusBadRequest)
	// Disabled accounts can't sign in by personal ID either.
	must(t, db.Model(&models.User{}).Where("id = ?", owner2).Update("status", "F").Error)
	expect(t, login(owner2ID, "secret-pass-2"), http.StatusUnauthorized)
}

func TestOwnerHidePetKeepsRecord(t *testing.T) {
	reset(t)
	path := fmt.Sprintf("/api/owner/pets/%d", petA)
	expect(t, call(t, owner, "DELETE", path, nil), http.StatusOK)

	var pet models.Pet
	must(t, db.First(&pet, petA).Error)
	if pet.UUID != ownerID {
		t.Errorf("pet row changed: %+v", pet)
	}
	expect(t, call(t, owner, "GET", path, nil), http.StatusNotFound)
	expect(t, call(t, owner, "GET", path+"/procedures", nil), http.StatusNotFound)
	expect(t, call(t, owner, "DELETE", path, nil), http.StatusNotFound)

	var list []struct{ ID string }
	r := call(t, owner, "GET", "/api/owner/pets", nil)
	expect(t, r, http.StatusOK)
	r.json(t, &list)
	if len(list) != 1 || list[0].ID != fmt.Sprint(petB) {
		t.Errorf("list = %+v, want only petB", list)
	}
	// Clinic still sees it.
	expect(t, call(t, vetA, "GET", fmt.Sprintf("/api/pets/%d", petA), nil), http.StatusOK)
}

func TestHomeProcedureSchedule(t *testing.T) {
	reset(t)
	base := fmt.Sprintf("/api/owner/pets/%d/home-procedures", petA)
	type item struct {
		ID          uint
		TimesPerDay int      `json:"times_per_day"`
		Times       []string `json:"times"`
		DoneToday   int      `json:"done_today"`
	}

	r := call(t, owner, "POST", base, map[string]interface{}{"name": "ერთხელ", "days": 3})
	expect(t, r, http.StatusCreated)
	var one item
	r.json(t, &one)
	if one.TimesPerDay != 1 || fmt.Sprint(one.Times) != "[09:00]" {
		t.Errorf("default = %+v", one)
	}

	r = call(t, owner, "POST", base, map[string]interface{}{"name": "სამჯერ", "days": 3, "times_per_day": 3})
	expect(t, r, http.StatusCreated)
	var three item
	r.json(t, &three)
	if three.TimesPerDay != 3 || fmt.Sprint(three.Times) != "[08:00 14:00 20:00]" {
		t.Errorf("3x default = %+v", three)
	}

	r = call(t, owner, "POST", base, map[string]interface{}{"name": "ორჯერ", "days": 3, "times_per_day": 2, "times": []string{"22:30", "07:15"}})
	expect(t, r, http.StatusCreated)
	var two item
	r.json(t, &two)
	if two.TimesPerDay != 2 || fmt.Sprint(two.Times) != "[07:15 22:30]" {
		t.Errorf("explicit = %+v", two)
	}

	for _, bad := range []map[string]interface{}{
		{"name": "x", "days": 3, "times_per_day": 7},
		{"name": "x", "days": 3, "times_per_day": 2, "times": []string{"09:00"}},
		{"name": "x", "days": 3, "times_per_day": 1, "times": []string{"24:00"}},
		{"name": "x", "days": 3, "times_per_day": 1, "times": []string{"9:00"}},
	} {
		expect(t, call(t, owner, "POST", base, bad), http.StatusBadRequest)
	}

	r = call(t, owner, "POST", fmt.Sprintf("%s/%d/done", base, three.ID), nil)
	expect(t, r, http.StatusCreated)
	var marked item
	r.json(t, &marked)
	if marked.DoneToday != 1 || marked.TimesPerDay != 3 {
		t.Errorf("after mark = %+v", marked)
	}
	// An old mark doesn't count for today.
	must(t, db.Create(&models.HomeProcedureDone{HomeProcedureID: fmt.Sprint(three.ID), DoneAt: "2020-01-01 09:00"}).Error)

	r = call(t, owner, "GET", base, nil)
	expect(t, r, http.StatusOK)
	var list []item
	r.json(t, &list)
	for _, it := range list {
		if it.ID == three.ID && it.DoneToday != 1 {
			t.Errorf("done_today = %d", it.DoneToday)
		}
	}

	// A legacy row without a schedule reads as once a day.
	legacy := models.HomeProcedure{PetID: fmt.Sprint(petA), StartDate: "2026-01-01", OwnerID: ownerID, PeriodCode: "2", Name: "ძველი"}
	must(t, db.Create(&legacy).Error)
	r = call(t, owner, "GET", base, nil)
	r.json(t, &list)
	for _, it := range list {
		if it.ID == legacy.ID && (it.TimesPerDay != 1 || fmt.Sprint(it.Times) != "[09:00]") {
			t.Errorf("legacy = %+v", it)
		}
	}

	expect(t, call(t, owner, "DELETE", fmt.Sprintf("%s/%d", base, three.ID), nil), http.StatusOK)
	var n int64
	db.Raw(`SELECT COUNT(*) FROM home_procedure_schedules WHERE homepro_id = ?`, three.ID).Scan(&n)
	if n != 0 {
		t.Errorf("schedule left behind")
	}
}

func TestHomeReminders(t *testing.T) {
	reset(t)
	today := time.Now().In(time.FixedZone("GE", 4*3600))
	start := today.AddDate(0, 0, -1).Format("2006-01-02")
	call(t, owner, "POST", fmt.Sprintf("/api/owner/pets/%d/home-procedures", petA),
		map[string]interface{}{"name": "მიმდინარე", "days": 5, "start_date": start, "times_per_day": 2})
	call(t, owner, "POST", fmt.Sprintf("/api/owner/pets/%d/home-procedures", petB),
		map[string]interface{}{"name": "დასრულებული", "days": 2, "start_date": "2020-01-01"})

	r := call(t, owner, "GET", "/api/owner/home-reminders", nil)
	expect(t, r, http.StatusOK)
	var items []struct {
		ID        uint     `json:"id"`
		PetID     string   `json:"pet_id"`
		PetName   string   `json:"pet_name"`
		Name      string   `json:"name"`
		StartDate string   `json:"start_date"`
		EndDate   string   `json:"end_date"`
		Times     []string `json:"times"`
	}
	r.json(t, &items)
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	it := items[0]
	if it.PetID != fmt.Sprint(petA) || it.PetName != "იოში" || it.Name != "მიმდინარე" || it.StartDate != start ||
		it.EndDate != today.AddDate(0, 0, 3).Format("2006-01-02") || fmt.Sprint(it.Times) != "[09:00 21:00]" {
		t.Errorf("item = %+v", it)
	}

	// Hidden pets don't remind.
	expect(t, call(t, owner, "DELETE", fmt.Sprintf("/api/owner/pets/%d", petA), nil), http.StatusOK)
	r = call(t, owner, "GET", "/api/owner/home-reminders", nil)
	r.json(t, &items)
	if len(items) != 0 {
		t.Errorf("hidden pet still reminds: %+v", items)
	}
}

func TestCalendarCarriesProcedure(t *testing.T) {
	reset(t)
	next := time.Now().AddDate(0, 1, 0).Format("2006-01-02")
	p := insertProc(t, models.Procedure{UUID: fmt.Sprint(petA), TP: 1, Date: "2026-01-01", Date2: next,
		TPName: "ვაქცინაცია", Vac: "კომპლექსური", VacN: "Nobivac", Ser: "A1", VetName: fmt.Sprint(vetA), SK: clinicA})

	r := call(t, owner, "GET", "/api/owner/calendar", nil)
	expect(t, r, http.StatusOK)
	var items []struct {
		ID        string `json:"id"`
		Date      string `json:"date"`
		Procedure *struct {
			ID          string `json:"id"`
			Preparat    string `json:"preparat"`
			Serial      string `json:"serial"`
			VetFullName string `json:"vetFullName"`
		} `json:"procedure"`
	}
	r.json(t, &items)
	if len(items) != 1 || items[0].ID != fmt.Sprint(p.ID) || items[0].Procedure == nil {
		t.Fatalf("items = %s", r.Body)
	}
	pr := items[0].Procedure
	if pr.ID != fmt.Sprint(p.ID) || pr.Preparat != "Nobivac" || pr.Serial != "A1" || pr.VetFullName != "ვეტი ა" {
		t.Errorf("procedure = %+v", pr)
	}

	expect(t, call(t, owner, "DELETE", fmt.Sprintf("/api/owner/pets/%d", petA), nil), http.StatusOK)
	r = call(t, owner, "GET", "/api/owner/calendar", nil)
	r.json(t, &items)
	if len(items) != 0 {
		t.Errorf("hidden pet on calendar: %s", r.Body)
	}
}

func TestOwnerMicrochipUpdatesPet(t *testing.T) {
	reset(t)
	path := fmt.Sprintf("/api/owner/pets/%d/procedures", petA)
	expect(t, call(t, owner, "POST", path, map[string]interface{}{"tp": 115, "date": "2026-11-01", "coment": "12AB"}), http.StatusBadRequest)
	r := call(t, owner, "POST", path, map[string]interface{}{"tp": 115, "date": "2026-11-01", "coment": " 268000000012345 "})
	expect(t, r, http.StatusCreated)
	var pet models.Pet
	must(t, db.First(&pet, petA).Error)
	if pet.Chip != "268000000012345" || pet.ChipDate != "2026-11-01" {
		t.Errorf("pet chip = %q / %q", pet.Chip, pet.ChipDate)
	}
	var proc models.Procedure
	must(t, db.Where("uuid = ? AND tp::text = '115'", fmt.Sprint(petA)).First(&proc).Error)
	if proc.Coment != "268000000012345" {
		t.Errorf("stored coment = %q", proc.Coment)
	}
}

func TestOwnerFreeTextSpecies(t *testing.T) {
	reset(t)
	r := call(t, owner, "POST", "/api/owner/pets", map[string]interface{}{"name": "ფუმფულა", "pet": "  კურდღელი ", "sex": "female"})
	expect(t, r, http.StatusCreated)
	var item struct{ Species string }
	r.json(t, &item)
	if item.Species != "კურდღელი" {
		t.Errorf("species = %q", item.Species)
	}
	r = call(t, owner, "POST", "/api/owner/pets", map[string]interface{}{"name": "x", "pet": "other", "sex": "male"})
	r.json(t, &item)
	if item.Species != "სხვა" {
		t.Errorf("other = %q", item.Species)
	}
}

func TestOwnerFreeTrialOncePerOwner(t *testing.T) {
	reset(t)
	// Two fresh, never-paid pets of the same owner.
	must(t, db.Model(&models.Pet{}).Where("id IN ?", []uint{petA, petB}).Updates(map[string]interface{}{"status": 3, "birth2": ""}).Error)
	path := fmt.Sprintf("/api/owner/pets/%d", petA)
	pathB := fmt.Sprintf("/api/owner/pets/%d", petB)

	// A pet that was ever paid for gets no trial.
	must(t, db.Exec(`INSERT INTO payments_ipay (pet_id, price, status, provider, order_id)
		VALUES (?, '10', 'success', 'bog', 'trial-test-1')`, fmt.Sprint(petB)).Error)
	expect(t, call(t, owner, "POST", pathB+"/trial", nil), http.StatusConflict)
	must(t, db.Exec(`DELETE FROM payments_ipay WHERE order_id = 'trial-test-1'`).Error)

	var detail struct {
		TrialAvailable     bool   `json:"trialAvailable"`
		TrialMonths        int    `json:"trialMonths"`
		TrialDays          int    `json:"trialDays"`
		SubscriptionStatus string `json:"subscriptionStatus"`
	}
	r := call(t, owner, "GET", path, nil)
	expect(t, r, http.StatusOK)
	r.json(t, &detail)
	if !detail.TrialAvailable || detail.TrialMonths != 3 || detail.TrialDays < 89 || detail.TrialDays > 92 {
		t.Fatalf("before trial: %+v", detail)
	}

	r = call(t, owner, "POST", path+"/trial", nil)
	expect(t, r, http.StatusOK)
	var started struct {
		Expiry string `json:"expiry"`
	}
	r.json(t, &started)
	var birth2 string
	must(t, db.Raw("SELECT birth2 FROM pets WHERE id = ?", petA).Scan(&birth2).Error)
	if birth2 != started.Expiry {
		t.Fatalf("pet expiry %q, trial said %q", birth2, started.Expiry)
	}
	if end, err := time.Parse("2006-01-02", started.Expiry); err != nil || end.Before(time.Now().AddDate(0, 3, -4)) {
		t.Fatalf("trial ends %q, want ~3 months from now", started.Expiry)
	}
	r = call(t, owner, "GET", path, nil)
	r.json(t, &detail)
	if detail.TrialAvailable || detail.SubscriptionStatus != "active" {
		t.Fatalf("after trial: %+v", detail)
	}
	// Second trial refused, even after it runs out.
	must(t, db.Model(&models.Pet{}).Where("id = ?", petA).Update("birth2", "2020-01-01").Error)
	r = call(t, owner, "POST", path+"/trial", nil)
	expect(t, r, http.StatusConflict)

	// The owner's other pet gets no trial either: one per owner.
	r = call(t, owner, "GET", pathB, nil)
	r.json(t, &detail)
	if detail.TrialAvailable {
		t.Fatalf("second pet offered a trial: %+v", detail)
	}
	expect(t, call(t, owner, "POST", pathB+"/trial", nil), http.StatusConflict)

	// Another owner can't touch this pet, but gets their own trial.
	addOwner2(t)
	expect(t, call(t, owner2, "POST", path+"/trial", nil), http.StatusNotFound)
	const petO2 uint = 90009
	must(t, db.Create(&models.Pet{ID: petO2, UUID: owner2ID, Name: "ბობი", Pet: "ძაღლი", Vet: clinicA, Status: 3}).Error)
	expect(t, call(t, owner2, "POST", fmt.Sprintf("/api/owner/pets/%d/trial", petO2), nil), http.StatusOK)
}
