package handlers

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
	"vetapp-backend/internal/models"
)

type followupService struct {
	Duration int                 `json:"duration"`
	Slots    map[string][]string `json:"slots"`
	ID       uint                `json:"id"`
	Name     string              `json:"name"`
	Price    string              `json:"price"`
	Branches []string            `json:"branches"`
}

// An owner can return to a published specialist who treated this specific pet.
// Hospital, doctor, pet and price always come from the server.
func (h *ProcedureFileHandler) Followup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	pid, rid := chi.URLParam(r, "id"), chi.URLParam(r, "procId")
	missing := func() { writeJSON(w, 404, ErrorResponse{Error: "booking unavailable"}) }
	if h.clinic || !h.allowed(r, pid, rid) {
		missing()
		return
	}
	var pet models.Pet
	var row models.Procedure
	if h.db.Where("uuid=? AND id=?", pid, rid).First(&row).Error != nil || row.SK == "" || h.db.Where("id=?", pid).First(&pet).Error != nil {
		missing()
		return
	}
	vet := strings.TrimSpace(row.VetName)
	now := time.Now().In(georgia)
	day := r.URL.Query().Get("day")
	if day == "" {
		day = now.Format("2006-01-02")
	}
	if !isISODate(day) || day < now.Format("2006-01-02") || day > now.AddDate(0, 0, 90).Format("2006-01-02") {
		writeJSON(w, 400, ErrorResponse{Error: "invalid day"})
		return
	}
	var input struct {
		Branch, Time, ExpectedPrice string
		Service                     uint
	}
	post := r.Method == "POST"
	if post && json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&input) != nil {
		writeJSON(w, 400, ErrorResponse{Error: "invalid booking"})
		return
	}
	var result struct {
		Currency string              `json:"currency"`
		Day      string              `json:"day"`
		Doctor   string              `json:"doctor"`
		Services []followupService   `json:"services"`
		Slots    map[string][]string `json:"slots"`
	}
	result.Day = day
	result.Services = []followupService{}
	result.Slots = map[string][]string{}
	err := h.db.Transaction(func(tx *gorm.DB) error {
		schedule, err := vetAvailability(tx, row.SK, vet)
		if err != nil {
			return err
		}
		if !schedule.Public || schedule.Inactive || len(schedule.Shifts) == 0 || schedule.VetID == 0 || vet != formatUint(schedule.VetID) {
			return gorm.ErrRecordNotFound
		}
		var count int64
		if err := tx.Model(&models.User{}).Where("id=? AND zip=? AND group_id=? AND status='T'", schedule.VetID, row.SK, models.RoleVet).Count(&count).Error; err != nil {
			return err
		}
		if count != 1 {
			return gorm.ErrRecordNotFound
		}
		var fiscal bool
		if err := tx.Raw("SELECT EXISTS(SELECT 1 FROM "+registers+" WHERE zip=?)", row.SK).Scan(&fiscal).Error; err != nil {
			return err
		}
		result.Currency = "₾"
		if fiscal {
			result.Currency = "₽"
		}
		result.Doctor = schedule.Name + " " + schedule.Surname
		booked, err := occupiedTimes(tx, row.SK, vet, day, 0)
		if err != nil {
			return err
		}
		var branches []string
		for _, shift := range schedule.Shifts {
			b := shift.Branch
			if slices.Contains(branches, b) {
				continue
			}
			branches = append(branches, b)
			for _, slot := range appointmentSlots {
				if day == now.Format("2006-01-02") && slot <= now.Format("15:04") || bookingWindow(schedule, day, slot, b, 30, booked) != nil {
					continue
				}
				result.Slots[b] = append(result.Slots[b], slot)
			}
		}
		var prices []models.Price
		q := tx.Where("zip=?", row.SK)
		if post {
			q = q.Where("id=?", input.Service)
		}
		if err := q.Order("name,id").Find(&prices).Error; err != nil {
			return err
		}
		items := make([]PriceResponse, len(prices))
		for i, p := range prices {
			items[i] = priceToResponse(p)
		}
		if err := loadCatalog(tx, row.SK, items); err != nil {
			return err
		}
		for _, item := range items {
			c := item.Catalog

			if !isMoney(item.Price) || c == nil || c.Disabled || c.Category == "drug" || c.Category == "supply" || !slices.Contains(c.Vets, schedule.VetID) || c.Species != "" && c.Species != "all" && c.Species != speciesKey(pet.Pet) {
				continue
			}
			service := followupService{Duration: max(30, c.Duration), Slots: map[string][]string{}, ID: item.ID, Name: item.Name, Price: item.Price}
			for _, b := range branches {
				if len(c.Branches) == 0 || slices.Contains(c.Branches, b) {
					service.Branches = append(service.Branches, b)
					for _, slot := range result.Slots[b] {
						if bookingWindow(schedule, day, slot, b, service.Duration, booked) == nil {
							service.Slots[b] = append(service.Slots[b], slot)
						}
					}
				}
			}
			if len(service.Branches) > 0 {
				result.Services = append(result.Services, service)
			}
		}
		if !post {
			return nil
		}
		if len(result.Services) != 1 || !slices.Contains(result.Services[0].Branches, input.Branch) || !slices.Contains(result.Services[0].Slots[input.Branch], input.Time) {
			return errSlotTaken
		}
		service := result.Services[0]
		if input.ExpectedPrice != service.Price {
			return errService
		}
		appt := models.Appointment{Minutes: service.Duration, UUID: pid, Branch: input.Branch, SK: row.SK, VetName: vet, Date: day, Date3: legacyDate3(day), BookedOn: todayGeorgia(), Time: input.Time, TPName: service.Name, Price: service.Price, PName: pet.Name, Owner: pet.UUID, OwnerN: pet.FirstName, Sax: pet.Sex, Species: pet.Pet}
		if err := lockVetDay(tx, &appt); err != nil {
			return err
		}
		if err := tx.Create(&appt).Error; err != nil {
			return err
		}
		if err := tx.Exec("INSERT INTO vetapp_private.booking_branch VALUES(?,?,?)", appt.ID, appt.SK, appt.Branch).Error; err != nil {
			return err
		}
		return bookingAlert(tx, appt)
	})
	switch err {
	case nil:
		if post {
			writeJSON(w, 201, MessageResponse{Message: "ok"})
		} else {
			writeJSON(w, 200, result)
		}
	case gorm.ErrRecordNotFound:
		missing()
	case errSlotTaken, errShift, errService, errBranch:
		writeJSON(w, 409, ErrorResponse{Error: "booking unavailable"})
	default:
		writeJSON(w, 500, ErrorResponse{Error: "booking unavailable"})
	}
}
