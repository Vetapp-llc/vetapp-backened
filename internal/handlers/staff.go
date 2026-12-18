package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"
	"vetapp-backend/internal/services"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
)

// StaffHandler handles clinic staff management endpoints.
type StaffHandler struct {
	db          *gorm.DB
	authService *services.AuthService
}

// NewStaffHandler creates a new StaffHandler.
func NewStaffHandler(db *gorm.DB, authService *services.AuthService) *StaffHandler {
	return &StaffHandler{db: db, authService: authService}
}

// --- Request/Response types ---

// CreateStaffRequest is the request body for adding a staff member.
type CreateStaffRequest struct {
	Surname   string `json:"surname"`
	Position  string `json:"position"`
	FirstName string `json:"first_name" validate:"required"`
	LastName  string `json:"last_name" validate:"required"`
	Email     string `json:"email" validate:"required,email"`
	Phone     string `json:"phone" validate:"required"`
	Password  string `json:"password" validate:"required,min=6"`
}

// StaffResponse is the API response for a staff member.
type StaffResponse struct {
	BranchIDs       map[string]uint `json:"branchIds,omitempty"`
	Permissions     map[string]bool `json:"permissions,omitempty"`
	Employee        bool            `json:"employee,omitempty"`
	BlockedBranches []string        `json:"blockedBranches,omitempty"`
	ActiveBranch    string          `json:"activeBranch,omitempty"`
	Branches        []string        `json:"branches,omitempty"`
	ID              uint            `json:"id" validate:"required"`
	FirstName       string          `json:"first_name" validate:"required"`
	LastName        string          `json:"last_name" validate:"required"`
	Email           string          `json:"email" validate:"required"`
	Phone           string          `json:"phone" validate:"required"`
	Status          string          `json:"status" validate:"required"`
	// owner, admin, or empty for a regular vet (see admin_mode.go).
	Role string `json:"role,omitempty"`
}

func staffToResponse(u models.User) StaffResponse {
	return StaffResponse{
		ID: u.ID, FirstName: u.FirstName, LastName: u.LastName,
		Email: u.Email, Phone: u.Phone, Status: u.Status,
	}
}

// --- Handlers ---

// List returns staff members for a clinic.
// @Summary List staff
// @Tags staff
// @Produce json
// @Security BearerAuth
// @Param clinic query string false "Clinic code"
// @Success 200 {array} StaffResponse
// @Failure 500 {object} ErrorResponse
// @Router /staff [get]
func (h *StaffHandler) List(w http.ResponseWriter, r *http.Request) {
	clinic, ok := resolveClinic(w, r)
	if !ok {
		return
	}

	// Removed staff keep their rows (see Delete) but are not listed.
	var users []models.User
	if err := h.db.Where("zip = ? AND (group_id = ? OR (group_id=? AND id IN (SELECT vet_id FROM vetapp_private.team WHERE zip=? AND profile->>'employee'='true'))) AND status = ?", clinic, models.RoleVet, models.RoleEmployee, clinic, "T").
		Order("first_name ASC").Find(&users).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to fetch staff"})
		return
	}

	// Owner/admin badges are extra: the list (the clinic menu, the visit
	// form's vet picker) must load even if they cannot be read.
	roles, err := clinicRoles(h.db.WithContext(r.Context()), clinic)
	if err != nil {
		middleware.RequestLogger(r).Warn("staff_roles_unavailable", "error", err)
		roles = map[uint]string{}
	}
	claims := middleware.GetClaims(r)
	unlocked, _ := unlockedUntil(h.db, claims.SessionID, claims.UserID)
	showID := roles[claims.UserID] == clinicRoleOwner && unlocked != nil
	branches := map[uint][]string{}
	profiles, err := loadTeam(h.db, clinic, 0)
	if err != nil {
		writeJSON(w, 500, ErrorResponse{Error: "failed to read schedules"})
		return
	}
	for _, p := range profiles {
		for _, s := range p.Shifts {
			branches[p.VetID] = append(branches[p.VetID], s.Branch)
		}
	}
	items := make([]StaffResponse, len(users))
	for i, u := range users {
		items[i] = staffToResponse(u)
		items[i].Employee = u.GroupID == models.RoleEmployee
		items[i].Role = roles[u.ID]
		items[i].Branches = branches[u.ID]
		if u.ID == claims.UserID {
			items[i].ActiveBranch = branchOf(r)
			var locations []struct {
				ID   uint
				Code string
			}
			if err := h.db.Raw("SELECT id,code FROM vetapp_private.branches WHERE zip=?", clinic).Scan(&locations).Error; err != nil {
				writeJSON(w, 500, ErrorResponse{Error: "branches unavailable"})
				return
			}
			items[i].BranchIDs = map[string]uint{}
			for _, location := range locations {
				items[i].BranchIDs[location.Code] = location.ID
			}
			if scope, ok := r.Context().Value(branchKey{}).(branchScope); ok {
				items[i].Permissions = map[string]bool{}
				for _, action := range []string{"bookings", "procedures", "expenses", "payments", "sales", "stock"} {
					items[i].Permissions[action] = scope.Grant.allows(action) && !(scope.Employee && action == "procedures")
				}
			}
			if roles[u.ID] != clinicRoleOwner {
				o, e := getOperations(h.db, clinic)
				if e != nil {
					writeJSON(w, 500, ErrorResponse{Error: "branch rules unavailable"})
					return
				}
				if len(o.Rules) > 0 {
					var grants map[string]branchGrant
					for _, profile := range profiles {
						if profile.VetID == u.ID {
							grants = profile.Access
							break
						}
					}
					seen := map[string]bool{}
					for _, list := range branches {
						for _, b := range list {
							if seen[b] {
								continue
							}
							seen[b] = true
							role := roles[u.ID]
							if u.GroupID == models.RoleEmployee {
								role = "employee"
							}
							if role == "" {
								role = "vet"
							}
							if grant, ok := grants[b]; ok {
								role = grant.Role
							}
							if !o.allowsAt(r.RemoteAddr, role, b) {
								items[i].BlockedBranches = append(items[i].BlockedBranches, b)
							}
						}
					}
				}
			}
		}
		if !showID {
			items[i].LastName = ""
		}
	}

	writeJSON(w, http.StatusOK, items)
}

// Create adds a new staff member (creates a user with group_id=2).
func (h *StaffHandler) Create(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)

	var req CreateStaffRequest
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	if claims.Zip == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "this account has no clinic"})
		return
	}
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))

	if h.emailTaken(req.Email, 0) {
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: "email already registered"})
		return
	}

	// Both encodings: the AES blob is what the PHP app (and the MySQL →
	// Supabase sync) understands; bcrypt is what this backend prefers.
	encryptedBytes, err := h.authService.EncryptPassword(req.Password)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to encrypt password"})
		return
	}
	hash, err := h.authService.HashPassword(req.Password)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to encrypt password"})
		return
	}

	user := models.User{
		FirstName:    strings.TrimSpace(req.FirstName),
		LastName:     strings.TrimSpace(req.LastName),
		Email:        req.Email,
		Phone:        strings.TrimSpace(req.Phone),
		Password:     encryptedBytes,
		PasswordHash: hash,
		GroupID:      models.RoleVet,
		Zip:          claims.Zip,
		Status:       "T",
	}

	// Older clients send only a display name. The portal creates the HR profile alongside the account.
	profile := teamProfile{Name: user.FirstName, Surname: strings.TrimSpace(req.Surname), Position: strings.TrimSpace(req.Position), Phone: user.Phone, Email: user.Email, Personal: user.LastName}
	withProfile := req.Surname != "" || req.Position != ""
	if withProfile && !profile.valid() {
		writeJSON(w, 400, ErrorResponse{Error: "incomplete veterinarian profile"})
		return
	}
	if withProfile {
		user.FirstName = profile.Name + " " + profile.Surname
	}
	if err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&user).Error; err != nil {
			return err
		}
		if !withProfile {
			return nil
		}
		profile.VetID = user.ID
		data, err := json.Marshal(profile)
		if err != nil {
			return err
		}
		return tx.Exec("INSERT INTO vetapp_private.team(zip,vet_id,profile) VALUES(?,?,?::jsonb)", user.Zip, user.ID, string(data)).Error
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to create staff member"})
		return
	}

	writeJSON(w, http.StatusCreated, staffToResponse(user))
}

// emailTaken reports whether an active account other than exceptID uses
// the address. Removed staff (status F, email prefixed) do not count.
func (h *StaffHandler) emailTaken(email string, exceptID uint) bool {
	var n int64
	h.db.Model(&models.User{}).
		Where("LOWER(email) = ? AND status = ? AND id <> ?", strings.ToLower(email), "T", exceptID).
		Count(&n)
	return n > 0
}

// UpdateStaffRequest mirrors vet/updatevet.php: name, personal ID, phone
// and email. Password, role, clinic and status are never editable here.
type UpdateStaffRequest struct {
	FirstName *string `json:"first_name"`
	LastName  *string `json:"last_name"`
	Phone     *string `json:"phone"`
	Email     *string `json:"email" validate:"omitempty,email"`
}

func (h *StaffHandler) findStaff(r *http.Request) (models.User, bool) {
	var user models.User
	err := ownedByCaller(h.db, r, "zip").
		Where("id = ? AND group_id = ? AND status = ?", chi.URLParam(r, "id"), models.RoleVet, "T").
		First(&user).Error
	return user, err == nil
}

// Update edits an existing staff member.
func (h *StaffHandler) Update(w http.ResponseWriter, r *http.Request) {
	user, ok := h.findStaff(r)
	if !ok {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "staff member not found"})
		return
	}
	if !guardStaffChange(w, r, h.db.WithContext(r.Context()), user) {
		return
	}

	var req UpdateStaffRequest
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	if req.FirstName != nil {
		if strings.TrimSpace(*req.FirstName) == "" {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "first_name is required"})
			return
		}
		user.FirstName = strings.TrimSpace(*req.FirstName)
	}
	claims := middleware.GetClaims(r)
	role, _ := clinicRole(h.db, claims.UserID, claims.Zip)
	if req.LastName != nil && role == clinicRoleOwner {
		user.LastName = strings.TrimSpace(*req.LastName)
	}
	if req.Phone != nil {
		user.Phone = strings.TrimSpace(*req.Phone)
	}
	if req.Email != nil {
		email := strings.ToLower(strings.TrimSpace(*req.Email))
		if email != strings.ToLower(user.Email) && h.emailTaken(email, user.ID) {
			writeJSON(w, http.StatusConflict, ErrorResponse{Error: "email already registered"})
			return
		}
		user.Email = email
	}

	if err := h.db.Model(&user).Select("first_name", "last_name", "phone", "email").Updates(&user).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to update staff member"})
		return
	}
	if role != clinicRoleOwner {
		user.LastName = ""
	}
	writeJSON(w, http.StatusOK, staffToResponse(user))
}

// removedStaffZip and removedEmailPrefix are what vet/delatevet.php
// writes when a clinic removes a vet. The row is kept so every record
// that vet wrote (vaccination.vetname) still resolves to a name.
const (
	removedStaffZip    = "8888888888"
	removedEmailPrefix = "13131313"
)

// Delete removes a staff member from the clinic without deleting the
// account row: the email is prefixed (freeing the address and blocking
// login), the clinic is replaced by PHP's sentinel and the status set
// to F. A hard delete would orphan years of records attributed to them.
func (h *StaffHandler) Delete(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	user, ok := h.findStaff(r)
	if !ok {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "staff member not found"})
		return
	}
	if user.ID == claims.UserID {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "you cannot remove your own account"})
		return
	}
	if !guardStaffChange(w, r, h.db.WithContext(r.Context()), user) {
		return
	}

	blocked := errors.New("deactivate managed staff through their team profile")
	err := h.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Raw("SELECT (SELECT count(*) FROM vetapp_private.team WHERE zip=? AND vet_id=?)+(SELECT count(*) FROM vetapp_private.cashiers WHERE zip=? AND user_id=?)", user.Zip, user.ID, user.Zip, user.ID).Scan(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return blocked
		}
		if err := tx.Exec("DELETE FROM vetapp_private.login_log WHERE zip=? AND member=?", user.Zip, user.ID).Error; err != nil {
			return err
		}
		if err := tx.Model(&user).Updates(map[string]interface{}{
			"email":  removedEmailPrefix + user.Email,
			"zip":    removedStaffZip,
			"status": "F",
		}).Error; err != nil {
			return err
		}
		if err := tx.Exec("DELETE FROM "+clinicAdminsTable+" WHERE user_id = ?", user.ID).Error; err != nil {
			return err
		}
		return services.RevokeUserSessions(tx, user.ID)
	})
	if err == blocked {
		writeJSON(w, 409, ErrorResponse{Error: blocked.Error()})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to remove staff member"})
		return
	}

	writeJSON(w, http.StatusOK, MessageResponse{Message: "staff member removed"})
}
