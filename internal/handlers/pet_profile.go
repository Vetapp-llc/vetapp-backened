package handlers

import (
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
)

// Card fields kept outside the legacy pets table (migration 035): weight
// and death per pet, notes per clinic and pet.

const maxCardNotes = 2000

var weightPattern = regexp.MustCompile(`^[0-9]{1,3}([.,][0-9]{1,2})?$`)

// parseWeight turns "4,5" or "4.50" into "4.5". "" clears the weight.
func parseWeight(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if !weightPattern.MatchString(s) {
		return "", errors.New("weight must be a number of kilograms, e.g. 4.5")
	}
	s = strings.Replace(s, ",", ".", 1)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	s = strings.TrimLeft(s, "0")
	if s == "" || s[0] == '.' {
		s = "0" + s
	}
	if s == "0" {
		return "", errors.New("weight must be more than 0")
	}
	return s, nil
}

// badRequestError carries a validation failure out of a transaction.
type badRequestError struct{ msg string }

func (e badRequestError) Error() string { return e.msg }

func badRequest(msg string) error { return badRequestError{msg} }

// cleanNotes trims a card note and enforces its length. Postgres text
// cannot hold NUL, so it is refused here rather than failing the write.
func cleanNotes(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if strings.ContainsRune(s, 0) {
		return "", errors.New("notes contain an invalid character")
	}
	if utf8.RuneCountInString(s) > maxCardNotes {
		return "", errors.New("notes are too long (2000 characters at most)")
	}
	return s, nil
}

// validDeathDate accepts "" or a YYYY-MM-DD date that is not in the
// future (Tbilisi time, a day of slack for clocks).
func validDeathDate(s string) bool {
	if s == "" {
		return true
	}
	if !isISODate(s) {
		return false
	}
	return s <= time.Now().In(georgia).AddDate(0, 0, 1).Format("2006-01-02")
}

type petProfile struct {
	Weight string // "" = not recorded
	Died   bool
	DiedOn string // "" = unknown or alive
}

func loadPetProfile(db *gorm.DB, petID uint) petProfile {
	var row struct {
		Weight string
		Died   bool
		DiedOn string `gorm:"column:died_on"`
	}
	db.Raw(`SELECT COALESCE(weight_kg::text, '') AS weight, died, COALESCE(died_on::text, '') AS died_on
		FROM vetapp_private.pet_profiles WHERE pet_id = ?`, petID).Scan(&row)
	w := row.Weight
	if w != "" {
		w, _ = parseWeight(w)
	}
	return petProfile{Weight: w, Died: row.Died, DiedOn: row.DiedOn}
}

func savePetProfile(tx *gorm.DB, petID uint, p petProfile, userID uint) error {
	var weight, diedOn interface{}
	if p.Weight != "" {
		weight = p.Weight
	}
	if p.Died && p.DiedOn != "" {
		diedOn = p.DiedOn
	}
	return tx.Exec(`INSERT INTO vetapp_private.pet_profiles (pet_id, weight_kg, died, died_on, updated_by, updated_at)
		VALUES (?, ?::numeric, ?, ?::date, ?, now())
		ON CONFLICT (pet_id) DO UPDATE SET weight_kg = EXCLUDED.weight_kg, died = EXCLUDED.died,
			died_on = EXCLUDED.died_on, updated_by = EXCLUDED.updated_by, updated_at = now()`,
		petID, weight, p.Died, diedOn, userID).Error
}

func loadClinicPetNotes(db *gorm.DB, zip string, petID uint) string {
	if zip == "" {
		return ""
	}
	var notes string
	db.Raw(`SELECT notes FROM vetapp_private.clinic_pet_notes WHERE zip = ? AND pet_id = ?`, zip, petID).Scan(&notes)
	return notes
}

func saveClinicPetNotes(tx *gorm.DB, zip string, petID uint, notes string, userID uint) error {
	if notes == "" {
		return tx.Exec(`DELETE FROM vetapp_private.clinic_pet_notes WHERE zip = ? AND pet_id = ?`, zip, petID).Error
	}
	return tx.Exec(`INSERT INTO vetapp_private.clinic_pet_notes (zip, pet_id, notes, updated_by, updated_at)
		VALUES (?, ?, ?, ?, now())
		ON CONFLICT (zip, pet_id) DO UPDATE SET notes = EXCLUDED.notes, updated_by = EXCLUDED.updated_by, updated_at = now()`,
		zip, petID, notes, userID).Error
}
