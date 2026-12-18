package handlers

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"html"
	"net/http"
	"strings"
	"time"

	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"

	"gorm.io/gorm"
)

// Clinic admin mode.
//
// Revenue statistics, the promo list and changes to vets and prices are
// for the clinic's owner and the vets the owner promoted, and even they
// must first unlock "admin mode" with a one-time code sent to their own
// phone and email. The unlock belongs to one sign-in session and lasts
// adminUnlockLifetime, so a colleague who switches in on the same
// computer (PIN sign-in starts a new session) does not inherit it.
//
// The owner is the clinic's first account: the lowest active vet id of
// the clinic code, as in the PHP app. Platform admins pass without a
// code; their own sign-in already requires MFA.

const (
	adminUnlockLifetime = 60 * time.Minute
	adminCodeLifetime   = 10 * time.Minute
	adminCodeMaxTries   = 5
	clinicAdminsTable   = "vetapp_private.clinic_admins"
	adminUnlocksTable   = "vetapp_private.admin_unlocks"

	codeAdminModeRequired = "admin_mode_required"
	codeClinicAdminOnly   = "clinic_admin_only"
	codeWrongCode         = "wrong_code"
	codeCodeExpired       = "code_expired"
	codeNoChannel         = "no_channel"

	clinicRoleOwner    = "owner"
	clinicRoleAdmin    = "admin"
	clinicRolePlatform = "platform"
)

// clinicRole reports whether a vet is the owner or a promoted admin of
// their clinic ("" for neither).
func clinicRole(db *gorm.DB, userID uint, zip string) (string, error) {
	if zip == "" {
		return "", nil
	}
	var row struct {
		Owner bool
		Admin bool
	}
	err := db.Raw(`SELECT
			COALESCE((SELECT MIN(id) FROM memberlogin_members WHERE zip = ? AND group_id = ? AND status = 'T') = ?, false) AS owner,
			EXISTS (SELECT 1 FROM `+clinicAdminsTable+` WHERE user_id = ? AND zip = ?) AS admin`,
		zip, models.RoleVet, userID, userID, zip).Scan(&row).Error
	switch {
	case err != nil:
		return "", err
	case row.Owner:
		return clinicRoleOwner, nil
	case row.Admin:
		return clinicRoleAdmin, nil
	}
	return "", nil
}

// unlockedUntil returns when the session's admin mode ends (nil when it
// is not unlocked).
func unlockedUntil(db *gorm.DB, sessionID string, userID uint) (*time.Time, error) {
	var until *time.Time
	err := db.Raw("SELECT unlocked_until FROM "+adminUnlocksTable+" WHERE session_id = ? AND user_id = ? AND unlocked_until > now()",
		sessionID, userID).Scan(&until).Error
	return until, err
}

// RequireClinicAdmin guards the admin-mode routes: platform admins pass,
// a clinic owner or promoted admin passes while their session is
// unlocked, everyone else gets 403 with a code the portal acts on.
func RequireClinicAdmin(db *gorm.DB) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			claims := middleware.GetClaims(r)
			if claims == nil {
				writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "unauthorized"})
				return
			}
			if claims.GroupID == models.RoleAdmin {
				next.ServeHTTP(w, r)
				return
			}
			tx := db.WithContext(r.Context())
			role, err := requestRole(tx, r)
			if err != nil {
				writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: "try again later"})
				return
			}
			if localAdmin(r) && !strings.HasPrefix(r.URL.Path, "/api/stats/clinic") && !strings.HasPrefix(r.URL.Path, "/api/prices") && !strings.HasPrefix(r.URL.Path, "/api/payments/") {
				role = ""
			}
			if claims.GroupID != models.RoleVet && claims.GroupID != models.RoleEmployee || role == "" {
				writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "only the clinic owner or a clinic admin can open this", Code: codeClinicAdminOnly})
				return
			}
			until, err := unlockedUntil(tx, claims.SessionID, claims.UserID)
			if err != nil {
				writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: "try again later"})
				return
			}
			if until == nil {
				writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "admin mode required", Code: codeAdminModeRequired})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func adminCodeHash(secret, sessionID, code string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("vetapp/admin-code/v1\x00" + sessionID + "\x00" + code))
	return mac.Sum(nil)
}

// maskPhone keeps the last three digits: "••• ••• 123".
func maskPhone(phone string) string {
	digits := make([]rune, 0, len(phone))
	for _, c := range phone {
		if c >= '0' && c <= '9' {
			digits = append(digits, c)
		}
	}
	if len(digits) < 3 {
		return ""
	}
	return "••• ••• " + string(digits[len(digits)-3:])
}

// maskEmail keeps the first letter and the domain: "g•••@gmail.com".
func maskEmail(email string) string {
	at := strings.LastIndex(email, "@")
	if at < 1 {
		return ""
	}
	return email[:1] + "•••" + email[at:]
}

// --- Status ---

type AdminModeStatus struct {
	Branch string `json:"branch,omitempty"`
	// owner, admin, platform, or "" for a vet who cannot unlock.
	Role          string     `json:"role"`
	Unlocked      bool       `json:"unlocked"`
	UnlockedUntil *time.Time `json:"unlocked_until,omitempty"`
	Phone         string     `json:"phone,omitempty"`
	Email         string     `json:"email,omitempty"`
}

func (h *AuthHandler) adminModeStatus(r *http.Request) (AdminModeStatus, error) {
	claims := middleware.GetClaims(r)
	if claims.GroupID == models.RoleAdmin {
		return AdminModeStatus{Role: clinicRolePlatform, Unlocked: true}, nil
	}
	var st AdminModeStatus
	if claims.GroupID != models.RoleVet && claims.GroupID != models.RoleEmployee {
		return st, nil
	}
	db := h.db.WithContext(r.Context())
	role, err := requestRole(db, r)
	if err != nil || role == "" {
		return st, err
	}
	st.Role = role
	if localAdmin(r) {
		st.Branch = branchOf(r)
	}
	var user models.User
	if err := db.Select("id", "email", "phone").Take(&user, claims.UserID).Error; err != nil {
		return st, err
	}
	if p := normalizePhone(user.Phone); p != "" {
		st.Phone = maskPhone(p)
	}
	st.Email = maskEmail(strings.TrimSpace(user.Email))
	if st.UnlockedUntil, err = unlockedUntil(db, claims.SessionID, claims.UserID); err != nil {
		return st, err
	}
	st.Unlocked = st.UnlockedUntil != nil
	return st, nil
}

// AdminMode reports whether the caller can unlock admin mode and whether
// this session already has.
// @Summary Clinic admin mode status
// @Tags auth
// @Produce json
// @Security BearerAuth
// @Success 200 {object} AdminModeStatus
// @Router /auth/admin-mode [get]
func (h *AuthHandler) AdminMode(w http.ResponseWriter, r *http.Request) {
	st, err := h.adminModeStatus(r)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to load admin mode"})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// --- Sending the code ---

type AdminCodeResponse struct {
	SentSMS   bool      `json:"sent_sms"`
	SentEmail bool      `json:"sent_email"`
	Phone     string    `json:"phone,omitempty"`
	Email     string    `json:"email,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
}

// AdminModeCode sends a one-time code to the caller's phone and email.
// @Summary Send the admin-mode code
// @Tags auth
// @Produce json
// @Security BearerAuth
// @Success 200 {object} AdminCodeResponse
// @Failure 403 {object} ErrorResponse
// @Failure 429 {object} ErrorResponse
// @Router /auth/admin-mode/code [post]
func (h *AuthHandler) AdminModeCode(w http.ResponseWriter, r *http.Request) {
	log := middleware.RequestLogger(r)
	claims := middleware.GetClaims(r)
	db := h.db.WithContext(r.Context())
	if claims.GroupID != models.RoleVet && claims.GroupID != models.RoleEmployee {
		writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "clinic account required", Code: codeClinicAdminOnly})
		return
	}
	role, err := requestRole(db, r)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: "try again later"})
		return
	}
	if role == "" {
		writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "only the clinic owner or a clinic admin can unlock admin mode", Code: codeClinicAdminOnly})
		return
	}
	var user models.User
	if err := db.Select("id", "first_name", "email", "phone").Take(&user, claims.UserID).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to load account"})
		return
	}
	phone := normalizePhone(user.Phone)
	email := strings.TrimSpace(user.Email)
	canEmail := email != "" && h.emailService != nil && h.emailService.Enabled()
	if phone == "" && !canEmail {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "no phone or email on this account", Code: codeNoChannel})
		return
	}

	secret := h.authService.RateKeySecret()
	userKey := fmt.Sprint(claims.UserID)
	if !allowRate(w, r, h.db, secret, "admin-code-peer", r.RemoteAddr, 30, time.Hour) ||
		!allowRate(w, r, h.db, secret, "admin-code-minute", userKey, 1, time.Minute) ||
		!allowRate(w, r, h.db, secret, "admin-code-day", userKey, 10, 24*time.Hour) {
		return
	}

	code, err := numericCode(6)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to generate code"})
		return
	}
	expires := time.Now().Add(adminCodeLifetime).UTC()
	if err := db.Exec(`INSERT INTO `+adminUnlocksTable+` AS u (session_id, user_id, code_hash, tries, code_expires_at, expires_at)
		VALUES (?, ?, ?, 0, ?, ?)
		ON CONFLICT (session_id) DO UPDATE SET code_hash = EXCLUDED.code_hash, tries = 0,
			code_expires_at = EXCLUDED.code_expires_at, expires_at = GREATEST(u.expires_at, EXCLUDED.expires_at)
		WHERE u.user_id = EXCLUDED.user_id`,
		claims.SessionID, claims.UserID, adminCodeHash(secret, claims.SessionID, code), expires, expires).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to create code"})
		return
	}

	resp := AdminCodeResponse{ExpiresAt: expires}
	if phone != "" {
		msg := fmt.Sprintf("VetApp: ადმინ რეჟიმის კოდი %s. არავის გაუზიაროთ.", code)
		if err := h.smsService.Send(smsDestination(phone), msg); err != nil {
			log.Warn("admin_code_sms_failed", "user_id", user.ID, "error", err)
		} else {
			resp.SentSMS, resp.Phone = true, maskPhone(phone)
		}
	}
	if canEmail {
		subject := "VetApp — ადმინ რეჟიმის კოდი / Admin mode code"
		if _, err := h.emailService.SendHTML(email, subject, adminCodeHTML(user.FirstName, code), adminCodeText(user.FirstName, code)); err != nil {
			log.Warn("admin_code_email_failed", "user_id", user.ID, "error", err)
		} else {
			resp.SentEmail, resp.Email = true, maskEmail(email)
		}
	}
	if !resp.SentSMS && !resp.SentEmail {
		writeJSON(w, http.StatusBadGateway, ErrorResponse{Error: "could not send the code; try again later"})
		return
	}
	log.Info("admin_code_sent", "user_id", user.ID, "sms", resp.SentSMS, "email", resp.SentEmail)
	writeJSON(w, http.StatusOK, resp)
}

func adminCodeText(name, code string) string {
	return fmt.Sprintf("გამარჯობა %s,\n\nVetApp-ის ადმინ რეჟიმის კოდი: %s\nკოდი მოქმედებს 10 წუთი. თუ ეს თქვენ არ მოგითხოვიათ, შეცვალეთ პაროლი.\n\nYour VetApp admin mode code: %s (valid for 10 minutes).\n",
		name, code, code)
}

func adminCodeHTML(name, code string) string {
	return fmt.Sprintf(`<div style="font-family:system-ui,sans-serif;max-width:420px;margin:auto;padding:24px;color:#0f172a">
<p>გამარჯობა %s,</p>
<p>VetApp-ის ადმინ რეჟიმის კოდი:</p>
<p style="font-size:32px;font-weight:700;letter-spacing:8px;margin:16px 0">%s</p>
<p style="color:#64748b;font-size:13px">კოდი მოქმედებს 10 წუთი. თუ ეს თქვენ არ მოგითხოვიათ, შეცვალეთ პაროლი.<br>Your VetApp admin mode code, valid for 10 minutes.</p>
</div>`, html.EscapeString(name), code)
}

// --- Unlocking ---

type AdminUnlockRequest struct {
	Code string `json:"code" validate:"required"`
}

type AdminUnlockError struct {
	Error        string `json:"error"`
	Code         string `json:"code"`
	AttemptsLeft int    `json:"attempts_left"`
}

// AdminModeUnlock checks the code and unlocks admin mode for this session.
// @Summary Unlock admin mode with the code
// @Tags auth
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body AdminUnlockRequest true "Code"
// @Success 200 {object} AdminModeStatus
// @Failure 401 {object} AdminUnlockError
// @Router /auth/admin-mode/unlock [post]
func (h *AuthHandler) AdminModeUnlock(w http.ResponseWriter, r *http.Request) {
	log := middleware.RequestLogger(r)
	claims := middleware.GetClaims(r)
	secret := h.authService.RateKeySecret()
	if !allowRate(w, r, h.db, secret, "admin-unlock-peer", r.RemoteAddr, 30, time.Minute) {
		return
	}
	var req AdminUnlockRequest
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	db := h.db.WithContext(r.Context())
	if role, err := requestRole(db, r); err != nil || role == "" || claims.GroupID != models.RoleVet && claims.GroupID != models.RoleEmployee {
		writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "only the clinic owner or a clinic admin can unlock admin mode", Code: codeClinicAdminOnly})
		return
	}

	// Spend a try first so parallel guesses cannot get past the limit.
	var row struct {
		CodeHash []byte
		Tries    int
	}
	res := db.Raw(`UPDATE `+adminUnlocksTable+` SET tries = tries + 1
		WHERE session_id = ? AND user_id = ? AND code_hash IS NOT NULL AND code_expires_at > now() AND tries < ?
		RETURNING code_hash, tries`, claims.SessionID, claims.UserID, adminCodeMaxTries).Scan(&row)
	if res.Error != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "try again later"})
		return
	}
	if res.RowsAffected == 0 {
		writeJSON(w, http.StatusUnauthorized, AdminUnlockError{Error: "the code expired; request a new one", Code: codeCodeExpired})
		return
	}
	code := strings.TrimSpace(req.Code)
	if !hmac.Equal(row.CodeHash, adminCodeHash(secret, claims.SessionID, code)) {
		left := max(adminCodeMaxTries-row.Tries, 0)
		log.Warn("admin_unlock_failed", "user_id", claims.UserID, "attempts_left", left)
		errCode := codeWrongCode
		if left == 0 {
			errCode = codeCodeExpired
		}
		writeJSON(w, http.StatusUnauthorized, AdminUnlockError{Error: "wrong code", Code: errCode, AttemptsLeft: left})
		return
	}

	until := time.Now().Add(adminUnlockLifetime).UTC()
	if err := db.Exec(`UPDATE `+adminUnlocksTable+` SET code_hash = NULL, code_expires_at = NULL, tries = 0,
		unlocked_until = ?, expires_at = ? WHERE session_id = ? AND user_id = ?`,
		until, until, claims.SessionID, claims.UserID).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "try again later"})
		return
	}
	log.Info("admin_mode_unlocked", "user_id", claims.UserID, "clinic", claims.Zip)
	st, err := h.adminModeStatus(r)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to load admin mode"})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// AdminModeLock ends admin mode for this session.
// @Summary Leave admin mode
// @Tags auth
// @Produce json
// @Security BearerAuth
// @Success 200 {object} MessageResponse
// @Router /auth/admin-mode [delete]
func (h *AuthHandler) AdminModeLock(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	if err := h.db.WithContext(r.Context()).Exec("DELETE FROM "+adminUnlocksTable+" WHERE session_id = ? AND user_id = ?",
		claims.SessionID, claims.UserID).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "try again later"})
		return
	}
	writeJSON(w, http.StatusOK, MessageResponse{Message: "admin mode closed"})
}

// --- Promoting vets (clinic owner) ---

type StaffAdminRequest struct {
	Admin bool `json:"admin"`
}

// SetAdmin promotes a vet to clinic admin or demotes them. Only the
// clinic owner (in admin mode) and platform admins may.
// @Summary Make a vet a clinic admin
// @Tags staff
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path int true "Vet ID"
// @Param body body StaffAdminRequest true "Admin flag"
// @Success 200 {object} StaffResponse
// @Failure 403 {object} ErrorResponse
// @Router /staff/{id}/admin [put]
func (h *StaffHandler) SetAdmin(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	db := h.db.WithContext(r.Context())
	if claims.GroupID != models.RoleAdmin {
		role, err := clinicRole(db, claims.UserID, claims.Zip)
		if err != nil || role != clinicRoleOwner {
			writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "only the clinic owner can change admins", Code: codeClinicAdminOnly})
			return
		}
	}
	user, ok := h.findStaff(r)
	if !ok {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "staff member not found"})
		return
	}
	var req StaffAdminRequest
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	role, err := clinicRole(db, user.ID, user.Zip)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: "try again later"})
		return
	}
	if role == clinicRoleOwner {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "the clinic owner is always an admin"})
		return
	}

	err = db.Transaction(func(tx *gorm.DB) error {
		if req.Admin {
			return tx.Exec(`INSERT INTO `+clinicAdminsTable+` (user_id, zip, granted_by) VALUES (?, ?, ?)
				ON CONFLICT (user_id) DO UPDATE SET zip = EXCLUDED.zip, granted_by = EXCLUDED.granted_by, granted_at = now()`,
				user.ID, user.Zip, claims.UserID).Error
		}
		if err := tx.Exec("DELETE FROM "+clinicAdminsTable+" WHERE user_id = ?", user.ID).Error; err != nil {
			return err
		}
		return tx.Exec("DELETE FROM "+adminUnlocksTable+" WHERE user_id = ?", user.ID).Error
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to update admin"})
		return
	}
	resp := staffToResponse(user)
	if req.Admin {
		resp.Role = clinicRoleAdmin
	}
	writeJSON(w, http.StatusOK, resp)
}

// clinicRoles maps the clinic's owner and admins to their role, for the
// staff list.
func clinicRoles(db *gorm.DB, zip string) (map[uint]string, error) {
	roles := map[uint]string{}
	if zip == "" {
		return roles, nil
	}
	var admins []uint
	if err := db.Raw(`SELECT a.user_id FROM `+clinicAdminsTable+` AS a
		JOIN memberlogin_members AS m ON m.id = a.user_id AND m.zip = a.zip AND m.status = 'T'
		WHERE a.zip = ?`, zip).Scan(&admins).Error; err != nil {
		return nil, err
	}
	for _, id := range admins {
		roles[id] = clinicRoleAdmin
	}
	var owner *uint
	if err := db.Raw("SELECT MIN(id) FROM memberlogin_members WHERE zip = ? AND group_id = ? AND status = 'T'",
		zip, models.RoleVet).Scan(&owner).Error; err != nil {
		return nil, err
	}
	if owner != nil {
		roles[*owner] = clinicRoleOwner
	}
	return roles, nil
}

// guardStaffChange stops a promoted admin from editing or removing the
// owner or another admin: their phone and email receive the admin-mode
// codes, so changing them would hand over the account. Only the owner
// and platform admins may.
func guardStaffChange(w http.ResponseWriter, r *http.Request, db *gorm.DB, target models.User) bool {
	claims := middleware.GetClaims(r)
	if claims.GroupID == models.RoleAdmin || claims.UserID == target.ID {
		return true
	}
	targetRole, err := clinicRole(db, target.ID, target.Zip)
	if err == nil && targetRole == "" {
		return true
	}
	callerRole, err2 := clinicRole(db, claims.UserID, claims.Zip)
	if err != nil || err2 != nil {
		writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: "try again later"})
		return false
	}
	if callerRole == clinicRoleOwner {
		return true
	}
	writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "only the clinic owner can change the owner or an admin", Code: codeClinicAdminOnly})
	return false
}
