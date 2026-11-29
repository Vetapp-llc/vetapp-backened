package services

import (
	"testing"
	"time"

	"vetapp-backend/internal/config"
)

func TestAdminTOTP(t *testing.T) {
	// Public RFC 6238 SHA-1 test secret and six-digit projection of the vector.
	svc := NewAuthService(&config.Config{
		AdminTOTPSecrets: map[uint]string{1: "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"},
	})
	now := time.Unix(59, 0)
	if !svc.AdminMFARequired(1) || svc.AdminMFARequired(2) {
		t.Fatal("MFA enrollment lookup differs by account")
	}
	if step, ok := svc.AdminMFAStep(1, "287082", now); !ok || step != 1 {
		t.Fatal("expected current authenticator step")
	}
	if _, ok := svc.AdminMFAStep(1, "287082", now.Add(90*time.Second)); ok {
		t.Fatal("expired authenticator code accepted")
	}
}
