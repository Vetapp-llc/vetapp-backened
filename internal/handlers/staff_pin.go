package handlers

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"

	"gorm.io/gorm"
)

// Quick sign-in with a 4-digit PIN on a clinic computer.
//
// A PIN alone is weak (10,000 combinations), so it only works together
// with a clinic device token: a random secret the web portal receives
// when a vet signs in with their full password, kept in an httpOnly
// cookie. On that browser any active vet of the same clinic can then
// switch in with their PIN. Guessing is bounded three ways:
//   - per vet: maxPinFailures wrong PINs in a row lock the PIN until the
//     vet signs in with their password (Login resets the counter) or
//     sets a new PIN;
//   - per device and per peer: request rate limits;
//   - the device itself must be one the clinic signed in on.

const (
	maxPinFailures  = 5
	deviceLifetime  = 90 * 24 * time.Hour
	codeWrongPin    = "wrong_pin"
	codePinLocked   = "pin_locked"
	codeNoDevice    = "device_not_trusted"
	codePinNotSet   = "pin_not_set"
	codeWeakPin     = "weak_pin"
	staffPinTable   = "vetapp_private.staff_pins"
	clinicDeviceTbl = "vetapp_private.clinic_devices"
)

var pinPattern = regexp.MustCompile(`^[0-9]{4}$`)

// weakPin rejects PINs a colleague would guess first: one repeated digit
// and straight runs up or down.
func weakPin(pin string) bool {
	if !pinPattern.MatchString(pin) {
		return true
	}
	same, up, down := true, true, true
	for i := 1; i < len(pin); i++ {
		d := int(pin[i]) - int(pin[i-1])
		same = same && d == 0
		up = up && d == 1
		down = down && d == -1
	}
	return same || up || down
}

func deviceHash(token string) []byte {
	h := sha256.Sum256([]byte("vetapp/clinic-device/v1\x00" + token))
	return h[:]
}

type clinicDevice struct {
	ID        string
	Zip       string
	CreatedBy uint
}

// findDevice resolves a device token to its clinic. Expired and unknown
// tokens are the same "not trusted".
func (h *AuthHandler) findDevice(r *http.Request, token string) (clinicDevice, bool) {
	var d clinicDevice
	token = strings.TrimSpace(token)
	if token == "" || len(token) > 128 {
		return d, false
	}
	err := h.db.WithContext(r.Context()).Raw(
		"SELECT id, zip, created_by FROM "+clinicDeviceTbl+" WHERE token_hash = ? AND expires_at > now()",
		deviceHash(token),
	).Take(&d).Error
	return d, err == nil && d.Zip != ""
}

// --- Device registration (called by the web portal right after a password sign-in) ---

type DeviceRequest struct {
	// The browser's current device token, if it has one: it is renewed
	// instead of a new one being issued.
	DeviceToken string `json:"device_token"`
}

type DeviceResponse struct {
	DeviceToken string    `json:"device_token"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// RegisterDevice marks the caller's browser as a clinic device.
// @Summary Register a clinic device for PIN sign-in
// @Tags auth
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body DeviceRequest false "Existing device token to renew"
// @Success 200 {object} DeviceResponse
// @Router /auth/device [post]
func (h *AuthHandler) RegisterDevice(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	if claims == nil || claims.GroupID != models.RoleVet || claims.Zip == "" {
		writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "clinic account required"})
		return
	}
	var req DeviceRequest
	_ = decodeAndValidate(r, &req) // an empty body just means "new device"

	expires := time.Now().Add(deviceLifetime).UTC().Truncate(time.Second)
	db := h.db.WithContext(r.Context())

	if d, ok := h.findDevice(r, req.DeviceToken); ok && d.Zip == claims.Zip {
		if err := db.Exec("UPDATE "+clinicDeviceTbl+" SET expires_at = ?, last_used_at = now() WHERE id = ?", expires, d.ID).Error; err == nil {
			writeJSON(w, http.StatusOK, DeviceResponse{DeviceToken: strings.TrimSpace(req.DeviceToken), ExpiresAt: expires})
			return
		}
	}

	token := rand.Text() + rand.Text()
	if err := db.Exec(
		"INSERT INTO "+clinicDeviceTbl+" (id, zip, token_hash, created_by, expires_at) VALUES (?, ?, ?, ?, ?)",
		rand.Text(), claims.Zip, deviceHash(token), claims.UserID, expires,
	).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "could not register device"})
		return
	}
	writeJSON(w, http.StatusOK, DeviceResponse{DeviceToken: token, ExpiresAt: expires})
}

// --- Who can sign in on this device ---

type DeviceStaffRequest struct {
	DeviceToken string `json:"device_token" validate:"required"`
}

type DeviceStaffMember struct {
	ID        uint   `json:"id"`
	FirstName string `json:"first_name"`
	HasPin    bool   `json:"has_pin"`
	Locked    bool   `json:"locked"`
}

type DeviceStaffResponse struct {
	ClinicName string              `json:"clinic_name"`
	Staff      []DeviceStaffMember `json:"staff"`
}

// DeviceStaff lists the active vets of the device's clinic for the
// quick sign-in screen.
// @Summary Vets who can sign in with a PIN on this device
// @Tags auth
// @Accept json
// @Produce json
// @Param body body DeviceStaffRequest true "Device token"
// @Success 200 {object} DeviceStaffResponse
// @Failure 401 {object} ErrorResponse
// @Router /auth/device/staff [post]
func (h *AuthHandler) DeviceStaff(w http.ResponseWriter, r *http.Request) {
	if !allowRate(w, r, h.db, h.authService.RateKeySecret(), "device-staff-peer", r.RemoteAddr, 60, time.Minute) {
		return
	}
	var req DeviceStaffRequest
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	d, ok := h.findDevice(r, req.DeviceToken)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "device not trusted", Code: codeNoDevice})
		return
	}

	db := h.db.WithContext(r.Context())
	resp := DeviceStaffResponse{Staff: []DeviceStaffMember{}}
	db.Raw("SELECT COALESCE(company_name, '') FROM memberlogin_members WHERE id = ?", d.CreatedBy).Scan(&resp.ClinicName)
	if err := db.Raw(`
		SELECT m.id, m.first_name, (p.user_id IS NOT NULL) AS has_pin, COALESCE(p.failed_attempts >= ?, false) AS locked
		FROM memberlogin_members AS m
		LEFT JOIN `+staffPinTable+` AS p ON p.user_id = m.id
		WHERE m.zip = ? AND m.group_id = ? AND m.status = 'T'
		ORDER BY m.first_name, m.id
	`, maxPinFailures, d.Zip, models.RoleVet).Scan(&resp.Staff).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to load staff"})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// --- PIN sign-in ---

type PinLoginRequest struct {
	BranchID    uint   `json:"branch_id"`
	DeviceToken string `json:"device_token" validate:"required"`
	UserID      uint   `json:"user_id" validate:"required"`
	Pin         string `json:"pin" validate:"required"`
}

type PinErrorResponse struct {
	Error        string `json:"error"`
	Code         string `json:"code"`
	AttemptsLeft int    `json:"attempts_left"`
}

// PinLogin signs a vet in with their PIN on a clinic device.
// @Summary Sign in with a PIN on a clinic device
// @Tags auth
// @Accept json
// @Produce json
// @Param body body PinLoginRequest true "Device token, vet and PIN"
// @Success 200 {object} LoginResponse
// @Failure 401 {object} PinErrorResponse
// @Failure 429 {object} ErrorResponse
// @Router /auth/pin-login [post]
func (h *AuthHandler) PinLogin(w http.ResponseWriter, r *http.Request) {
	log := middleware.RequestLogger(r)
	secret := h.authService.RateKeySecret()
	if !allowRate(w, r, h.db, secret, "pin-login-peer", r.RemoteAddr, 30, time.Minute) {
		return
	}
	var req PinLoginRequest
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	d, ok := h.findDevice(r, req.DeviceToken)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "device not trusted", Code: codeNoDevice})
		return
	}
	if !allowRate(w, r, h.db, secret, "pin-login-device", d.ID, 20, 10*time.Minute) {
		return
	}

	db := h.db.WithContext(r.Context())
	var user models.User
	if err := db.Where("id = ? AND zip = ? AND group_id = ? AND status = 'T'", req.UserID, d.Zip, models.RoleVet).
		Take(&user).Error; err != nil {
		writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "PIN sign-in is not set up for this account", Code: codePinNotSet})
		return
	}

	// A temporary password lock also applies on a previously trusted device.
	// Same key the password login counts failures under: the email, or
	// for a legacy account without one, the personal ID it signs in with.
	lockKey := h.loginKey(user.Email)
	if strings.TrimSpace(user.Email) == "" {
		lockKey = h.loginKey(strings.TrimSpace(user.LastName))
	}
	var locked bool
	if err := db.Raw("SELECT EXISTS (SELECT 1 FROM vetapp_private.login_failures WHERE identity=? AND failures>=5 AND until_at>now())", lockKey).Scan(&locked).Error; err != nil {
		writeJSON(w, 503, ErrorResponse{Error: "login unavailable"})
		return
	}
	if locked {
		writeJSON(w, 429, ErrorResponse{Error: "temporarily locked", Code: "account_locked"})
		return
	}

	// Spend an attempt before checking, so parallel guesses cannot get
	// past the limit; a correct PIN gives it back below.
	var pin struct {
		PinHash        string
		FailedAttempts int
	}
	res := db.Raw("UPDATE "+staffPinTable+" SET failed_attempts = failed_attempts + 1 WHERE user_id = ? AND failed_attempts < ? RETURNING pin_hash, failed_attempts",
		user.ID, maxPinFailures).Scan(&pin)
	if res.Error != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "try again later"})
		return
	}
	if res.RowsAffected == 0 {
		var exists bool
		db.Raw("SELECT EXISTS (SELECT 1 FROM "+staffPinTable+" WHERE user_id = ?)", user.ID).Scan(&exists)
		if exists {
			writeJSON(w, http.StatusUnauthorized, PinErrorResponse{Error: "PIN locked; sign in with your password", Code: codePinLocked})
		} else {
			writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "PIN sign-in is not set up for this account", Code: codePinNotSet})
		}
		return
	}

	if !pinPattern.MatchString(req.Pin) || !h.authService.VerifyBcrypt(pin.PinHash, req.Pin) {
		left := max(maxPinFailures-pin.FailedAttempts, 0)
		log.Warn("pin_login_failed", "user_id", user.ID, "attempts_left", left)
		code := codeWrongPin
		if left == 0 {
			code = codePinLocked
		}
		writeJSON(w, http.StatusUnauthorized, PinErrorResponse{Error: "wrong PIN", Code: code, AttemptsLeft: left})
		return
	}

	db.Exec("UPDATE "+staffPinTable+" SET failed_attempts = 0 WHERE user_id = ?", user.ID)
	if user.IsVet() && !checkPeer(h.db, user.Zip, user.ID, r.RemoteAddr) {
		writeJSON(w, 403, ErrorResponse{Error: "access restricted"})
		return
	}
	selected, allowed := chooseLoginBranch(w, r, db, user, req.BranchID)
	if !allowed {
		return
	}
	tokens, err := h.authService.StartSession(db, &user, false)
	if err != nil {
		log.Error("pin_login_failed", "reason", "token_generation", "error", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to generate tokens"})
		return
	}
	if recordLogin(h.db, h.authService, tokens, r.RemoteAddr, selected) != nil {
		writeJSON(w, 403, ErrorResponse{Error: "access restricted"})
		return
	}
	db.Model(&user).Update("last_login", time.Now())
	db.Exec("UPDATE "+clinicDeviceTbl+" SET last_used_at = now() WHERE id = ?", d.ID)
	log.Info("pin_login_success", "user_id", user.ID, "clinic", user.Zip)
	writeJSON(w, http.StatusOK, LoginResponse{Branch: selected, AccessToken: tokens.AccessToken, RefreshToken: tokens.RefreshToken})
}

// --- Managing your own PIN (account settings) ---

type PinStatusResponse struct {
	HasPin bool `json:"has_pin"`
	Locked bool `json:"locked"`
}

type SetPinRequest struct {
	CurrentPassword string `json:"current_password" validate:"required"`
	Pin             string `json:"pin" validate:"required"`
}

// PinStatus reports whether the caller has a PIN.
// @Summary Own PIN status
// @Tags auth
// @Produce json
// @Security BearerAuth
// @Success 200 {object} PinStatusResponse
// @Router /auth/pin [get]
func (h *AuthHandler) PinStatus(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	var row struct{ FailedAttempts int }
	err := h.db.WithContext(r.Context()).Raw("SELECT failed_attempts FROM "+staffPinTable+" WHERE user_id = ?", claims.UserID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		writeJSON(w, http.StatusOK, PinStatusResponse{})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to load PIN"})
		return
	}
	writeJSON(w, http.StatusOK, PinStatusResponse{HasPin: true, Locked: row.FailedAttempts >= maxPinFailures})
}

// SetPin sets or replaces the caller's PIN. The current password is
// required: a PIN is a sign-in credential.
// @Summary Set own PIN
// @Tags auth
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body SetPinRequest true "Current password and new 4-digit PIN"
// @Success 200 {object} PinStatusResponse
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} ErrorResponse
// @Router /auth/pin [put]
func (h *AuthHandler) SetPin(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	if claims.GroupID != models.RoleVet {
		writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "clinic account required"})
		return
	}
	if !allowRate(w, r, h.db, h.authService.RateKeySecret(), "password-check", fmt.Sprint(claims.UserID), 12, 10*time.Minute) {
		return
	}
	var req SetPinRequest
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	if weakPin(req.Pin) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "choose a 4-digit PIN that is not 1111 or 1234", Code: codeWeakPin})
		return
	}
	db := h.db.WithContext(r.Context())
	var user models.User
	if err := db.First(&user, claims.UserID).Error; err != nil ||
		!h.checkPassword(middleware.RequestLogger(r), &user, req.CurrentPassword) {
		writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "current password is incorrect", Code: codeWrongPassword})
		return
	}
	hash, err := h.authService.HashPassword(req.Pin)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "could not save PIN"})
		return
	}
	if err := db.Exec(`
		INSERT INTO `+staffPinTable+` (user_id, pin_hash, failed_attempts, updated_at) VALUES (?, ?, 0, now())
		ON CONFLICT (user_id) DO UPDATE SET pin_hash = EXCLUDED.pin_hash, failed_attempts = 0, updated_at = now()
	`, user.ID, hash).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "could not save PIN"})
		return
	}
	middleware.RequestLogger(r).Info("pin_set", "user_id", user.ID)
	writeJSON(w, http.StatusOK, PinStatusResponse{HasPin: true})
}

// DeletePin turns PIN sign-in off for the caller.
// @Summary Remove own PIN
// @Tags auth
// @Security BearerAuth
// @Success 204
// @Router /auth/pin [delete]
func (h *AuthHandler) DeletePin(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	if err := h.db.WithContext(r.Context()).Exec("DELETE FROM "+staffPinTable+" WHERE user_id = ?", claims.UserID).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "could not remove PIN"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// resetPinFailures unlocks a vet's PIN after they proved their password.
func resetPinFailures(db *gorm.DB, userID uint) {
	db.Exec("UPDATE "+staffPinTable+" SET failed_attempts = 0 WHERE user_id = ? AND failed_attempts > 0", userID)
}
