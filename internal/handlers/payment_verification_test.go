package handlers

import (
	"testing"

	"vetapp-backend/internal/models"
	"vetapp-backend/internal/services"
)

func TestIPayAmountVerification(t *testing.T) {
	order := models.Subscription{Amount: "19.90", Currency: "GEL"}
	tests := []struct {
		name, amount, currency string
		strict, accept         bool
	}{
		{"matching total", "19.9", "GEL", true, true},
		{"wrong total", "19", "GEL", false, false},
		{"wrong currency", "19.9", "USD", false, false},
		{"partial details", "19.9", "", false, false},
		{"legacy response", "", "", false, true},
		{"strict without total", "", "", true, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if accepted := matchesIPayAmount(order, &services.OrderStatus{Amount: tc.amount, Currency: tc.currency}, tc.strict); accepted != tc.accept {
				t.Errorf("accepted %v, want %v", accepted, tc.accept)
			}
		})
	}
}
