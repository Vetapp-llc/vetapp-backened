package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"unicode/utf8"

	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The owner card: details derived from the pets rows plus the calling
// clinic's own address, discount and notes (migration 035).

const (
	codeOwnerHasAccount  = "owner_has_account"
	codeNotClinicPatient = "not_clinic_patient"
	maxOwnerAddress      = 300
	maxOwnerName         = 120
	// Georgian personal IDs have 11 digits; legacy rows stored some as a
	// number, which dropped the leading zero.
	personalIDDigits = 11
)

// OwnerSummary is the caller's clinic's history with the owner (every
// clinic's for a platform admin). Visits and debt follow the owner
// recorded on each procedure, so they stay with the owner when a pet is
// transferred. Paid is money actually taken: payment rows on the days
// the owner's pets were treated, and fiscal receipts net of refunds.
type OwnerSummary struct {
	FirstVisit *string `json:"firstVisit"`
	LastVisit  *string `json:"lastVisit"`
	Procedures int     `json:"procedures"`
	Paid       string  `json:"paid"`
	Debt       string  `json:"debt"`
	// Currency of the amounts: "RUB" at a clinic with a fiscal register,
	// otherwise "GEL".
	Currency string `json:"currency"`
}

// UpdateOwnerRequest changes an owner card. Name, phone and email are
// written to every pets row of the owner and only while the owner has no
// app account; the rest is the caller's clinic's own.
type UpdateOwnerRequest struct {
	AdditionalPhones *[]string `json:"additionalPhones"`
	Name             *string   `json:"name"`
	Phone            *string   `json:"phone"`
	Email            *string   `json:"email"`
	Address          *string   `json:"address"`
	Discount         *int      `json:"discount"`
	Notes            *string   `json:"notes"`
}

func allDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}

// personalIDForms lists every spelling one personal ID is stored under.
// Only an all-digit ID has others: legacy rows dropped its leading zeros,
// so "01024065601" and "1024065601" are one person. Letters make a
// passport or foreign document number, where "0A12345" and "A12345" are
// different people. Empty means no owner (account deletion blanks it).
func personalIDForms(id string) []string {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	core := strings.TrimLeft(id, "0")
	if !allDigits(id) || core == "" {
		return []string{id}
	}
	forms := []string{core}
	for f := core; len(f) < personalIDDigits; {
		f = "0" + f
		forms = append(forms, f)
	}
	if len(id) > personalIDDigits && id != core {
		forms = append(forms, id)
	}
	return forms
}

// ownerKey is the one spelling clinic_owner_profiles is keyed by.
func ownerKey(id string) string {
	forms := personalIDForms(id)
	if len(forms) == 0 {
		return ""
	}
	return forms[0]
}

// ownerPets returns the owner's pets in every clinic, newest first.
// Exact personal-ID lookup, as vet/search2.php did: a pet registered
// elsewhere must be found when it walks in, and an exact match cannot
// enumerate other clinics' owners. TRIM matches the expression index
// and legacy IDs with stray spaces.
func ownerPets(db *gorm.DB, personalID string) []models.Pet {
	forms := personalIDForms(personalID)
	if len(forms) == 0 {
		return nil
	}
	var pets []models.Pet
	db.Where("TRIM(uuid) IN ?", forms).Order("id DESC").Limit(200).Find(&pets)
	return pets
}

func ownerHasAccount(db *gorm.DB, personalID string) bool {
	var ok bool
	db.Raw(`SELECT EXISTS (SELECT 1 FROM memberlogin_members WHERE group_id = ? AND TRIM(last_name) IN ?)`,
		models.RoleOwner, personalIDForms(personalID)).Scan(&ok)
	return ok
}

// isClinicPatient: one of the owner's pets is registered at or was
// treated by this clinic. Reading a card by exact ID is open to every
// clinic; changing it is not.
func isClinicPatient(db *gorm.DB, zip, personalID string) bool {
	forms := personalIDForms(personalID)
	if zip == "" || len(forms) == 0 {
		return false
	}
	var ok bool
	db.Raw(`SELECT EXISTS (SELECT 1 FROM pets WHERE TRIM(uuid) IN ? AND `+clinicPatientsSQL+`)`,
		forms, zip, zip).Scan(&ok)
	return ok
}

// ownerContacts derives the owner's details the way List does (MAX).
func ownerContacts(pets []models.Pet) (name, phone, email string) {
	for _, p := range pets {
		name = max(name, p.FirstName)
		phone = max(phone, p.Phone)
		email = max(email, p.Email)
	}
	return name, phone, email
}

type clinicOwnerProfile struct {
	AdditionalPhones []string `gorm:"serializer:json"`
	Address          string
	Discount         int `gorm:"column:discount_pct"`
	Notes            string
}

func loadClinicOwnerProfile(db *gorm.DB, zip, personalID string) clinicOwnerProfile {
	var p clinicOwnerProfile
	if zip != "" {
		db.Raw(`SELECT address, discount_pct, notes, additional_phones FROM vetapp_private.clinic_owner_profiles
			WHERE zip = ? AND personal_id = ?`, zip, ownerKey(personalID)).Scan(&p)
	}
	return p
}

func (h *OwnerHandler) ownerCard(r *http.Request, personalID string, pets []models.Pet) OwnerWithPets {
	items := make([]PetListItem, len(pets))
	for i, p := range pets {
		items[i] = petToListItem(p)
	}
	name, phone, email := ownerContacts(pets)
	card := OwnerWithPets{
		OwnerItem: OwnerItem{
			PersonalID: personalID,
			Name:       name,
			Phone:      phone,
			Email:      email,
			PetCount:   len(pets),
		},
		Pets:       items,
		HasAccount: ownerHasAccount(h.db, personalID),
	}
	zip := middleware.GetClaims(r).Zip
	p := loadClinicOwnerProfile(h.db, zip, personalID)
	card.AdditionalPhones = []string{}
	// The global primary may have changed at another clinic.
	primary := normalizePhone(phone)
	for _, n := range p.AdditionalPhones {
		if n != primary {
			card.AdditionalPhones = append(card.AdditionalPhones, n)
		}
	}
	card.Address, card.Discount, card.Notes = p.Address, p.Discount, p.Notes
	if isAdmin(r) || zip != "" {
		card.Summary = ownerSummary(h.db, personalID, zip, isAdmin(r))
	}
	return card
}

// priceSQL sums only well-formed prices, like the stats handlers.
const priceSQL = `CASE WHEN price ~ '^[0-9]+(\.[0-9]+){0,1}$' THEN price::numeric END`

func ownerSummary(db *gorm.DB, personalID, zip string, all bool) *OwnerSummary {
	forms := personalIDForms(personalID)
	// Procedures of this owner, at this clinic unless the caller sees all.
	scope, args := `TRIM(v.owner) IN ?`, []interface{}{forms}
	if !all {
		scope += ` AND v.sk = ?`
		args = append(args, zip)
	}
	var row struct {
		FirstVisit *string `gorm:"column:first_visit"`
		LastVisit  *string `gorm:"column:last_visit"`
		Procedures int
		Debt       string
		Paid       string
		FiscalPaid string `gorm:"column:fiscal_paid"`
	}
	q := `SELECT
			(SELECT MIN(NULLIF(v.date, '')) FROM vaccination v WHERE ` + scope + `) AS first_visit,
			(SELECT MAX(NULLIF(v.date, '')) FROM vaccination v WHERE ` + scope + `) AS last_visit,
			(SELECT COUNT(*)::int FROM vaccination v WHERE ` + scope + `) AS procedures,
			(SELECT COALESCE(SUM(CASE WHEN v.phone = '0' THEN ` + strings.ReplaceAll(priceSQL, "price", "v.price") + ` END), 0)::text
				FROM vaccination v WHERE ` + scope + `) AS debt,
			(SELECT COALESCE(SUM(CASE WHEN p.sum ~ '^[0-9]+(\.[0-9]+){0,1}$' THEN p.sum::numeric END), 0)::text
				FROM paymethod p WHERE (p.uuid, p.date, p.zip) IN
					(SELECT DISTINCT v.uuid, v.date, v.sk FROM vaccination v WHERE ` + scope + `)) AS paid,
			(SELECT (COALESCE(SUM(CASE WHEN s.refund_of IS NULL THEN s.cash + s.card ELSE -(s.cash + s.card) END), 0) / 100.0)::numeric(14,2)::text
				FROM vetapp_private.fiscal_sales s
				WHERE s.state = 'issued' AND EXISTS (SELECT 1 FROM vaccination v
					WHERE v.id IN (SELECT jsonb_array_elements_text(s.procedure_ids)::bigint) AND ` + scope + `)) AS fiscal_paid`
	// The scope appears six times in the query.
	qargs := make([]interface{}, 0, len(args)*6)
	for i := 0; i < 6; i++ {
		qargs = append(qargs, args...)
	}
	db.Raw(q, qargs...).Scan(&row)

	var paid string
	db.Raw(`SELECT (?::numeric + ?::numeric)::text`, nz(row.Paid), nz(row.FiscalPaid)).Scan(&paid)
	currency := "GEL"
	if !all {
		var fiscal bool
		db.Raw(`SELECT EXISTS (SELECT 1 FROM vetapp_private.registers WHERE zip = ?)`, zip).Scan(&fiscal)
		if fiscal {
			currency = "RUB"
		}
	}
	return &OwnerSummary{
		FirstVisit: row.FirstVisit,
		LastVisit:  row.LastVisit,
		Procedures: row.Procedures,
		Paid:       trimMoney(nz(paid)),
		Debt:       trimMoney(nz(row.Debt)),
		Currency:   currency,
	}
}

func nz(s string) string {
	if s == "" {
		return "0"
	}
	return s
}

var errOwnerHasAccount = errors.New("owner has an app account")

// Update edits an owner card.
//
// @Summary Update owner card
// @Tags owners
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param personalId path string true "Owner personal ID"
// @Param body body UpdateOwnerRequest true "Fields to change"
// @Success 200 {object} OwnerWithPets
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /owners/{personalId} [put]
func (h *OwnerHandler) Update(w http.ResponseWriter, r *http.Request) {
	log := middleware.RequestLogger(r)
	claims := middleware.GetClaims(r)
	personalID := strings.TrimSpace(chi.URLParam(r, "personalId"))
	forms := personalIDForms(personalID)

	if len(forms) == 0 || len(ownerPets(h.db, personalID)) == 0 {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "owner not found"})
		return
	}
	if !isAdmin(r) && !isClinicPatient(h.db, claims.Zip, personalID) {
		writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "only a clinic that treats this owner's pets can change the card", Code: codeNotClinicPatient})
		return
	}

	var req UpdateOwnerRequest
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}

	// Validate the input on its own first; merging with stored values
	// happens under the locks below.
	profileChanged := req.AdditionalPhones != nil || req.Address != nil || req.Discount != nil || req.Notes != nil
	var reqName, reqPhone, reqEmail, reqAddress, reqNotes string
	err := func() error {
		if profileChanged && claims.Zip == "" {
			return badRequest("profile fields belong to a clinic account")
		}
		if req.Address != nil {
			reqAddress = strings.TrimSpace(*req.Address)
			if strings.ContainsRune(reqAddress, 0) || utf8.RuneCountInString(reqAddress) > maxOwnerAddress {
				return badRequest("address is too long or contains an invalid character")
			}
		}
		if req.Discount != nil && (*req.Discount < 0 || *req.Discount > 100) {
			return badRequest("discount must be between 0 and 100")
		}
		if req.Notes != nil {
			var err error
			if reqNotes, err = cleanNotes(*req.Notes); err != nil {
				return badRequest(err.Error())
			}
		}
		if req.Name != nil {
			reqName = strings.Join(strings.Fields(*req.Name), " ")
			if reqName == "" || strings.ContainsRune(reqName, 0) || utf8.RuneCountInString(reqName) > maxOwnerName {
				return badRequest("name is required (120 characters at most)")
			}
		}
		// pets.phone decides who may claim the personal ID in the app
		// (phoneOnRecordFor): a phone can be replaced, never removed.
		if req.Phone != nil {
			if reqPhone = normalizePhone(*req.Phone); reqPhone == "" {
				return badRequest("phone number is not valid")
			}
		}
		if req.Email != nil {
			reqEmail = strings.TrimSpace(*req.Email)
			if reqEmail != "" {
				addr, err := mail.ParseAddress(reqEmail)
				if err != nil || addr.Address != reqEmail || addr.Name != "" {
					return badRequest("email is not valid")
				}
			}
		}
		return nil
	}()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}

	invalidPhones := errors.New("invalid or duplicate phone numbers")
	var changed []string
	err = h.db.Transaction(func(tx *gorm.DB) error {
		if req.Name != nil || req.Phone != nil || req.Email != nil || req.AdditionalPhones != nil {
			// Same lock as sign-up, on every spelling of the ID, so an
			// owner cannot register between the account check and the
			// write. Forms are in a fixed order, so lockers cannot deadlock.
			for _, form := range forms {
				if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('register|' || ?))`, form).Error; err != nil {
					return err
				}
			}
			var pets []models.Pet
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("TRIM(uuid) IN ?", forms).Find(&pets).Error; err != nil {
				return err
			}
			if req.AdditionalPhones != nil && len(*req.AdditionalPhones) > 0 {
				_, primary, _ := ownerContacts(pets)
				primary = normalizePhone(primary)
				if req.Phone != nil {
					primary = reqPhone
				}
				if primary == "" {
					return invalidPhones
				}
				seen := map[string]bool{primary: true}
				for i, raw := range *req.AdditionalPhones {
					n := normalizePhone(raw)
					if n == "" || seen[n] || strings.Trim(raw, " +0123456789()-") != "" {
						return invalidPhones
					}
					seen[n] = true
					(*req.AdditionalPhones)[i] = n
				}
			}
			// A field counts as changed when any row differs, so saving
			// the shown value also brings stray rows in line.
			updates := map[string]interface{}{}
			for _, p := range pets {
				if req.Name != nil && strings.TrimSpace(p.FirstName) != reqName {
					updates["first_name"] = reqName
				}
				if req.Phone != nil && strings.TrimSpace(p.Phone) != reqPhone {
					updates["phone"] = reqPhone
				}
				if req.Email != nil && strings.TrimSpace(p.Email) != reqEmail {
					updates["email"] = reqEmail
				}
			}
			if len(updates) > 0 {
				if ownerHasAccount(tx, personalID) {
					return errOwnerHasAccount
				}
				if err := tx.Model(&models.Pet{}).Where("TRIM(uuid) IN ?", forms).Updates(updates).Error; err != nil {
					return err
				}
				for _, k := range []string{"first_name", "phone", "email"} {
					if _, ok := updates[k]; ok {
						changed = append(changed, k)
					}
				}
			}
		}
		if profileChanged {
			key := ownerKey(personalID)
			if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('owner-profile|' || ? || '|' || ?))`, claims.Zip, key).Error; err != nil {
				return err
			}
			p := loadClinicOwnerProfile(tx, claims.Zip, personalID)
			if req.Address != nil {
				p.Address = reqAddress
			}
			if req.Discount != nil {
				p.Discount = *req.Discount
			}
			if req.Notes != nil {
				p.Notes = reqNotes
			}
			if req.AdditionalPhones != nil {
				p.AdditionalPhones = *req.AdditionalPhones
			}
			phones, err := json.Marshal(append([]string{}, p.AdditionalPhones...))
			if err != nil {
				return err
			}
			if err := tx.Exec(`INSERT INTO vetapp_private.clinic_owner_profiles
					(zip, personal_id, address, discount_pct, notes, additional_phones, updated_by, updated_at)
				VALUES (?, ?, ?, ?, ?, ?::jsonb, ?, now())
				ON CONFLICT (zip, personal_id) DO UPDATE SET address = EXCLUDED.address,
					discount_pct = EXCLUDED.discount_pct, notes = EXCLUDED.notes, additional_phones = EXCLUDED.additional_phones,
					updated_by = EXCLUDED.updated_by, updated_at = now()`,
				claims.Zip, key, p.Address, p.Discount, p.Notes, string(phones), claims.UserID).Error; err != nil {
				return err
			}
		}
		return nil
	})
	switch {
	case errors.Is(err, invalidPhones):
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error(), Code: "invalid_phones"})
		return
	case errors.Is(err, errOwnerHasAccount):
		writeJSON(w, http.StatusConflict, ErrorResponse{
			Error: "this owner uses the VetApp app; only they can change their name and contacts",
			Code:  codeOwnerHasAccount,
		})
		return
	case err != nil:
		log.Error("owner_update_failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to update owner"})
		return
	}

	// Which fields changed, never their values (personal data).
	log.Info("owner_updated", "contacts", strings.Join(changed, ","), "profile", profileChanged)
	writeJSON(w, http.StatusOK, h.ownerCard(r, personalID, ownerPets(h.db, personalID)))
}
