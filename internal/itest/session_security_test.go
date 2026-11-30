package itest

import (
	"net/http"
	"testing"

	"vetapp-backend/internal/services"
)

func TestRefreshRotationAndSessionRevocation(t *testing.T) {
	reset(t)
	addOwner2(t)

	password := map[string]string{"email": owner2ID, "password": "secret-pass-2"}
	login := func() struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refreshToken"`
	} {
		t.Helper()
		var pair struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refreshToken"`
		}
		result := call(t, 0, "POST", "/api/auth/login", password)
		expect(t, result, http.StatusOK)
		result.json(t, &pair)
		return pair
	}
	first, other := login(), login()
	refresh := func(token string) resp {
		return call(t, 0, "POST", "/api/auth/refresh", map[string]string{"refresh_token": token})
	}
	request := func(method, path, token string, body any) resp {
		return callWithHeader(t, 0, method, path, body, "Authorization", "Bearer "+token)
	}

	result := refresh(first.RefreshToken)
	expect(t, result, http.StatusOK)
	var rotated services.TokenPair
	result.json(t, &rotated)
	if rotated.RefreshToken == first.RefreshToken {
		t.Fatal("refresh token did not rotate")
	}
	expect(t, refresh(first.RefreshToken), http.StatusUnauthorized)
	expect(t, request("GET", "/api/auth/me", rotated.AccessToken, nil), http.StatusOK)
	expect(t, request("POST", "/api/auth/logout", rotated.AccessToken, nil), http.StatusNoContent)
	expect(t, request("GET", "/api/auth/me", rotated.AccessToken, nil), http.StatusUnauthorized)
	expect(t, refresh(rotated.RefreshToken), http.StatusUnauthorized)
	expect(t, request("GET", "/api/auth/me", other.AccessToken, nil), http.StatusOK)
	expect(t, request("POST", "/api/auth/verify-password", other.AccessToken,
		map[string]string{"password": "secret-pass-2"}), http.StatusNoContent)
	expect(t, request("POST", "/api/auth/change-password", other.AccessToken,
		map[string]string{"current_password": "secret-pass-2", "new_password": "local-new-pass-2"}), http.StatusOK)
	expect(t, request("GET", "/api/auth/me", other.AccessToken, nil), http.StatusUnauthorized)
	expect(t, refresh(other.RefreshToken), http.StatusUnauthorized)
}
