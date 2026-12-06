package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"vetapp-backend/internal/models"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Free trial: three months of the digital passport, once per owner, on
// one pet of their choice. That pet must never have been paid for or had
// a trial, and must not be active right now.

// trialMonths is the length of the free trial, in calendar months.
const trialMonths = 3

// trialExpiry is the last day of a trial started at now: the same day
// trialMonths later, or that month's last day when it is shorter
// (30 Nov → 28/29 Feb, not 2 Mar).
func trialExpiry(now time.Time) time.Time {
	now = now.In(georgia)
	y, m, d := now.Date()
	target := m + trialMonths
	last := time.Date(y, target+1, 0, 0, 0, 0, 0, georgia).Day()
	if d > last {
		d = last
	}
	return time.Date(y, target, d, 0, 0, 0, 0, georgia)
}

// trialDays is how many days a trial started now would last; older app
// builds show it as "N days free".
func trialDays(now time.Time) int {
	now = now.In(georgia)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, georgia)
	return int(trialExpiry(now).Sub(today).Hours()/24 + 0.5)
}

const codeTrialUnavailable = "trial_unavailable"

// StartTrialResponse confirms a started trial.
type StartTrialResponse struct {
	Message string `json:"message" validate:"required"`
	// Expiry is the last day of the trial, YYYY-MM-DD.
	Expiry string `json:"expiry" validate:"required"`
}

var errTrialUnavailable = errors.New("trial unavailable")

// trialAvailable reports whether the owner may start the free trial on
// this pet: the owner hasn't used theirs on any pet, the pet never had a
// trial or a successful payment, and it isn't active now.
func trialAvailable(db *gorm.DB, pet models.Pet, personalID string) bool {
	if subscriptionStatus(pet) == "active" {
		return false
	}
	petID := strconv.Itoa(int(pet.ID))
	var n int64
	db.Raw(`SELECT
		(SELECT COUNT(*) FROM pet_trials WHERE pet_id = ? OR TRIM(owner_personal_id) = ?) +
		(SELECT COUNT(*) FROM payments_ipay WHERE TRIM(pet_id::text) = ? AND status = 'success')`,
		pet.ID, strings.TrimSpace(personalID), petID).Scan(&n)
	return n == 0
}

// StartTrial activates a pet's free trial.
// @Summary Start the pet's free trial
// @Tags owner
// @Produce json
// @Security BearerAuth
// @Param id path int true "Pet ID"
// @Success 200 {object} StartTrialResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /owner/pets/{id}/trial [post]
func (h *OwnerPortalHandler) StartTrial(w http.ResponseWriter, r *http.Request) {
	personalID := ownerPersonalID(r)
	pet, err := h.verifyPetOwnership(chi.URLParam(r, "id"), personalID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "pet not found"})
		return
	}

	expiry := trialExpiry(time.Now()).Format("2006-01-02")
	err = h.db.Transaction(func(tx *gorm.DB) error {
		// Lock the owner and the pet so two taps (or two pets at once)
		// can't both pass the check.
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('pet-trial|' || ?))`,
			strings.TrimSpace(personalID)).Error; err != nil {
			return err
		}
		var locked models.Pet
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, pet.ID).Error; err != nil {
			return err
		}
		if !trialAvailable(tx, locked, personalID) {
			return errTrialUnavailable
		}
		res := tx.Exec(`INSERT INTO pet_trials (pet_id, owner_personal_id, expires_on)
			VALUES (?, ?, ?) ON CONFLICT (pet_id) DO NOTHING`, locked.ID, personalID, expiry)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errTrialUnavailable
		}
		return tx.Model(&models.Pet{}).Where("id = ?", locked.ID).
			Updates(map[string]interface{}{"status": 1, "birth2": expiry}).Error
	})
	if errors.Is(err, errTrialUnavailable) {
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: "free trial already used", Code: codeTrialUnavailable})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to start trial"})
		return
	}
	writeJSON(w, http.StatusOK, StartTrialResponse{Message: "trial started", Expiry: expiry})
}
