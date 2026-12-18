package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"log/slog"
	"strings"
	"time"

	"vetapp-backend/internal/models"

	"gorm.io/gorm"
)

const sessionTable = "vetapp_private.auth_sessions"

var ErrInvalidSession = errors.New("invalid or expired session")

func (s *AuthService) StartSession(db *gorm.DB, user *models.User, mfa bool) (*TokenPair, error) {
	id := rand.Text()
	expires := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	var tokens *TokenPair
	// Serialize issuance with password updates and account erasure.
	err := db.Transaction(func(tx *gorm.DB) error {
		var current models.User
		if err := tx.Raw("SELECT * FROM memberlogin_members WHERE id = ? AND status = 'T' FOR UPDATE", user.ID).Take(&current).Error; err != nil {
			return err
		}
		if user.PasswordHash != current.PasswordHash || string(user.Password) != string(current.Password) {
			return ErrInvalidSession
		}
		if current.IsAdmin() && s.AdminMFARequired(current.ID) && !mfa {
			return ErrInvalidSession
		}
		var err error
		withClinicName(tx, &current)
		tokens, err = s.generateTokenPair(&current, id, expires, mfa)
		if err != nil {
			return err
		}
		hash := sha256.Sum256([]byte(tokens.RefreshToken))
		return tx.Exec("INSERT INTO "+sessionTable+" (id, user_id, refresh_hash, expires_at) VALUES (?, ?, ?, ?)",
			id, user.ID, hash[:], expires).Error
	})
	if err != nil {
		return nil, err
	}
	return tokens, nil
}

func (s *AuthService) RotateSession(db *gorm.DB, refresh string) (*TokenPair, error) {
	claims, err := s.parseToken(refresh, s.cfg.JWTRefreshSecret, "vetapp-refresh")
	if err != nil {
		return nil, ErrInvalidSession
	}
	var current models.User
	if err := db.Where("id = ? AND status = 'T'", claims.UserID).Take(&current).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrInvalidSession
		}
		return nil, err
	}
	if current.GroupID != claims.GroupID || current.Zip != claims.Zip ||
		(current.IsAdmin() && s.AdminMFARequired(current.ID) && !claims.MFA) {
		return nil, ErrInvalidSession
	}
	withClinicName(db, &current)
	tokens, err := s.generateTokenPair(&current, claims.SessionID, claims.ExpiresAt.Time, claims.MFA)
	if err != nil {
		return nil, err
	}
	oldHash := sha256.Sum256([]byte(refresh))
	newHash := sha256.Sum256([]byte(tokens.RefreshToken))
	res := db.Exec("UPDATE "+sessionTable+" SET refresh_hash = ? WHERE id = ? AND user_id = ? AND refresh_hash = ? AND expires_at > NOW()",
		newHash[:], claims.SessionID, claims.UserID, oldHash[:])
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, ErrInvalidSession
	}
	return tokens, nil
}

func SessionActive(db *gorm.DB, claims *Claims) (bool, error) {
	var active bool
	err := db.Raw(`SELECT EXISTS (
		SELECT 1 FROM vetapp_private.auth_sessions AS session
		JOIN memberlogin_members AS account ON account.id = session.user_id
		WHERE session.id = ? AND session.user_id = ? AND session.expires_at > now()
			AND account.status = 'T' AND account.group_id = ? AND COALESCE(account.zip, '') = ?
			AND COALESCE(account.last_name, '') = ?
	)`, claims.SessionID, claims.UserID, claims.GroupID, claims.Zip, claims.PersonalID()).Scan(&active).Error
	return active, err
}

func RevokeSession(db *gorm.DB, claims *Claims) error {
	return db.Exec("DELETE FROM "+sessionTable+" WHERE id = ? AND user_id = ?", claims.SessionID, claims.UserID).Error
}

func RevokeUserSessions(db *gorm.DB, userID uint) error {
	return db.Exec("DELETE FROM "+sessionTable+" WHERE user_id = ?", userID).Error
}

func StartSecurityStateCleanup(ctx context.Context, db *gorm.DB) {
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			for _, table := range []string{sessionTable, "vetapp_private.request_limits", "vetapp_private.clinic_devices", "vetapp_private.admin_unlocks"} {
				if err := db.WithContext(ctx).Exec("DELETE FROM " + table + " WHERE expires_at <= now()").Error; err != nil {
					slog.Warn("security state cleanup failed", "table", table)
				}
			}
			for _, sql := range []string{"DELETE FROM vetapp_private.login_log WHERE last_seen < now()-interval '90 days'", "DELETE FROM vetapp_private.alerts WHERE due < now()-interval '1 day'",
				"DELETE FROM vetapp_private.login_failures WHERE until_at <= now()", "DELETE FROM vetapp_private.clinic_recovery WHERE expires <= now()"} {
				if err := db.WithContext(ctx).Exec(sql).Error; err != nil {
					slog.Warn("clinic activity cleanup failed")
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// withClinicName fills in the clinic's name for a vet whose own row has
// none. Only a clinic's first account carries company_name (that is how
// the PHP site registers clinics); the vets added later share its clinic
// code but not its name, and the portal shows the clinic by that name.
// The row itself is not changed.
func withClinicName(db *gorm.DB, user *models.User) {
	if (user.GroupID != models.RoleVet && user.GroupID != models.RoleEmployee) || strings.TrimSpace(user.CompanyName) != "" || strings.TrimSpace(user.Zip) == "" {
		return
	}
	var name string
	if err := db.Raw(`SELECT TRIM(company_name) FROM memberlogin_members
		WHERE zip = ? AND group_id = ? AND status = 'T' AND TRIM(COALESCE(company_name, '')) <> ''
		ORDER BY id LIMIT 1`, user.Zip, models.RoleVet).Scan(&name).Error; err == nil {
		user.CompanyName = name
	}
}
