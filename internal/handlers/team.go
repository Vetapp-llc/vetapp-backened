package handlers

import (
	"encoding/json"
	"errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"
	"vetapp-backend/internal/services"
)

type shift struct {
	Branch string `json:"branch"`
	Days   []int  `json:"days"`
	Start  string `json:"start"`
	End    string `json:"end"`
}
type assignmentChange struct {
	ID  uint `json:"id"`
	Add bool `json:"add"`
}

func assignServices(tx *gorm.DB, zip string, vet uint, changes []assignmentChange) error {
	if len(changes) == 0 {
		return nil
	}
	if vet == 0 {
		return gorm.ErrRecordNotFound
	}
	ids := make([]uint, 0, len(changes))
	add := map[uint]bool{}
	for _, c := range changes {
		ids = append(ids, c.ID)
		add[c.ID] = c.Add
	}
	var rows []models.Price
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("zip=? AND id IN ?", zip, ids).Order("id").Find(&rows).Error; err != nil {
		return err
	}
	if len(rows) != len(ids) {
		return gorm.ErrRecordNotFound
	}
	prices := make([]PriceResponse, len(rows))
	for i, p := range rows {
		prices[i] = priceToResponse(p)
	}
	if err := loadCatalog(tx, zip, prices); err != nil {
		return err
	}
	for i, p := range prices {
		c := p.Catalog
		if c == nil {
			c = &Catalog{Category: "other"}
		}
		if c.Category == "drug" || c.Category == "supply" {
			return gorm.ErrRecordNotFound
		}
		c.Vets = slices.DeleteFunc(c.Vets, func(id uint) bool { return id == vet })
		if add[p.ID] {
			c.Vets = append(c.Vets, vet)
		}
		if err := saveCatalog(tx, rows[i], c); err != nil {
			return err
		}
	}
	return nil
}

type teamProfile struct {
	EmployedFrom string                 `json:"employedFrom,omitempty"`
	EmployedTo   string                 `json:"employedTo,omitempty"`
	Fixed        int64                  `json:"fixed,omitempty"`
	Commission   int64                  `json:"commission,omitempty"`
	Employee     bool                   `json:"employee,omitempty"`
	Access       map[string]branchGrant `json:"access,omitempty"`
	ID           uint                   `json:"id"`
	VetID        uint                   `json:"vetId"`
	Name         string                 `json:"name"`
	Surname      string                 `json:"surname"`
	Position     string                 `json:"position"`
	Phone        string                 `json:"phone"`
	Email        string                 `json:"email"`
	Address      string                 `json:"address"`
	Personal     string                 `json:"personal"`
	Bio          string                 `json:"bio"`
	Public       bool                   `json:"public"`
	Salary       string                 `json:"salary"`
	Percent      string                 `json:"percent"`
	Account      string                 `json:"account"`
	Bank         string                 `json:"bank"`
	Transfer     string                 `json:"transfer"`
	Shifts       []shift                `json:"shifts"`
	From         string                 `json:"from"`
	To           string                 `json:"to"`
	Inactive     bool                   `json:"inactive"`
	Earnings     int64                  `json:"earnings"`
}
type teamRow struct {
	ID, VetID uint
	Profile   string
}

func loadTeam(db *gorm.DB, zip string, vet uint) ([]teamProfile, error) {
	var rows []teamRow
	q := db.Table("vetapp_private.team").Where("zip = ?", zip)
	if vet != 0 {
		q = q.Where("vet_id = ?", vet)
	}
	if err := q.Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	result := []teamProfile{}
	for _, r := range rows {
		var p teamProfile
		if err := json.Unmarshal([]byte(r.Profile), &p); err != nil {
			return nil, err
		}
		p.ID, p.VetID = r.ID, r.VetID
		result = append(result, p)
	}
	return result, nil
}
func (p teamProfile) available(date, slot, branch string) bool {
	if p.Inactive || p.From != "" && p.From <= date && date <= p.To {
		return false
	}
	if len(p.Shifts) == 0 {
		return true
	}
	day, err := time.Parse("2006-01-02", date)
	if err != nil {
		return false
	}
	for _, s := range p.Shifts {
		if (branch == "" || branch == s.Branch) && slices.Contains(s.Days, int(day.Weekday())) && (slot == "" || s.Start <= slot && slot < s.End) {
			return true
		}
	}
	return false
}
func vetAvailability(db *gorm.DB, zip, vet string) (teamProfile, error) {
	id, err := strconv.ParseUint(vet, 10, 64)
	if err != nil || id == 0 {
		return teamProfile{}, nil
	}
	data, err := loadTeam(db, zip, uint(id))
	if err != nil || len(data) == 0 {
		return teamProfile{}, err
	}
	return data[0], nil
}
func (p teamProfile) valid() bool {
	if (p.EmployedFrom != "" && !isISODate(p.EmployedFrom)) || (p.EmployedTo != "" && (!isISODate(p.EmployedTo) || p.EmployedTo < p.EmployedFrom)) {
		return false
	}
	if !p.validAccess() {
		return false
	}
	if strings.TrimSpace(p.Position) == "" || strings.TrimSpace(p.Surname) == "" || strings.TrimSpace(p.Name) == "" || p.Email == "" || p.Personal == "" || p.Phone == "" {
		return false
	}
	if p.Salary != "" && !isMoney(p.Salary) || p.Percent != "" && (!isMoney(p.Percent) || moneyCents(p.Percent) > 10000) {
		return false
	}
	if (p.From != "" || p.To != "") && (!isISODate(p.From) || !isISODate(p.To) || p.From > p.To) {
		return false
	}
	for _, s := range p.Shifts {
		if len(s.Branch) > 256 || strings.TrimSpace(s.Branch) != s.Branch || s.Branch == "" || len(s.Days) == 0 || s.Start >= s.End {
			return false
		}
		if _, err := time.Parse("15:04", s.Start); err != nil {
			return false
		}
		if _, err := time.Parse("15:04", s.End); err != nil {
			return false
		}
		for _, d := range s.Days {
			if d < 0 || d > 6 {
				return false
			}
		}
	}
	return true
}

// Financial details are served only to the clinic owner in unlocked mode.
func (h *StaffHandler) Team(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	claims := middleware.GetClaims(r)
	zip := claims.Zip
	role, err := clinicRole(h.db, claims.UserID, zip)
	if err != nil || role != clinicRoleOwner || zip == "" {
		writeJSON(w, 403, ErrorResponse{Error: "clinic owner required"})
		return
	}
	fail := func() { writeJSON(w, 500, ErrorResponse{Error: "could not load team"}) }
	invalid := func() { writeJSON(w, 400, ErrorResponse{Error: "invalid profile or period"}) }
	if r.Method == "GET" {
		profiles, err := loadTeam(h.db, zip, 0)
		if err != nil {
			fail()
			return
		}
		from, to := r.URL.Query().Get("from"), r.URL.Query().Get("to")
		if from != "" || to != "" {
			if !isISODate(from) || !isISODate(to) || from > to {
				invalid()
				return
			}
			var sums []struct {
				Vet   string
				Cents int64
			}
			if h.db.Raw(commissionQuery, zip, from, to, zip, from, to, zip).Scan(&sums).Error != nil {
				fail()
				return
			}
			for i, p := range profiles {
				profiles[i].Fixed = fixedPay(p, from, to)
				profiles[i].Earnings = profiles[i].Fixed
				for _, s := range sums {
					if p.VetID > 0 && s.Vet == formatUint(p.VetID) {
						pct := max(moneyCents(p.Percent), 0)
						profiles[i].Commission = commission(s.Cents, pct)
						profiles[i].Earnings += profiles[i].Commission
					}
				}
			}
		}
		if from != "" && r.URL.Query().Get("report") == "1" {
			var unlinked int64
			if err := h.db.Raw(`SELECT count(*) FROM paymethod p WHERE p.zip=? AND p.date BETWEEN ? AND ?
            AND NOT EXISTS(SELECT 1 FROM vetapp_private.collections c WHERE c.zip=p.zip AND (c.payment_id=p.id OR c.card_payment_id=p.id))`, zip, from, to).Scan(&unlinked).Error; err != nil {
				fail()
				return
			}
			writeJSON(w, 200, map[string]any{"profiles": profiles, "unlinked": unlinked})
			return
		}
		writeJSON(w, 200, profiles)
		return
	}
	var request struct {
		teamProfile
		Password    string             `json:"password"`
		Assignments []assignmentChange `json:"assignments"`
	}
	p := &request.teamProfile
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536)).Decode(&request) != nil || !p.valid() || p.VetID == claims.UserID && p.Inactive {
		invalid()
		return
	}
	if p.VetID == 0 {
		p.Employee = true
	}
	if p.Employee && (len(request.Assignments) > 0 || ((p.VetID > 0 || request.Password != "") && len(p.Shifts) == 0)) {
		invalid()
		return
	}
	if request.Password != "" && (!p.Employee || p.Inactive || len(request.Password) < 10 || len(request.Password) > 72 || !strings.Contains(p.Email, "@")) {
		invalid()
		return
	}
	if p.Employee {
		p.Percent = ""
		p.Public = false
	}
	if p.Inactive && p.EmployedTo == "" {
		p.EmployedTo = todayGeorgia()
		if p.EmployedFrom > p.EmployedTo {
			invalid()
			return
		}
	}
	p.Earnings, p.Fixed, p.Commission = 0, 0, 0
	b, _ := json.Marshal(p)
	errAssigned := errors.New("თანამშრომელზე მიბმულია საწყობი / სალარო. დეაქტივაციამდე გადააბარეთ სხვა თანამშრომელს")
	err = h.db.Transaction(func(tx *gorm.DB) error {
		if p.Inactive && p.ID > 0 {
			var id uint
			if err := tx.Raw("SELECT id FROM vetapp_private.team WHERE zip=? AND id=? FOR UPDATE", zip, p.ID).Scan(&id).Error; err != nil {
				return err
			}
			if id == 0 {
				return gorm.ErrRecordNotFound
			}
			o, err := getOperations(tx, zip)
			if err != nil {
				return err
			}
			if o.Warehouse == id {
				return errAssigned
			}
		}
		var vet any
		group := models.RoleVet
		if p.Employee {
			group = models.RoleEmployee
		}
		if request.Password != "" && p.VetID == 0 {
			email := strings.ToLower(strings.TrimSpace(p.Email))
			if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", "staff-email:"+email).Error; err != nil {
				return err
			}
			var existing int64
			if err := tx.Model(&models.User{}).Where("lower(trim(email))=?", email).Count(&existing).Error; err != nil {
				return err
			}
			if existing > 0 {
				return gorm.ErrRecordNotFound
			}
			hash, err := h.authService.HashPassword(request.Password)
			if err != nil {
				return err
			}
			account := models.User{GroupID: group, Status: "T", Zip: zip, Email: email, FirstName: p.Name + " " + p.Surname, LastName: p.Personal, Phone: p.Phone, PasswordHash: hash, Password: []byte{}}
			if err := tx.Create(&account).Error; err != nil {
				return err
			}
			vet = account.ID
		} else if p.VetID != 0 {
			vet = p.VetID
			var account models.User
			if err := tx.Where("id=? AND zip=? AND group_id=?", p.VetID, zip, group).First(&account).Error; err != nil {
				return err
			}
			if request.Password != "" {
				var n int64
				if err := tx.Table("vetapp_private.team").Where("id=? AND zip=? AND vet_id=?", p.ID, zip, p.VetID).Count(&n).Error; err != nil || n != 1 {
					return gorm.ErrRecordNotFound
				}
				hash, err := h.authService.HashPassword(request.Password)
				if err != nil {
					return err
				}
				if err := tx.Model(&account).Update("password_hash", hash).Error; err != nil {
					return err
				}
				if err := services.RevokeUserSessions(tx, p.VetID); err != nil {
					return err
				}
			}
			if p.Inactive && account.Status == "T" {
				var assignments int64
				if err := tx.Table("vetapp_private.cashiers").Where("zip=? AND user_id=?", zip, p.VetID).Count(&assignments).Error; err != nil {
					return err
				}
				if assignments > 0 {
					return errAssigned
				}
				if err := tx.Model(&account).Update("status", "F").Error; err != nil {
					return err
				}
				if err := tx.Exec("DELETE FROM "+clinicAdminsTable+" WHERE user_id=? AND zip=?", p.VetID, zip).Error; err != nil {
					return err
				}
				if err := services.RevokeUserSessions(tx, p.VetID); err != nil {
					return err
				}
			} else if !p.Inactive && account.Status == "F" {
				var n int64
				if err := tx.Table("vetapp_private.team").Where("zip=? AND vet_id=? AND profile->>'inactive'='true'", zip, p.VetID).Count(&n).Error; err != nil || n == 0 {
					return gorm.ErrRecordNotFound
				}
				if err := tx.Model(&account).Update("status", "T").Error; err != nil {
					return err
				}
			}
		}
		if err := assignServices(tx, zip, p.VetID, request.Assignments); err != nil {
			return err
		}
		if p.ID == 0 {
			return tx.Exec("INSERT INTO vetapp_private.team(zip,vet_id,profile) VALUES(?,?,?::jsonb)", zip, vet, string(b)).Error
		}
		var previous any
		if p.VetID != 0 {
			previous = p.VetID
		}
		res := tx.Exec("UPDATE vetapp_private.team SET profile=?::jsonb,vet_id=? WHERE id=? AND zip=? AND vet_id IS NOT DISTINCT FROM ?", string(b), vet, p.ID, zip, previous)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
	if err == errAssigned {
		writeJSON(w, 409, ErrorResponse{Error: err.Error()})
		return
	}
	if err == gorm.ErrRecordNotFound {
		invalid()
		return
	}
	if err != nil {
		fail()
		return
	}
	writeJSON(w, 200, MessageResponse{Message: "ok"})
}

// Only these fields can cross the self-service boundary in either direction.
type personalProfile struct {
	Name     string `json:"name"`
	Surname  string `json:"surname"`
	Position string `json:"position"`
	Phone    string `json:"phone"`
	Email    string `json:"email"`
	Address  string `json:"address"`
	Bio      string `json:"bio"`
	Public   bool   `json:"public"`
}

func (h *StaffHandler) MyProfile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	c := middleware.GetClaims(r)
	if (c.GroupID != models.RoleVet && c.GroupID != models.RoleEmployee) || c.Zip == "" {
		writeJSON(w, 403, ErrorResponse{Error: "clinic required"})
		return
	}
	fail := func() { writeJSON(w, 500, ErrorResponse{Error: "profile unavailable"}) }
	if r.Method == "GET" {
		rows, err := loadTeam(h.db, c.Zip, c.UserID)
		if err != nil {
			fail()
			return
		}
		if len(rows) == 0 {
			writeJSON(w, 200, nil)
			return
		}
		p := rows[0]
		writeJSON(w, 200, personalProfile{p.Name, p.Surname, p.Position, p.Phone, p.Email, p.Address, p.Bio, p.Public})
		return
	}
	var p personalProfile
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || strings.TrimSpace(p.Name) == "" || strings.TrimSpace(p.Surname) == "" || strings.TrimSpace(p.Position) == "" || strings.TrimSpace(p.Phone) == "" || !strings.Contains(p.Email, "@") {
		writeJSON(w, 400, ErrorResponse{Error: "invalid profile"})
		return
	}
	if c.GroupID == models.RoleEmployee {
		p.Public = false
		p.Bio = ""
	}
	b, _ := json.Marshal(p)
	res := h.db.Exec("UPDATE vetapp_private.team SET profile=profile || ?::jsonb WHERE zip=? AND vet_id=? AND profile->>'inactive' IS DISTINCT FROM 'true'", string(b), c.Zip, c.UserID)
	if res.Error != nil {
		fail()
		return
	}
	if res.RowsAffected != 1 {
		writeJSON(w, 404, ErrorResponse{Error: "profile unavailable"})
		return
	}
	writeJSON(w, 200, p)
}
