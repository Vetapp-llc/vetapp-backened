package handlers

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/mail"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"
)

type EmailSender interface {
	Enabled() bool
	SendHTML(string, string, string, string) (string, error)
}

func (h *AuthHandler) accessDigest(value string) string {
	mac := hmac.New(sha256.New, []byte(h.authService.RateKeySecret()))
	mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil))
}
func (h *AuthHandler) loginKey(email string) string {
	return h.accessDigest("login:" + strings.ToLower(strings.TrimSpace(email)))
}

// Email and personal-ID sign-in share the same failure budget. Lock in
// deterministic order when several accounts share a personal ID.
func (h *AuthHandler) verifyLogin(tx *gorm.DB, log *slog.Logger, identifier, password string) (models.User, bool, error) {
	var empty models.User
	q := tx.Where("status='T'")
	if strings.Contains(identifier, "@") {
		q = q.Where("lower(trim(email))=lower(?)", identifier)
	} else {
		q = q.Where("lower(trim(last_name))=lower(?)", identifier)
	}
	var candidates []models.User
	if err := q.Order("last_login DESC NULLS LAST,id DESC").Limit(5).Find(&candidates).Error; err != nil {
		return empty, false, err
	}
	keys := []string{}
	keyFor := func(c models.User) string {
		if strings.TrimSpace(c.Email) == "" {
			return h.loginKey(identifier)
		}
		return h.loginKey(c.Email)
	}
	for _, c := range candidates {
		keys = append(keys, keyFor(c))
	}
	if len(keys) == 0 {
		keys = append(keys, h.loginKey(identifier))
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	blocked := map[string]bool{}
	for _, key := range keys {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", "login:"+key).Error; err != nil {
			return empty, false, err
		}
		var locked bool
		if err := tx.Raw("SELECT EXISTS(SELECT 1 FROM vetapp_private.login_failures WHERE identity=? AND failures>=5 AND until_at>clock_timestamp())", key).Scan(&locked).Error; err != nil {
			return empty, false, err
		}
		blocked[key] = locked
	}
	checker := *h
	checker.db = tx
	for _, c := range candidates {
		key := keyFor(c)
		if blocked[key] {
			continue
		}
		var current models.User
		if err := tx.Where("id=? AND status='T'", c.ID).Take(&current).Error; err != nil {
			return empty, false, err
		}
		if current.Email != c.Email || current.LastName != c.LastName {
			return empty, false, nil
		}
		if checker.checkPassword(log, &current, password) {
			// Pending applications only hold a bcrypt hash. Populate the
			// migration-window legacy column on first verified portal sign-in.
			if current.IsVet() && len(current.Password) == 0 && current.PasswordHash != "" {
				encrypted, err := h.authService.EncryptPassword(password)
				if err != nil {
					return empty, false, err
				}
				res := tx.Exec("UPDATE memberlogin_members SET password=? WHERE id=? AND password_hash=? AND coalesce(octet_length(password),0)=0 AND EXISTS(SELECT 1 FROM vetapp_private.clinic_applications WHERE email=? AND status='approved')", encrypted, current.ID, current.PasswordHash, strings.ToLower(strings.TrimSpace(current.Email)))
				if res.Error != nil {
					return empty, false, res.Error
				}
				if res.RowsAffected == 1 {
					current.Password = encrypted
				}
			}
			return current, false, tx.Exec("DELETE FROM vetapp_private.login_failures WHERE identity=?", key).Error
		}
	}
	if err := tx.Exec("DELETE FROM vetapp_private.login_failures WHERE until_at<=clock_timestamp()").Error; err != nil {
		return empty, false, err
	}
	allLocked := true
	for _, key := range keys {
		if blocked[key] {
			continue
		}
		var locked bool
		if err := tx.Raw(`INSERT INTO vetapp_private.login_failures AS f(identity,failures,until_at) VALUES(?,1,clock_timestamp()+interval '15 minutes')
 ON CONFLICT(identity) DO UPDATE SET failures=f.failures+1,until_at=excluded.until_at RETURNING failures>=5`, key).Scan(&locked).Error; err != nil {
			return empty, false, err
		}
		allLocked = allLocked && locked
	}
	return empty, allLocked, nil
}

type application struct {
	ID           uint      `json:"id"`
	Clinic       string    `json:"clinic"`
	Contact      string    `json:"contact"`
	Address      string    `json:"address"`
	Email        string    `json:"email"`
	Phone        string    `json:"phone"`
	ConsentAt    time.Time `json:"consentAt"`
	PasswordHash string    `json:"-"`
}

const applications = "vetapp_private.clinic_applications"

// Count the minimum in characters. Bcrypt limits the encoded password to 72 bytes.
func validClinicPassword(password string) bool {
	return utf8.RuneCountInString(password) >= 10 && len(password) <= 72
}

func (h *AuthHandler) ApplyClinic(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Clinic, Contact, Address, Email, Phone, Password string
		Consent                                          bool
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&in) != nil {
		writeJSON(w, 400, ErrorResponse{Error: "invalid request"})
		return
	}
	a := application{Clinic: strings.TrimSpace(in.Clinic), Contact: strings.TrimSpace(in.Contact), Address: strings.TrimSpace(in.Address), Email: strings.ToLower(strings.TrimSpace(in.Email)), Phone: normalizePhone(in.Phone), ConsentAt: time.Now()}
	addr, err := mail.ParseAddress(a.Email)
	if !in.Consent || err != nil || addr.Address != a.Email || len(a.Email) > 254 || a.Phone == "" || a.Clinic == "" || a.Contact == "" || a.Address == "" || utf8.RuneCountInString(a.Clinic) > 200 || utf8.RuneCountInString(a.Contact) > 200 || utf8.RuneCountInString(a.Address) > 250 || !validClinicPassword(in.Password) {
		writeJSON(w, 400, ErrorResponse{Error: "invalid application"})
		return
	}
	if !allowRate(w, r, h.db, h.authService.RateKeySecret(), "clinic-apply", r.RemoteAddr, 20, time.Hour) {
		return
	}
	a.PasswordHash, err = h.authService.HashPassword(in.Password)
	if err != nil {
		writeJSON(w, 500, ErrorResponse{Error: "application unavailable"})
		return
	}
	result := h.db.Exec(`INSERT INTO vetapp_private.clinic_applications(clinic,contact,address,email,phone,password_hash)
 SELECT ?,?,?,?,?,? WHERE NOT EXISTS(SELECT 1 FROM memberlogin_members WHERE lower(trim(email))=?) ON CONFLICT DO NOTHING`, a.Clinic, a.Contact, a.Address, a.Email, a.Phone, a.PasswordHash, a.Email)
	if result.Error != nil {
		writeJSON(w, 500, ErrorResponse{Error: "application unavailable"})
		return
	}
	writeJSON(w, 202, MessageResponse{Message: "submitted"})
}

func (h *AuthHandler) ClinicApplications(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		list := []application{}
		if err := h.db.Table(applications).Select("id,clinic,contact,address,email,phone,consent_at").Where("status='pending'").Order("id").Find(&list).Error; err != nil {
			writeJSON(w, 500, ErrorResponse{Error: "applications unavailable"})
			return
		}
		writeJSON(w, 200, list)
		return
	}
	var input struct{ Decision string }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&input) != nil || (input.Decision != "approve" && input.Decision != "reject") {
		writeJSON(w, 400, ErrorResponse{Error: "invalid decision"})
		return
	}
	err := h.db.Transaction(func(tx *gorm.DB) error {
		var a application
		if err := tx.Table(applications).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND status='pending'", chi.URLParam(r, "id")).Take(&a).Error; err != nil {
			return err
		}
		state := "rejected"
		if input.Decision == "approve" {
			if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext('register-email|' || ?))", a.Email).Error; err != nil {
				return err
			}
			zip, err := numericCode(9)
			if err != nil {
				return err
			}
			if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext('clinic-zip|' || ?))", zip).Error; err != nil {
				return err
			}
			var n int64
			if err := tx.Model(&models.User{}).Where("lower(trim(email))=? OR zip=?", a.Email, zip).Count(&n).Error; err != nil {
				return err
			}
			if n != 0 {
				return gorm.ErrDuplicatedKey
			}
			u := models.User{CompanyName: a.Clinic, FirstName: a.Contact, Email: a.Email, Phone: a.Phone, Address: a.Address, GroupID: models.RoleVet, Zip: zip, Status: "T", PasswordHash: a.PasswordHash}
			if err := tx.Create(&u).Error; err != nil {
				return err
			}
			state = "approved"
		}
		return tx.Table(applications).Where("id=?", a.ID).Updates(map[string]any{"status": state, "password_hash": "", "decided_at": time.Now(), "decided_by": middleware.GetClaims(r).UserID}).Error
	})
	if err != nil {
		writeJSON(w, 409, ErrorResponse{Error: "check pending application and email"})
		return
	}
	writeJSON(w, 200, MessageResponse{Message: "ok"})
}

const recoveries = "vetapp_private.clinic_recovery"

type recovery struct {
	ID                          string
	Member                      uint
	Email, Phone, Stage, Digest string
	Attempts                    int
	Expires                     time.Time
}

func (h *AuthHandler) ClinicRecovery(w http.ResponseWriter, r *http.Request) {
	var in struct{ Email, Phone, Stage, ID, Code, Password string }
	invalid := func() { writeJSON(w, 400, ErrorResponse{Error: "invalid or expired request"}) }
	unavailable := func() { writeJSON(w, 503, ErrorResponse{Error: "recovery unavailable"}) }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil {
		invalid()
		return
	}
	secret := h.authService.RateKeySecret()
	emailOn := h.emailService != nil && h.emailService.Enabled()
	if in.Stage == "start" {
		email, phone := strings.ToLower(strings.TrimSpace(in.Email)), normalizePhone(in.Phone)
		if phone == "" || email == "" {
			invalid()
			return
		}
		if !allowRate(w, r, h.db, secret, "clinic-recovery-start", r.RemoteAddr, 30, time.Hour) || !allowRate(w, r, h.db, secret, "otp-send-minute", phone, 1, time.Minute) || !allowRate(w, r, h.db, secret, "otp-send-day", phone, 5, 24*time.Hour) {
			return
		}
		var raw [24]byte
		if _, err := rand.Read(raw[:]); err != nil {
			unavailable()
			return
		}
		id := hex.EncodeToString(raw[:])
		var users []models.User
		if err := h.db.Where("lower(trim(email))=? AND status='T' AND group_id IN ?", email, []int{models.RoleVet, models.RoleEmployee}).Limit(2).Find(&users).Error; err != nil {
			unavailable()
			return
		}
		if len(users) == 1 && normalizePhone(users[0].Phone) == phone {
			code, err := numericCode(6)
			rec := recovery{ID: id, Member: users[0].ID, Email: email, Phone: phone, Stage: "sms", Digest: h.accessDigest(id + ":sms:" + code), Expires: time.Now().Add(10 * time.Minute)}
			if err != nil || h.db.Exec("DELETE FROM vetapp_private.clinic_recovery WHERE expires<=now()").Error != nil || h.db.Table(recoveries).Create(&rec).Error != nil {
				unavailable()
				return
			}
			if h.smsService.Send(smsDestination(phone), "VetApp: "+code) != nil {
				h.db.Exec("DELETE FROM vetapp_private.clinic_recovery WHERE id=?", id)
				unavailable()
				return
			}
		}
		// "email": false — no mail service yet, so the SMS code alone sets
		// the new password (the same proof the old phone reset asked for).
		// The same answer whether or not an account matched.
		writeJSON(w, 202, map[string]any{"id": id, "email": emailOn})
		return
	}
	// Without email the SMS step is the last one and carries the password.
	last := in.Stage == "email" || in.Stage == "sms" && !emailOn
	if (in.Stage != "sms" && in.Stage != "email") || len(in.ID) != 48 || len(in.Code) != 6 || last && !validClinicPassword(in.Password) {
		invalid()
		return
	}
	var recipient, msg string
	valid := false
	err := h.db.Transaction(func(tx *gorm.DB) error {
		var rec recovery
		err := tx.Table(recoveries).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND stage=? AND attempts<5 AND expires>now()", in.ID, in.Stage).Take(&rec).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if !hmac.Equal([]byte(rec.Digest), []byte(h.accessDigest(rec.ID+":"+rec.Stage+":"+in.Code))) {
			return tx.Exec("UPDATE vetapp_private.clinic_recovery SET attempts=attempts+1 WHERE id=?", rec.ID).Error
		}
		var u models.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND lower(trim(email))=? AND status='T' AND group_id IN ?", rec.Member, rec.Email, []int{models.RoleVet, models.RoleEmployee}).Take(&u).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return tx.Exec("DELETE FROM vetapp_private.clinic_recovery WHERE id=?", rec.ID).Error
			}
			return err
		}
		if normalizePhone(u.Phone) != rec.Phone {
			return tx.Exec("DELETE FROM vetapp_private.clinic_recovery WHERE id=?", rec.ID).Error
		}
		if rec.Stage == "sms" && emailOn {
			code, err := numericCode(6)
			if err != nil {
				return err
			}
			if err := tx.Exec("UPDATE vetapp_private.clinic_recovery SET stage='email',digest=?,attempts=0,expires=now()+interval '10 minutes' WHERE id=?", h.accessDigest(rec.ID+":email:"+code), rec.ID).Error; err != nil {
				return err
			}
			recipient, msg = rec.Email, "VetApp · "+code
		} else {
			hash, err := h.authService.HashPassword(in.Password)
			if err != nil {
				return err
			}
			encrypted, err := h.authService.EncryptPassword(in.Password)
			if err != nil {
				return err
			}
			if err := updatePasswordAndRevoke(tx, u.ID, encrypted, hash); err != nil {
				return err
			}
			if err := tx.Exec("DELETE FROM "+staffPinTable+" WHERE user_id=?", u.ID).Error; err != nil {
				return err
			}
			if err := tx.Exec("DELETE FROM vetapp_private.clinic_recovery WHERE member=?", u.ID).Error; err != nil {
				return err
			}
			if err := tx.Exec("DELETE FROM vetapp_private.login_failures WHERE identity=?", h.loginKey(rec.Email)).Error; err != nil {
				return err
			}
		}
		valid = true
		return nil
	})
	if err != nil {
		unavailable()
		return
	}
	if recipient != "" {
		if _, err := h.emailService.SendHTML(recipient, "VetApp", msg, msg); err != nil {
			h.db.Exec("DELETE FROM vetapp_private.clinic_recovery WHERE id=?", in.ID)
			unavailable()
			return
		}
	}
	if !valid {
		invalid()
		return
	}
	writeJSON(w, 200, MessageResponse{Message: "ok"})
}
