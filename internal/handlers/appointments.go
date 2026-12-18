package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
)

// AppointmentHandler handles appointment endpoints — booking a procedure
// for a later day (vet/addoperationdate.php), the booked list
// (vet/operationdate.php), picking a time (vet/timeslot.php) and
// cancelling (vet/delate.php).
type AppointmentHandler struct {
	db *gorm.DB
}

// NewAppointmentHandler creates a new AppointmentHandler.
func NewAppointmentHandler(db *gorm.DB) *AppointmentHandler {
	return &AppointmentHandler{db: db}
}

// appointmentSlots is the PHP timeslot grid: every half hour, 08:00–21:00.
var appointmentSlots = func() []string {
	out := make([]string, 0, 27)
	for m := 8 * 60; m <= 21*60; m += 30 {
		out = append(out, fmt.Sprintf("%02d:%02d", m/60, m%60))
	}
	return out
}()

func isSlot(t string) bool {
	for _, s := range appointmentSlots {
		if s == t {
			return true
		}
	}
	return false
}

var errBranch = errors.New("choose a branch")
var errService = errors.New("service unavailable for this veterinarian or branch")
var errShift = errors.New("veterinarian unavailable during this shift")

func bookingBranch(s teamProfile, branch string) (string, error) {
	if len(s.Shifts) == 0 {
		return branch, nil
	}
	if branch == "" {
		for _, v := range s.Shifts {
			if branch != "" && branch != v.Branch {
				return "", errBranch
			}
			branch = v.Branch
		}
	}
	for _, v := range s.Shifts {
		if branch == v.Branch {
			return branch, nil
		}
	}
	return "", errShift
}

var errSlotTaken = errors.New("slot taken")

// --- Request/Response types ---

// CreateAppointmentRequest is the request body for booking an appointment.
type CreateAppointmentRequest struct {
	Branch  string `json:"branch"`
	UUID    string `json:"uuid"`                     // Pet ID; optional for a walk-in description
	Owner   string `json:"owner"`                    // Owner personal ID: proof of lookup for a pet of another clinic
	Date    string `json:"date" validate:"required"` // Appointment day (YYYY-MM-DD)
	Time    string `json:"time"`                     // Optional HH:MM slot
	VetName string `json:"vetname"`                  // Vet member ID; defaults to the caller
	PName   string `json:"pname"`                    // Free-text pet description when no pet id
	TPName  string `json:"tpname" validate:"required"`
	Price   string `json:"price"`
	Koment  string `json:"koment"`
}

// UpdateAppointmentRequest is a partial update; omitted fields keep their value.
type UpdateAppointmentRequest struct {
	Date    *string `json:"date"`
	Time    *string `json:"time"`
	VetName *string `json:"vetname"`
	TPName  *string `json:"tpname"`
	Price   *string `json:"price"`
	Koment  *string `json:"koment"`
}

// AssignSlotRequest is the request body for assigning a time slot.
type AssignSlotRequest struct {
	Time    string `json:"time" validate:"required"`
	VetName string `json:"vetname"`
}

// AppointmentResponse is the API response for an appointment.
type AppointmentResponse struct {
	Duration int    `json:"duration"`
	Branch   string `json:"branch"`
	ID       uint   `json:"id" validate:"required"`
	UUID     string `json:"uuid" validate:"required"`
	Date     string `json:"date" validate:"required"`
	BookedOn string `json:"booked_on" validate:"required"`
	Time     string `json:"time" validate:"required"`
	VetName  string `json:"vetname" validate:"required"`
	PName    string `json:"pname" validate:"required"`
	Owner    string `json:"owner" validate:"required"`
	OwnerN   string `json:"ownern" validate:"required"`
	TPName   string `json:"tpname" validate:"required"`
	Price    string `json:"price" validate:"required"`
	Koment   string `json:"koment" validate:"required"`
}

// TimeSlot represents an available time slot.
type TimeSlot struct {
	Time      string `json:"time" validate:"required"`
	Available bool   `json:"available" validate:"required"`
}

func appointmentToResponse(a models.Appointment) AppointmentResponse {
	return AppointmentResponse{
		Duration: max(30, a.Minutes), Branch: a.Branch, ID: a.ID, UUID: a.UUID, Date: a.Date, BookedOn: a.BookedOn, Time: a.Time,
		VetName: a.VetName, PName: a.PName, Owner: a.Owner, OwnerN: a.OwnerN,
		TPName: a.TPName, Price: a.Price, Koment: cleanText(a.Koment),
	}
}

// --- Handlers ---

// List returns the clinic's appointments for a range of appointment days.
func (h *AppointmentHandler) List(w http.ResponseWriter, r *http.Request) {
	clinic, ok := resolveClinic(w, r)
	if !ok {
		return
	}
	query := h.db.Model(&models.Appointment{}).Where("sk = ?", clinic)
	if branch := r.URL.Query().Get("branch"); branch != "" {
		query = query.Where("id NOT IN (SELECT appointment FROM vetapp_private.booking_branch WHERE zip=? AND branch<>?)", clinic, branch)
	}
	if dateFrom := r.URL.Query().Get("date_from"); dateFrom != "" {
		query = query.Where("date2 >= ?", dateFrom)
	}
	if dateTo := r.URL.Query().Get("date_to"); dateTo != "" {
		query = query.Where("date2 <= ?", dateTo)
	}
	if vetID := r.URL.Query().Get("vet_id"); vetID != "" {
		query = query.Where("vetname = ?", vetID)
	}
	if petID := r.URL.Query().Get("pet_id"); petID != "" {
		query = query.Where("uuid = ?", petID)
	}

	page := ParsePageParams(r)
	var total int64
	query.Count(&total)

	var appointments []models.Appointment
	if err := page.Paginate(query).Order("date2 ASC, time ASC, id ASC").Find(&appointments).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to fetch appointments"})
		return
	}

	ids := []uint{}
	for _, a := range appointments {
		ids = append(ids, a.ID)
	}
	var links []struct {
		Appointment uint
		Branch      string
	}
	if err := h.db.Table("vetapp_private.booking_branch").Where("zip=? AND appointment IN ?", clinic, ids).Find(&links).Error; err != nil {
		writeJSON(w, 500, ErrorResponse{Error: "failed to load branches"})
		return
	}
	branches := map[uint]string{}
	for _, link := range links {
		branches[link.Appointment] = link.Branch
	}
	items := make([]AppointmentResponse, len(appointments))
	for i, a := range appointments {
		a.Branch = branches[a.ID]
		items[i] = appointmentToResponse(a)
	}
	writeJSON(w, http.StatusOK, NewPaginatedResponse(items, total, page))
}

// Create books an appointment.
func (h *AppointmentHandler) Create(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)

	var req CreateAppointmentRequest
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	if claims.Zip == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "this account has no clinic"})
		return
	}
	if b := branchOf(r); b != "" {
		if req.Branch != "" && req.Branch != b {
			writeJSON(w, 403, ErrorResponse{Error: "branch unavailable"})
			return
		}
		req.Branch = b
	}
	if !knownBranch(h.db, claims.Zip, req.Branch) {
		writeJSON(w, 400, ErrorResponse{Error: "unknown branch"})
		return
	}
	if !isISODate(req.Date) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "date must be YYYY-MM-DD"})
		return
	}
	if req.Time != "" && !isSlot(req.Time) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "time must be a half-hour slot between 08:00 and 21:00"})
		return
	}
	if strings.TrimSpace(req.TPName) == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "tpname is required"})
		return
	}
	vet, ok := clinicVet(h.db, claims.Zip, claims.UserID, req.VetName)
	if !ok {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "vet is not a member of this clinic"})
		return
	}

	appt := models.Appointment{
		Branch: strings.TrimSpace(req.Branch), Date: req.Date, BookedOn: todayGeorgia(), Date3: legacyDate3(req.Date),
		Time: req.Time, SK: claims.Zip, VetName: vet,
		PName: req.PName, TPName: strings.TrimSpace(req.TPName), Koment: req.Koment, Price: req.Price,
	}
	if req.UUID != "" {
		if !canAccessPetWithProof(h.db, r, req.UUID, req.Owner) {
			writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "pet not found"})
			return
		}
		var pet models.Pet
		if err := h.db.Where("id = ?", req.UUID).First(&pet).Error; err != nil {
			writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "pet not found"})
			return
		}
		appt.UUID = strconv.Itoa(int(pet.ID))
		appt.PName, appt.Owner, appt.OwnerN = pet.Name, pet.UUID, pet.FirstName
		appt.Sax, appt.Species = pet.Sex, pet.Pet
	} else if strings.TrimSpace(req.PName) == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "a pet or a description is required"})
		return
	}

	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := lockVetDay(tx, &appt); err != nil {
			return err
		}
		if err := tx.Create(&appt).Error; err != nil {
			return err
		}
		if appt.Branch != "" {
			if err := tx.Exec("INSERT INTO vetapp_private.booking_branch VALUES(?,?,?)", appt.ID, appt.SK, appt.Branch).Error; err != nil {
				return err
			}
		}
		return bookingAlert(tx, appt)
	})
	if err == errBranch {
		writeJSON(w, 400, ErrorResponse{Error: err.Error(), Code: "branch_required"})
		return
	}
	if err == errService || err == errShift {
		code := "vet_unavailable"
		if err == errService {
			code = "service_not_offered"
		}
		writeJSON(w, 422, ErrorResponse{Error: err.Error(), Code: code})
		return
	}
	if errors.Is(err, errSlotTaken) {
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: "this time is already booked for the vet"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to create appointment"})
		return
	}
	writeJSON(w, http.StatusCreated, appointmentToResponse(appt))
}

// lockVetDay serialises bookings for one vet on one day and fails with
// errSlotTaken if appt's time is already booked. Must run inside a
// transaction: the advisory lock is released at commit.
//
// A unique index would be simpler, but production already holds
// duplicate bookings from the PHP era, so one cannot be created.
func lockVetDay(tx *gorm.DB, appt *models.Appointment) error {
	schedule, err := vetAvailability(tx, appt.SK, appt.VetName)
	if err != nil {
		return err
	}
	appt.Branch, err = bookingBranch(schedule, appt.Branch)
	if err != nil {
		return err
	}
	if appt.TPName != "" {
		var entries []models.Price
		if err := tx.Where("zip=? AND name=?", appt.SK, appt.TPName).Find(&entries).Error; err != nil {
			return err
		}
		if len(entries) > 0 {
			catalog := make([]PriceResponse, len(entries))
			for i, e := range entries {
				catalog[i] = priceToResponse(e)
			}
			if err := loadCatalog(tx, appt.SK, catalog); err != nil {
				return err
			}
			configured := false
			for _, item := range catalog {
				if item.Catalog != nil {
					configured = true
					break
				}
			}
			eligible := false
			duration := 30
			for _, item := range catalog {
				c := item.Catalog
				if c == nil {
					if !configured {
						eligible = true
					}
					continue
				}
				if len(c.Branches) > 0 && !slices.Contains(c.Branches, appt.Branch) {
					continue
				}
				if c.Disabled || c.Category == "drug" || c.Category == "supply" {
					continue
				}
				if len(c.Vets) == 0 || slices.ContainsFunc(c.Vets, func(id uint) bool { return formatUint(id) == appt.VetName }) {
					eligible = true
					duration = max(duration, c.Duration)
				}
			}
			if appt.Minutes == 0 {
				appt.Minutes = duration
			}
			if !eligible {
				return errService
			}
		}
	}
	appt.Minutes = max(30, appt.Minutes)
	if !schedule.available(appt.Date, appt.Time, appt.Branch) {
		return errShift
	}
	if appt.Time == "" {
		return nil
	}
	if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext(? || '|' || ? || '|' || ?))`,
		appt.SK, appt.VetName, appt.Date).Error; err != nil {
		return err
	}
	booked, err := occupiedTimes(tx, appt.SK, appt.VetName, appt.Date, appt.ID)
	if err != nil {
		return err
	}
	return bookingWindow(schedule, appt.Date, appt.Time, appt.Branch, appt.Minutes, booked)
}

// clinicVet resolves the vet an appointment or procedure is attributed to:
// the caller when empty, otherwise an active vet at the same clinic.
func clinicVet(db *gorm.DB, clinic string, caller uint, requested string) (string, bool) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		requested = formatUint(caller)
	}
	var n int64
	db.Model(&models.User{}).
		Where("id = ? AND zip = ? AND group_id = ? AND status = ?", requested, clinic, models.RoleVet, "T").
		Count(&n)
	return requested, n > 0
}

func (h *AppointmentHandler) findOwn(r *http.Request) (models.Appointment, bool) {
	var appt models.Appointment
	err := ownedByCaller(h.db, r, "sk").Where("id = ?", chi.URLParam(r, "id")).First(&appt).Error
	if err == nil {
		err = h.db.Table("vetapp_private.booking_branch").Where("zip=? AND appointment=?", appt.SK, appt.ID).Select("branch").Scan(&appt.Branch).Error
	}
	return appt, err == nil && (branchOf(r) == "" || appt.Branch == "" || branchOf(r) == appt.Branch)
}

// Update edits an appointment. The pet, owner and clinic are fixed.
func (h *AppointmentHandler) Update(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	appt, ok := h.findOwn(r)
	if !ok {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "appointment not found"})
		return
	}
	var req UpdateAppointmentRequest
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	if req.Date == nil && req.Time == nil && req.TPName == nil && req.VetName == nil {
		fields := map[string]any{}
		if req.Price != nil {
			fields["price"] = *req.Price
			appt.Price = *req.Price
		}
		if req.Koment != nil {
			fields["coment"] = *req.Koment
			appt.Koment = *req.Koment
		}
		if len(fields) > 0 && h.db.Model(&appt).Where("sk=?", appt.SK).Updates(fields).Error != nil {
			writeJSON(w, 500, ErrorResponse{Error: "failed to update appointment"})
			return
		}
		writeJSON(w, 200, appointmentToResponse(appt))
		return
	}
	if req.Date != nil {
		if !isISODate(*req.Date) {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "date must be YYYY-MM-DD"})
			return
		}
		appt.Date, appt.Date3 = *req.Date, legacyDate3(*req.Date)
	}
	if req.Time != nil {
		if *req.Time != "" && !isSlot(*req.Time) {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "time must be a half-hour slot between 08:00 and 21:00"})
			return
		}
		appt.Time = *req.Time
	}
	if req.VetName != nil {
		vet, valid := clinicVet(h.db, appt.SK, claims.UserID, *req.VetName)
		if !valid {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "vet is not a member of this clinic"})
			return
		}
		appt.VetName = vet
	}
	if req.TPName != nil {
		if strings.TrimSpace(*req.TPName) == "" {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "tpname is required"})
			return
		}
		if appt.TPName != strings.TrimSpace(*req.TPName) {
			appt.Minutes = 0
		}
		appt.TPName = strings.TrimSpace(*req.TPName)
	}
	if req.Price != nil {
		appt.Price = *req.Price
	}
	if req.Koment != nil {
		appt.Koment = *req.Koment
	}
	if appt.Branch == "" {
		appt.Branch = branchOf(r)
		if appt.Branch == "" {
			appt.Branch = r.URL.Query().Get("branch")
			if !knownBranch(h.db, appt.SK, appt.Branch) {
				writeJSON(w, 400, ErrorResponse{Error: "unknown branch"})
				return
			}
		}
	}
	h.save(w, appt)
}

// AssignSlot assigns a time (and optionally a vet) to an appointment —
// the second step of the PHP booking flow (vet/timeslot.php).
func (h *AppointmentHandler) AssignSlot(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	appt, ok := h.findOwn(r)
	if !ok {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "appointment not found"})
		return
	}
	var req AssignSlotRequest
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	if !isSlot(req.Time) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "time must be a half-hour slot between 08:00 and 21:00"})
		return
	}
	if req.VetName != "" {
		vet, valid := clinicVet(h.db, appt.SK, claims.UserID, req.VetName)
		if !valid {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "vet is not a member of this clinic"})
			return
		}
		appt.VetName = vet
	}
	appt.Time = req.Time
	if appt.Branch == "" {
		appt.Branch = branchOf(r)
		if appt.Branch == "" {
			appt.Branch = r.URL.Query().Get("branch")
			if !knownBranch(h.db, appt.SK, appt.Branch) {
				writeJSON(w, 400, ErrorResponse{Error: "unknown branch"})
				return
			}
		}
	}
	h.save(w, appt)
}

func (h *AppointmentHandler) save(w http.ResponseWriter, appt models.Appointment) {
	err := h.db.Transaction(func(tx *gorm.DB) error {
		// Re-read ownership after locking so concurrent moves cannot claim a legacy booking twice.
		var id uint
		if err := tx.Raw("SELECT id FROM operationdate WHERE id=? AND sk=? FOR UPDATE", appt.ID, appt.SK).Scan(&id).Error; err != nil {
			return err
		}
		if id == 0 {
			return errSlotTaken
		}
		var current string
		if err := tx.Raw("SELECT COALESCE((SELECT branch FROM vetapp_private.booking_branch WHERE appointment=? AND zip=?),'')", appt.ID, appt.SK).Scan(&current).Error; err != nil {
			return err
		}
		if current != "" && current != appt.Branch {
			return errBranch
		}
		if err := lockVetDay(tx, &appt); err != nil {
			return err
		}
		if err := tx.Exec("UPDATE vetapp_private.alerts SET vet=?,branch=? WHERE zip=? AND appointment=?", appt.VetName, appt.Branch, appt.SK, appt.ID).Error; err != nil {
			return err
		}
		if appt.Branch != "" {
			if err := tx.Exec("INSERT INTO vetapp_private.booking_branch VALUES(?,?,?) ON CONFLICT (appointment) DO NOTHING", appt.ID, appt.SK, appt.Branch).Error; err != nil {
				return err
			}
		}
		return tx.Model(&appt).Select("vetapp_minutes", "date2", "date3", "time", "vetname", "operation", "price", "coment").Updates(&appt).Error
	})
	if err == errBranch {
		writeJSON(w, 400, ErrorResponse{Error: err.Error(), Code: "branch_required"})
		return
	}
	if err == errService || err == errShift {
		code := "vet_unavailable"
		if err == errService {
			code = "service_not_offered"
		}
		writeJSON(w, 422, ErrorResponse{Error: err.Error(), Code: code})
		return
	}
	if errors.Is(err, errSlotTaken) {
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: "this time is already booked for the vet"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to update appointment"})
		return
	}
	writeJSON(w, http.StatusOK, appointmentToResponse(appt))
}

// Delete cancels an appointment.
func (h *AppointmentHandler) Delete(w http.ResponseWriter, r *http.Request) {
	appt, ok := h.findOwn(r)
	if !ok {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "appointment not found"})
		return
	}
	if err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("DELETE FROM vetapp_private.booking_branch WHERE appointment=? AND zip=?", appt.ID, appt.SK).Error; err != nil {
			return err
		}
		if err := tx.Exec("DELETE FROM vetapp_private.alerts WHERE appointment=? AND zip=?", appt.ID, appt.SK).Error; err != nil {
			return err
		}
		if err := tx.Exec("DELETE FROM vetapp_private.visit_start WHERE appointment=?", appt.ID).Error; err != nil {
			return err
		}
		return tx.Delete(&appt).Error
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to delete appointment"})
		return
	}
	writeJSON(w, http.StatusOK, MessageResponse{Message: "appointment cancelled"})
}

// Slots returns the day's time grid for one vet, marking booked times —
// vet/timeslot.php checks availability per vet, not per clinic.
func (h *AppointmentHandler) Slots(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	clinic, ok := resolveClinic(w, r)
	if !ok {
		return
	}
	date := r.URL.Query().Get("date")
	if !isISODate(date) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "date must be YYYY-MM-DD"})
		return
	}
	vet := r.URL.Query().Get("vet_id")
	if vet == "" {
		vet = formatUint(claims.UserID)
	}

	var except uint
	if raw := r.URL.Query().Get("except"); raw != "" {
		id, err := strconv.ParseUint(raw, 10, 64)
		var count int64
		if err != nil || id == 0 || h.db.Table("operationdate a").Joins("LEFT JOIN vetapp_private.booking_branch b ON b.appointment=a.id AND b.zip=a.sk").Where("a.id=? AND a.sk=? AND (?='' OR b.branch IS NULL OR b.branch=?)", id, clinic, branchOf(r), branchOf(r)).Count(&count).Error != nil || count != 1 {
			writeJSON(w, 404, ErrorResponse{Error: "appointment not found"})
			return
		}
		except = uint(id)
	}
	booked, err := occupiedTimes(h.db, clinic, vet, date, except)
	if err != nil {
		writeJSON(w, 500, ErrorResponse{Error: "slots unavailable"})
		return
	}
	minutes, _ := strconv.Atoi(r.URL.Query().Get("duration"))
	if minutes < 0 || minutes > 1440 {
		writeJSON(w, 400, ErrorResponse{Error: "invalid duration"})
		return
	}
	schedule, err := vetAvailability(h.db, clinic, vet)
	if err != nil {
		writeJSON(w, 500, ErrorResponse{Error: "schedule unavailable"})
		return
	}
	branch, branchErr := bookingBranch(schedule, r.URL.Query().Get("branch"))
	slots := make([]TimeSlot, len(appointmentSlots))
	for i, t := range appointmentSlots {
		slots[i] = TimeSlot{Time: t, Available: branchErr == nil && bookingWindow(schedule, date, t, branch, minutes, booked) == nil}
	}
	writeJSON(w, http.StatusOK, slots)
}
