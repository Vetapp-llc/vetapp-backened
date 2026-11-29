package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
)

const (
	codeRecipientNotFound = "recipient_not_found"
	codeTransferToSelf    = "transfer_to_self"
)

// notHiddenForOwner excludes pets the owner removed from the app. Takes
// the owner's personal ID; use in a query on the `pets` table.
const notHiddenForOwner = `NOT EXISTS (SELECT 1 FROM owner_hidden_pets ohp
	WHERE ohp.pet_id = pets.id AND ohp.owner_personal_id = ?)`

// recipientLookupLimiter caps personal-ID lookups per owner, so the
// transfer screen can't be used to walk personal IDs for names.
var recipientLookupLimiter = middleware.NewRateLimiter(30, time.Hour)

// TransferRecipientResponse names the owner a pet would be handed to.
type TransferRecipientResponse struct {
	PersonalID string `json:"personal_id" validate:"required"`
	Name       string `json:"name" validate:"required"`
}

// TransferPetRequest is the body of a pet transfer.
type TransferPetRequest struct {
	PersonalID string `json:"personal_id" validate:"required"`
}

// TransferPetResponse confirms a pending transfer request.
type TransferPetResponse struct {
	Message       string `json:"message" validate:"required"`
	RecipientName string `json:"recipient_name" validate:"required"`
	RequestID     uint   `json:"request_id"`
}

// HomeReminderItem is one home procedure the app should remind about.
type HomeReminderItem struct {
	ID        uint     `json:"id" validate:"required"`
	PetID     string   `json:"pet_id" validate:"required"`
	PetName   string   `json:"pet_name" validate:"required"`
	Name      string   `json:"name" validate:"required"`
	StartDate string   `json:"start_date" validate:"required"`
	EndDate   string   `json:"end_date" validate:"required"`
	Times     []string `json:"times" validate:"required"`
}

// HidePet removes a pet from the owner's app. The pets row and its
// history stay in the database (clinics still see them); the pet only
// disappears from this owner's lists, calendar and reminders.
// @Summary Owner removes a pet from the app (record is kept)
// @Tags owner
// @Produce json
// @Security BearerAuth
// @Param id path int true "Pet ID"
// @Success 200 {object} MessageResponse
// @Failure 404 {object} ErrorResponse
// @Router /owner/pets/{id} [delete]
func (h *OwnerPortalHandler) HidePet(w http.ResponseWriter, r *http.Request) {
	personalID := ownerPersonalID(r)
	pet, err := h.verifyPetOwnership(chi.URLParam(r, "id"), personalID)
	if err != nil || personalID == "" {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "pet not found"})
		return
	}
	err = h.db.Transaction(func(tx *gorm.DB) error {
		if err := lockOwnedPet(tx, pet.ID, personalID); err != nil {
			return err
		}
		return tx.Exec(`INSERT INTO owner_hidden_pets (pet_id, owner_personal_id) VALUES (?, ?)
			ON CONFLICT (pet_id, owner_personal_id) DO NOTHING`, pet.ID, personalID).Error
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "pet not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to remove pet"})
		return
	}
	middleware.RequestLogger(r).Info("owner_pet_hidden", "pet_id", pet.ID)
	writeJSON(w, http.StatusOK, MessageResponse{Message: "pet removed"})
}

// findTransferRecipient applies the transfer rules to a personal ID and
// writes the error response itself when they fail.
func (h *OwnerPortalHandler) findTransferRecipient(w http.ResponseWriter, r *http.Request, callerID, raw string) (models.User, bool) {
	var u models.User
	target := strings.TrimSpace(raw)
	if target == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "personal_id is required"})
		return u, false
	}
	if target == callerID {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "cannot transfer to yourself", Code: codeTransferToSelf})
		return u, false
	}
	err := h.db.WithContext(r.Context()).Select("id", "first_name", "last_name").
		Where("TRIM(last_name) = ? AND group_id = ? AND status = ?", target, models.RoleOwner, "T").
		Order("last_login DESC NULLS LAST, id DESC").Take(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "recipient not found", Code: codeRecipientNotFound})
		return u, false
	}
	if err != nil {
		middleware.RequestLogger(r).Error("transfer_recipient_lookup_failed")
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "could not look up transfer recipient"})
		return u, false
	}
	return u, true
}

// allowRecipientLookup applies the per-owner lookup rate limit.
func allowRecipientLookup(w http.ResponseWriter, r *http.Request) bool {
	key := ownerPersonalID(r)
	if claims := middleware.GetClaims(r); claims != nil {
		key = strconv.Itoa(int(claims.UserID))
	}
	if recipientLookupLimiter.Allow(key) {
		return true
	}
	wait := int(recipientLookupLimiter.RetryAfter(key).Seconds()) + 1
	writeJSON(w, http.StatusTooManyRequests, ErrorResponse{Error: "too many lookups", Code: codeRateLimited, RetryAfter: wait})
	return false
}

// TransferRecipient looks up the registered owner a pet would be handed
// to, so the app can show their name before the transfer is confirmed.
// @Summary Look up a pet transfer recipient by personal ID
// @Tags owner
// @Produce json
// @Security BearerAuth
// @Param personal_id query string true "Recipient personal ID"
// @Success 200 {object} TransferRecipientResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 429 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /owner/transfer-recipient [get]
func (h *OwnerPortalHandler) TransferRecipient(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	callerID := ownerPersonalID(r)
	if callerID == "" {
		writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "unauthorized"})
		return
	}
	if !allowRecipientLookup(w, r) {
		return
	}
	u, ok := h.findTransferRecipient(w, r, callerID, r.URL.Query().Get("personal_id"))
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, TransferRecipientResponse{
		PersonalID: strings.TrimSpace(u.LastName),
		Name:       strings.TrimSpace(u.FirstName),
	})
}

// TransferPet records a request. Only the recipient can accept it.
// @Summary Request transfer of a pet to another owner
// @Tags owner
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path int true "Pet ID"
// @Param body body TransferPetRequest true "Recipient"
// @Success 202 {object} TransferPetResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 429 {object} ErrorResponse
// @Router /owner/pets/{id}/transfer [post]
func (h *OwnerPortalHandler) TransferPet(w http.ResponseWriter, r *http.Request) {
	callerID := ownerPersonalID(r)
	pet, err := h.verifyPetOwnership(chi.URLParam(r, "id"), callerID)
	if err != nil || callerID == "" {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "pet not found"})
		return
	}
	var req TransferPetRequest
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	if !allowRecipientLookup(w, r) {
		return
	}
	recipient, ok := h.findTransferRecipient(w, r, callerID, req.PersonalID)
	if !ok {
		return
	}

	request := petTransferRequest{
		PetID: pet.ID, SenderUserID: middleware.GetClaims(r).UserID, RecipientUserID: recipient.ID,
		FromPersonalID: callerID, ToPersonalID: strings.TrimSpace(recipient.LastName),
	}
	created := false
	err = h.db.Transaction(func(tx *gorm.DB) error {
		if err := lockOwnedPet(tx, request.PetID, callerID); err != nil {
			return err
		}
		var pending petTransferRequest
		err := tx.Where("pet_id = ? AND status = 'pending'", request.PetID).Take(&pending).Error
		if err == nil {
			if pending.SenderUserID != request.SenderUserID || pending.RecipientUserID != request.RecipientUserID {
				return errTransferPending
			}
			request = pending
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		request.Status = "pending"
		created = true
		return tx.Create(&request).Error
	})
	if err != nil {
		writeTransferError(w, err)
		return
	}
	if created {
		h.notifyTransferRecipient(r, recipient.ID)
	}
	writeJSON(w, http.StatusAccepted, TransferPetResponse{
		Message: "pending", RecipientName: strings.TrimSpace(recipient.FirstName), RequestID: request.ID,
	})
}

// HomeReminders lists the home procedures that are running or still to
// come for all of the owner's pets, with the times of day they're due,
// so the app can schedule local reminders.
// @Summary Home procedure reminders across the owner's pets
// @Tags owner
// @Produce json
// @Security BearerAuth
// @Success 200 {array} HomeReminderItem
// @Failure 401 {object} ErrorResponse
// @Router /owner/home-reminders [get]
func (h *OwnerPortalHandler) HomeReminders(w http.ResponseWriter, r *http.Request) {
	personalID := ownerPersonalID(r)
	if personalID == "" {
		writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "unauthorized"})
		return
	}
	var pets []models.Pet
	h.db.Where("TRIM(uuid) = ?", personalID).Where(notHiddenForOwner, personalID).Find(&pets)
	items := []HomeReminderItem{}
	if len(pets) == 0 {
		writeJSON(w, http.StatusOK, items)
		return
	}
	petIDs := make([]string, len(pets))
	petNames := make(map[string]string, len(pets))
	for i, p := range pets {
		id := strconv.Itoa(int(p.ID))
		petIDs[i] = id
		petNames[id] = p.Name
	}

	var list []models.HomeProcedure
	h.db.Where("puuid IN ?", petIDs).Order("date ASC, id ASC").Find(&list)
	schedules := h.homeSchedules(list)
	today := todayGeorgia()
	for _, hp := range list {
		it := homeItem(hp, nil, today, schedules[hp.ID])
		if it.EndDate == "" || it.EndDate < today {
			continue
		}
		items = append(items, HomeReminderItem{
			ID:        hp.ID,
			PetID:     hp.PetID,
			PetName:   petNames[hp.PetID],
			Name:      hp.Name,
			StartDate: it.StartDate,
			EndDate:   it.EndDate,
			Times:     it.Times,
		})
	}
	writeJSON(w, http.StatusOK, items)
}
