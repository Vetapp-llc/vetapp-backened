package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"vetapp-backend/internal/models"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Free trial: one month of the digital passport, once per pet, for a
// pet that has never been paid for and isn't active right now.

// trialDays is the length of the free trial.
const trialDays = 30

const codeTrialUnavailable = "trial_unavailable"

// StartTrialResponse confirms a started trial.
type StartTrialResponse struct {
	Message string `json:"message" validate:"required"`
	// Expiry is the last day of the trial, YYYY-MM-DD.
	Expiry string `json:"expiry" validate:"required"`
}

var errTrialUnavailable = errors.New("trial unavailable")

// trialAvailable reports whether the pet may still start its free month:
// no trial used yet, no successful payment ever, not active now.
func trialAvailable(db *gorm.DB, pet models.Pet) bool {
	if subscriptionStatus(pet) == "active" {
		return false
	}
	petID := strconv.Itoa(int(pet.ID))
	var n int64
	db.Raw(`SELECT
		(SELECT COUNT(*) FROM pet_trials WHERE pet_id = ?) +
		(SELECT COUNT(*) FROM payments_ipay WHERE TRIM(pet_id::text) = ? AND status = 'success')`,
		pet.ID, petID).Scan(&n)
	return n == 0
}

// StartTrial activates a pet's free month.
// @Summary Start the pet's free trial month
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

	expiry := time.Now().In(georgia).AddDate(0, 0, trialDays).Format("2006-01-02")
	err = h.db.Transaction(func(tx *gorm.DB) error {
		// Lock the pet so two taps can't both pass the check.
		var locked models.Pet
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, pet.ID).Error; err != nil {
			return err
		}
		if !trialAvailable(tx, locked) {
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
