package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"

	"vetapp-backend/internal/services"
)

func (h *SubscriptionHandler) AppleNotification(w http.ResponseWriter, r *http.Request) {
	bundle := strings.TrimSpace(os.Getenv("APPLE_BUNDLE_ID"))
	appID, _ := strconv.ParseInt(os.Getenv("APPLE_APP_ID"), 10, 64)
	if bundle == "" || appID <= 0 {
		writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: "notification verification unavailable"})
		return
	}
	var body struct {
		SignedPayload string `json:"signedPayload"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid Apple notification"})
		return
	}
	event, err := services.VerifyAppleNotification(body.SignedPayload)
	if err != nil || event.Data.BundleID != bundle ||
		(event.Data.Environment != "Production" && event.Data.Environment != "Sandbox") ||
		(event.Data.Environment == "Production" && event.Data.AppAppleID != appID) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid Apple notification"})
		return
	}
	switch event.Type {
	case "REFUND", "REVOKE", "REFUND_REVERSED":
	default:
		w.WriteHeader(http.StatusNoContent)
		return
	}

	info, err := services.VerifyAppleJWS(event.Data.SignedTransaction)
	if err != nil || info.BundleID != bundle || info.Environment != event.Data.Environment || info.TransactionID == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid Apple transaction"})
		return
	}

	if err := services.RecordAppleRefund(h.db.WithContext(r.Context()), event, info); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: "could not record Apple notification"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeAppleRefundError(w http.ResponseWriter, err error) {
	if errors.Is(err, services.ErrRefundedAppleTransaction) {
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: "receipt has been revoked"})
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: "purchase verification unavailable"})
}
