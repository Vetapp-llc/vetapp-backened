package handlers

import (
	"crypto/hmac"
	"crypto/sha256"
	"net/http"
	"strconv"
	"time"

	"gorm.io/gorm"
)

func allowRate(w http.ResponseWriter, r *http.Request, db *gorm.DB, keySecret, scope, key string, limit int, window time.Duration) bool {
	mac := hmac.New(sha256.New, []byte(keySecret))
	mac.Write([]byte(scope))
	mac.Write([]byte{0})
	mac.Write([]byte(key))
	seconds := int(window / time.Second)
	result := db.WithContext(r.Context()).Exec(`
		INSERT INTO vetapp_private.request_limits AS limits (scope, key_hash, attempts, expires_at)
		VALUES (?, ?, 1, now() + make_interval(secs => ?))
		ON CONFLICT (scope, key_hash) DO UPDATE SET
			attempts = CASE WHEN limits.expires_at <= now() THEN 1 ELSE limits.attempts + 1 END,
			expires_at = CASE WHEN limits.expires_at <= now() THEN EXCLUDED.expires_at ELSE limits.expires_at END
		WHERE limits.expires_at <= now() OR limits.attempts < ?
	`, scope, mac.Sum(nil), seconds, limit)
	if result.Error != nil {
		writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: "try again later"})
		return false
	}
	if result.RowsAffected == 0 {
		var retryAfter int
		db.WithContext(r.Context()).Raw(`
			SELECT GREATEST(1, CEIL(EXTRACT(EPOCH FROM expires_at - now())))::integer
			FROM vetapp_private.request_limits WHERE scope = ? AND key_hash = ?
		`, scope, mac.Sum(nil)).Scan(&retryAfter)
		retryAfter = max(retryAfter, 1)
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		writeJSON(w, http.StatusTooManyRequests, ErrorResponse{Error: "too many attempts", Code: codeRateLimited, RetryAfter: retryAfter})
		return false
	}
	return true
}
