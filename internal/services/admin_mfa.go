package services

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"strings"
	"time"
)

func (s *AuthService) AdminMFARequired(userID uint) bool {
	return s.cfg.RequireAdminMFA || s.cfg.AdminTOTPSecrets[userID] != ""
}

// AdminMFAStep checks a six digit RFC 6238 code with one step of clock
// tolerance. The caller consumes the step in Postgres to prevent reuse.
func (s *AuthService) AdminMFAStep(userID uint, code string, now time.Time) (int64, bool) {
	secret := s.cfg.AdminTOTPSecrets[userID]
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.TrimRight(strings.ToUpper(secret), "="))
	if err != nil || len(key) < 20 || len(code) != 6 {
		return 0, false
	}
	current := now.Unix() / 30
	for _, step := range []int64{current, current - 1, current + 1} {
		if subtle.ConstantTimeCompare([]byte(adminTOTP(key, step)), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

func adminTOTP(key []byte, step int64) string {
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(step))
	mac := hmac.New(sha1.New, key)
	mac.Write(counter[:])
	digest := mac.Sum(nil)
	offset := digest[len(digest)-1] & 15
	value := binary.BigEndian.Uint32(digest[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", value%1_000_000)
}
