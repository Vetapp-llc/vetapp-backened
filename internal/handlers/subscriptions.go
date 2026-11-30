package handlers

import (
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"
	"vetapp-backend/internal/services"

	"gorm.io/gorm"
)

// SubscriptionHandler handles card-gateway and Apple IAP subscription
// endpoints.
//
// Two card gateways are supported, both Bank of Georgia:
//
//   - "bog"  — the current Payments API (api.bog.ge)
//   - "ipay" — the legacy gateway, which BOG's docs mark deprecated
//
// `provider` selects which one NEW checkouts use. Callbacks always
// dispatch on the provider recorded on the subscription row, never on
// the current config, so orders opened before a provider switch still
// settle correctly.
type SubscriptionHandler struct {
	db          *gorm.DB
	ipayService *services.IPayService
	bogService  *services.BOGService
	provider    string
	baseURL     string
}

// NewSubscriptionHandler creates a new SubscriptionHandler.
//
// `provider` comes from config.PaymentProvider. If it asks for "bog"
// but no BOG credentials are configured, we fall back to iPay rather
// than failing every checkout — a misconfigured deployment should keep
// taking payments on the old rails instead of going dark.
func NewSubscriptionHandler(db *gorm.DB, ipayService *services.IPayService, bogService *services.BOGService, provider, baseURL string) *SubscriptionHandler {
	if provider == providerBOG && (bogService == nil || !bogService.Enabled()) {
		provider = providerIPay
	}
	return &SubscriptionHandler{
		db:          db,
		ipayService: ipayService,
		bogService:  bogService,
		provider:    provider,
		baseURL:     baseURL,
	}
}

// Payment provider identifiers, as stored in payments_ipay.provider.
const (
	providerIPay  = "ipay"
	providerBOG   = "bog"
	providerApple = "apple"
)

// newExternalOrderID mints a unique reference for one checkout attempt.
//
// BOG uses this value as the Idempotency-Key, so it must differ per
// attempt: reusing it makes BOG return the ORIGINAL order, which would
// strand a customer who abandoned a payment and came back on a stale
// (possibly expired) payment page. The random suffix comes from
// crypto/rand — a predictable counter would let someone guess another
// customer's order reference.
func newExternalOrderID(petID uint) (string, error) {
	var b [8]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("vetapp-%d-%s", petID, hex.EncodeToString(b[:])), nil
}

// localeFromRequest maps the client's Accept-Language to the two
// languages BOG's hosted payment page supports. Georgian is the
// default because that is the primary market.
func localeFromRequest(r *http.Request) string {
	al := strings.ToLower(r.Header.Get("Accept-Language"))
	if strings.HasPrefix(al, "en") {
		return "en"
	}
	return "ka"
}

// --- Request/Response types ---

// PackageResponse is the API response for a subscription package.
type PackageResponse struct {
	ID             uint   `json:"id" validate:"required"`
	Name           string `json:"name" validate:"required"`
	Price          string `json:"price" validate:"required"`
	Duration       int    `json:"duration" validate:"required"`
	AppleProductID string `json:"apple_product_id,omitempty"`
}

// CheckoutRequest is the request body for creating a checkout session.
type CheckoutRequest struct {
	PetID     uint `json:"pet_id" validate:"required"`
	PackageID uint `json:"package_id" validate:"required"`
}

// CheckoutResponse is the response with the iPay redirect URL.
type CheckoutResponse struct {
	RedirectURL string `json:"redirect_url" validate:"required"`
	OrderID     string `json:"order_id" validate:"required"`
	// Provider tells the client which gateway served this checkout
	// ("bog" or "ipay"). Clients shouldn't branch on it for the happy
	// path — both are a WebView redirect — but it makes support
	// tickets and client-side logs far easier to trace back.
	Provider string `json:"provider"`
}

// --- Handlers ---

// Packages returns available subscription packages.
// @Summary List subscription packages
// @Tags subscriptions
// @Produce json
// @Success 200 {array} PackageResponse
// @Failure 500 {object} ErrorResponse
// @Router /subscriptions/packages [get]
func (h *SubscriptionHandler) Packages(w http.ResponseWriter, r *http.Request) {
	var packages []models.Package
	if err := h.db.Order("price ASC").Find(&packages).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to fetch packages"})
		return
	}

	items := make([]PackageResponse, len(packages))
	for i, p := range packages {
		items[i] = PackageResponse{ID: p.ID, Name: p.Name, Price: p.Price, Duration: p.Duration, AppleProductID: p.AppleProductID}
	}

	writeJSON(w, http.StatusOK, items)
}

// Checkout creates an iPay checkout session.
// @Summary Create checkout session
// @Tags subscriptions
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body CheckoutRequest true "Checkout data"
// @Success 200 {object} CheckoutResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /subscriptions/checkout [post]
func (h *SubscriptionHandler) Checkout(w http.ResponseWriter, r *http.Request) {
	log := middleware.RequestLogger(r)
	claims := middleware.GetClaims(r)

	var req CheckoutRequest
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}

	// Verify pet belongs to owner
	var pet models.Pet
	if err := h.db.First(&pet, req.PetID).Error; err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "pet not found"})
		return
	}
	if strings.TrimSpace(pet.UUID) != strings.TrimSpace(claims.LastName) {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "pet not found"})
		return
	}

	// Get package
	var pkg models.Package
	if err := h.db.First(&pkg, req.PackageID).Error; err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "package not found"})
		return
	}

	callbackURL := h.baseURL + "/api/subscriptions/callback"

	log.Info("checkout_token_request", "pet_id", req.PetID, "package_id", req.PackageID,
		"price", pkg.Price, "provider", h.provider)

	var (
		gatewayReference string
		orderID          string
		redirectURL      string
		err              error
	)

	switch h.provider {
	case providerBOG:
		var token string
		token, err = h.bogService.GetToken()
		if err != nil {
			log.Error("checkout_token_failed", "provider", providerBOG, "error", err)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "payment gateway unavailable"})
			return
		}

		// external_order_id doubles as the idempotency key, so it must
		// be unique per checkout ATTEMPT — reusing a value would make
		// BOG return the earlier order and could strand the customer on
		// a stale payment page.
		externalID, err2 := newExternalOrderID(req.PetID)
		if err2 != nil {
			log.Error("checkout_orderid_failed", "error", err2)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to create payment order"})
			return
		}

		gatewayReference = externalID
		var order *services.BOGOrderResponse
		order, err = h.bogService.CreateOrder(
			token, pkg.Price, externalID, callbackURL,
			h.baseURL+"/api/subscriptions/return?status=success",
			h.baseURL+"/api/subscriptions/return?status=fail",
			localeFromRequest(r),
		)
		if err == nil {
			orderID, redirectURL = order.OrderID, order.RedirectURL
		}

	default:
		var token string
		token, err = h.ipayService.GetToken()
		if err != nil {
			log.Error("checkout_token_failed", "provider", providerIPay, "error", err)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "payment gateway unavailable"})
			return
		}
		var order *services.OrderResponse
		order, err = h.ipayService.CreateOrder(token, pkg.Price, req.PetID, h.baseURL+"/api/subscriptions/return?provider=ipay")
		if err == nil {
			orderID, redirectURL = order.OrderID, order.RedirectURL
		}
	}

	if err != nil {
		log.Error("checkout_order_failed", "provider", h.provider, "error", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to create payment order"})
		return
	}

	// Record pending payment. We must succeed here — without this row
	// the eventual callback can't find the order and the user paid for
	// nothing.
	sub := models.Subscription{
		UUID:             formatUint(req.PetID),
		Amount:           pkg.Price,
		Status:           "pending",
		OrderID:          orderID,
		Package:          pkg.Name,
		Date:             time.Now().Format("2006-01-02"),
		Provider:         h.provider,
		Currency:         "GEL",
		EntitlementDays:  pkg.Duration,
		GatewayReference: gatewayReference,
	}
	if err := h.db.Create(&sub).Error; err != nil {
		log.Error("checkout_persist_failed", "order_id", orderID, "error", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to record pending payment"})
		return
	}

	log.Info("checkout_created", "order_id", orderID, "provider", h.provider)
	writeJSON(w, http.StatusOK, CheckoutResponse{
		RedirectURL: redirectURL,
		OrderID:     orderID,
		Provider:    h.provider,
	})
}

// Callback handles the card-gateway webhook after payment, for both
// BOG and legacy iPay.
//
// Security model: the request body is treated as a *notification*, not
// authoritative data. We extract the order reference, look up the local
// subscription, then call the gateway's own status API with our OAuth
// token to confirm the real status. This makes the endpoint immune to
// spoofed callbacks — anyone could POST an order id + status='success'
// otherwise, and order references are guessable.
//
// BOG additionally signs callbacks (`Callback-Signature`, SHA256withRSA).
// We verify it when a public key is configured, over the RAW request
// body: BOG's docs require verifying before deserialization because
// JSON field order is part of the signed payload. A failed signature is
// rejected outright. A missing signature or unconfigured key is NOT
// treated as proof of anything — it just falls through to the
// re-fetch, which is the real gate.
//
// Idempotent: the subscription's status flip + pet activation run in a
// single transaction with `WHERE status='pending'`, so re-deliveries
// (or retries) don't double-extend the pet's expiry.
//
// @Summary Card payment callback (BOG / iPay)
// @Tags subscriptions
// @Accept json
// @Produce json
// @Param body body object true "Gateway callback data"
// @Success 200 {object} MessageResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /subscriptions/callback [post]
func (h *SubscriptionHandler) Callback(w http.ResponseWriter, r *http.Request) {
	log := middleware.RequestLogger(r)

	// Read the raw body first — signature verification must run over
	// the exact bytes received, so we cannot decode straight into a map.
	// Bounded so a hostile caller can't stream us out of memory.
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid callback data"})
		return
	}

	var payload map[string]interface{}
	if err := json.Unmarshal(raw, &payload); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid callback data"})
		return
	}

	// Order reference: iPay sends `shop_order_id` at the top level;
	// BOG wraps the payment in `body` and uses `order_id`.
	orderID, _ := payload["shop_order_id"].(string)
	if orderID == "" {
		if body, ok := payload["body"].(map[string]interface{}); ok {
			orderID, _ = body["order_id"].(string)
		}
	}
	if orderID == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "missing order_id"})
		return
	}

	// Find local payment record (must be one we created via Checkout).
	var sub models.Subscription
	if err := h.db.Where("order_id = ?", orderID).First(&sub).Error; err != nil {
		log.Warn("ipay_callback_unknown_order", "order_id", orderID)
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "order not found"})
		return
	}

	// Idempotency — already processed.
	if sub.Status != "pending" {
		log.Info("ipay_callback_already_processed", "order_id", orderID, "status", sub.Status)
		writeJSON(w, http.StatusOK, MessageResponse{Message: "already processed"})
		return
	}

	// Authoritative status comes from the gateway that created the
	// order — dispatch on the stored provider, not the current config,
	// so orders opened before a provider switch still settle.
	var (
		success bool
		transID string
	)

	switch sub.Provider {
	case providerBOG:
		if h.bogService == nil || !h.bogService.Enabled() {
			log.Error("bog_callback_service_unavailable", "order_id", orderID)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to verify order"})
			return
		}

		// Reject a present-but-invalid signature outright. Absence is
		// handled by the re-fetch below, per BOG marking the header
		// optional.
		if ok, err := h.bogService.VerifyCallbackSignature(raw, r.Header.Get("Callback-Signature")); err != nil {
			log.Warn("bog_callback_bad_signature", "order_id", orderID, "error", err)
			writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid signature"})
			return
		} else if ok {
			log.Info("bog_callback_signature_ok", "order_id", orderID)
		}

		st, err := h.bogService.GetOrderStatus(orderID)
		if err != nil {
			log.Error("bog_callback_status_fetch_failed", "order_id", orderID, "error", err)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to verify order"})
			return
		}
		switch st.Status {
		case "created", "processing", "blocked":
			// A later callback may report that the order was paid. Keep
			// it pending so that callback can still activate the pet.
			writeJSON(w, http.StatusOK, MessageResponse{Message: "payment pending"})
			return
		}
		success = st.Status == "completed"
		if success && !matchesBOGOrder(sub, st) {
			log.Warn("bog_callback_order_mismatch")
			writeJSON(w, http.StatusConflict, ErrorResponse{Error: "payment requires reconciliation"})
			return
		}

	default:
		st, err := h.ipayService.GetOrderStatus(orderID)
		if err != nil {
			log.Error("ipay_callback_status_fetch_failed", "order_id", orderID, "error", err)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to verify order"})
			return
		}
		if st.OrderID != sub.OrderID {
			log.Warn("ipay_callback_order_mismatch")
			writeJSON(w, http.StatusConflict, ErrorResponse{Error: "payment requires reconciliation"})
			return
		}
		transID = st.TransID
		switch strings.ToLower(st.Status) {
		case "success", "captured", "paid", "completed":
			success = true
			if !matchesIPayAmount(sub, st, os.Getenv("IPAY_REQUIRE_VERIFIED_AMOUNT") == "true") {
				log.Warn("ipay_callback_amount_unverified")
				writeJSON(w, http.StatusConflict, ErrorResponse{Error: "payment requires reconciliation"})
				return
			}
		case "error", "failed", "rejected", "declined", "canceled", "cancelled", "expired":
			// Confirmed terminal failure.
		default:
			writeJSON(w, http.StatusOK, MessageResponse{Message: "payment pending"})
			return
		}
	}
	if !success {
		// Conditional update — only if we still see status='pending'.
		res := h.db.Model(&models.Subscription{}).
			Where("id = ? AND status = ?", sub.ID, "pending").
			Updates(map[string]interface{}{"status": "failed", "trans_id": transID})
		if res.Error != nil {
			log.Error("ipay_callback_db_failed", "order_id", orderID, "error", res.Error)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "db error"})
			return
		}
		writeJSON(w, http.StatusOK, MessageResponse{Message: "callback processed"})
		return
	}

	duration := sub.EntitlementDays
	if duration == 0 {
		// Compatibility for pending orders created before the snapshot was introduced.
		var pkg models.Package
		if err := h.db.Where("price = ?", sub.Amount).First(&pkg).Error; err == nil {
			duration = pkg.Duration
		}
	}
	if duration <= 0 {
		log.Warn("callback_entitlement_missing")
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: "payment requires reconciliation"})
		return
	}

	expiry := time.Now().AddDate(0, 0, duration).Format("2006-01-02")

	err = h.db.Transaction(func(tx *gorm.DB) error {
		// Conditional flip — bails out if another goroutine got here first.
		res := tx.Model(&models.Subscription{}).
			Where("id = ? AND status = ?", sub.ID, "pending").
			Updates(map[string]interface{}{"status": "success", "trans_id": transID})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			// Lost the race — someone else activated this. Treat as success.
			return nil
		}

		return tx.Model(&models.Pet{}).Where("id = ?", sub.UUID).
			Updates(map[string]interface{}{
				"status": 1,
				"birth2": gorm.Expr(`CASE
					WHEN birth2 ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$' AND birth2 > ? THEN birth2
					ELSE ? END`, expiry, expiry),
			}).Error
	})
	if err != nil {
		log.Error("ipay_callback_activation_failed", "order_id", orderID, "error", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "activation failed"})
		return
	}

	log.Info("payment_callback_success", "order_id", orderID, "provider", sub.Provider, "trans_id", transID)
	writeJSON(w, http.StatusOK, MessageResponse{Message: "callback processed"})
}

// --- Apple IAP ---

// AppleVerifyRequest is the request body for verifying an Apple IAP receipt.
func matchesBOGOrder(order models.Subscription, payment *services.BOGOrderStatus) bool {
	currency := strings.TrimSpace(order.Currency)
	if currency == "" {
		currency = "GEL" // older checkout requests were also issued in GEL
	}
	expected, err := moneyMinorUnits(order.Amount)
	if err != nil {
		return false
	}
	received, err := moneyMinorUnits(payment.Amount)
	return err == nil && expected > 0 && expected == received && payment.Currency == currency &&
		payment.OrderID == order.OrderID &&
		(order.GatewayReference == "" || payment.ExternalOrder == order.GatewayReference)
}

func matchesIPayAmount(order models.Subscription, payment *services.OrderStatus, requireAmount bool) bool {
	if payment.Amount == "" && payment.Currency == "" {
		// Older authenticated iPay responses omit the price. Keep legacy
		// settlements compatible until the merchant confirms both fields.
		return !requireAmount
	}
	currency := strings.TrimSpace(order.Currency)
	if currency == "" {
		currency = "GEL"
	}
	expected, err := moneyMinorUnits(order.Amount)
	if err != nil {
		return false
	}
	received, err := moneyMinorUnits(payment.Amount)
	return err == nil && expected > 0 && expected == received && payment.Currency == currency
}

func moneyMinorUnits(amount string) (int64, error) {
	amount = strings.TrimSpace(amount)
	whole, fraction, _ := strings.Cut(amount, ".")
	fraction = strings.TrimRight(fraction, "0")
	amount = whole
	if fraction != "" {
		amount += "." + fraction
	}
	if !isMoney(amount) {
		return 0, fmt.Errorf("invalid amount")
	}
	return strconv.ParseInt(whole+fraction+strings.Repeat("0", 2-len(fraction)), 10, 64)
}

func (h *SubscriptionHandler) ApplePurchaseAccount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PetID uint `json:"pet_id" validate:"required"`
	}
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	claims := middleware.GetClaims(r)
	var token string
	err := h.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		if err := lockOwnedPet(tx, req.PetID, claims.PersonalID()); err != nil {
			return err
		}
		if err := tx.Exec(`INSERT INTO vetapp_private.apple_purchase_accounts (user_id, pet_id)
			VALUES (?, ?) ON CONFLICT (user_id, pet_id) DO NOTHING`, claims.UserID, req.PetID).Error; err != nil {
			return err
		}
		return tx.Raw(`SELECT token::text FROM vetapp_private.apple_purchase_accounts WHERE user_id = ? AND pet_id = ?`,
			claims.UserID, req.PetID).Scan(&token).Error
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "pet not found"})
		return
	}
	if err != nil || token == "" {
		writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: "purchase account unavailable"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"app_account_token": token})
}

type AppleVerifyRequest struct {
	PetID uint `json:"pet_id" validate:"required"`
	// PackageID is optional: the package is found from the receipt's
	// productId, so a purchase StoreKit re-delivers after a restart can
	// be verified without knowing what the user had selected.
	PackageID         uint   `json:"package_id"`
	SignedTransaction string `json:"signed_transaction" validate:"required"` // StoreKit 2 JWS signed transaction
}

// AppleVerifyResponse reports an activation. AlreadyProcessed means this
// transaction had activated this pet before (a retry): the app should
// finish the transaction and treat it as success.
type AppleVerifyResponse struct {
	Message          string `json:"message" validate:"required"`
	AlreadyProcessed bool   `json:"already_processed,omitempty"`
}

// AppleVerify validates an Apple IAP receipt and activates the subscription.
//
// Validation layers (defence in depth):
//
//  1. JWS signature against Apple's Root CA G3 (services.VerifyAppleJWS).
//  2. Bundle ID match — receipt must be from APPLE_BUNDLE_ID env var.
//     Without this check, a sandbox or cross-app receipt would activate
//     a real subscription.
//  3. Product ID match — receipt's productId must equal the package's
//     `apple_product_id`. Stops a user from buying the cheap pack
//     locally and sending us a different productId.
//  4. Environment — in production we reject `Sandbox` receipts.
//  5. Duplicate guard — txInfo.TransactionID already-processed.
//
// On success the receipt's expiresDate (when present) is the source of
// truth for the pet's expiry; we fall back to package duration only if
// the receipt didn't include one.
//
// @Summary Verify Apple IAP receipt
// @Tags subscriptions
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body AppleVerifyRequest true "Apple IAP receipt"
// @Success 200 {object} AppleVerifyResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /subscriptions/apple-verify [post]
func (h *SubscriptionHandler) AppleVerify(w http.ResponseWriter, r *http.Request) {
	log := middleware.RequestLogger(r)
	claims := middleware.GetClaims(r)

	var req AppleVerifyRequest
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}

	// Verify pet belongs to owner
	var pet models.Pet
	if err := h.db.First(&pet, req.PetID).Error; err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "pet not found"})
		return
	}
	if strings.TrimSpace(pet.UUID) != strings.TrimSpace(claims.LastName) {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "pet not found"})
		return
	}

	// Verify JWS signed transaction from StoreKit 2
	txInfo, err := services.VerifyAppleJWS(req.SignedTransaction)
	if err != nil {
		log.Warn("apple_verify_jws_failed", "error", err)
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid receipt"})
		return
	}

	if txInfo.RevocationDate > 0 || txInfo.TransactionID == "" || txInfo.PurchaseDate <= 0 ||
		txInfo.PurchaseDate > time.Now().Add(time.Minute).UnixMilli() {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "receipt is not eligible"})
		return
	}

	// Bundle ID check — APPLE_BUNDLE_ID is set per-environment via env var.
	// We deliberately fail-closed when unset in production: an empty
	// expected bundle would pass any receipt, defeating the check.
	expectedBundle := strings.TrimSpace(os.Getenv("APPLE_BUNDLE_ID"))
	prod := os.Getenv("RAILWAY_ENVIRONMENT") != "" || os.Getenv("ENV") == "production"
	if expectedBundle == "" {
		if prod {
			log.Error("apple_verify_misconfigured", "reason", "APPLE_BUNDLE_ID not set in production")
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "service misconfigured"})
			return
		}
		// In dev, allow but warn so the next deploy won't surprise us.
		log.Warn("apple_verify_no_bundle_check", "received", txInfo.BundleID)
	} else if txInfo.BundleID != expectedBundle {
		log.Warn("apple_verify_wrong_bundle", "expected", expectedBundle, "received", txInfo.BundleID)
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "receipt bundle mismatch"})
		return
	}

	// Reject sandbox receipts in production, except from the accounts in
	// APPLE_SANDBOX_EMAILS: App Review buys with a sandbox Apple ID while
	// using the production backend, and its purchase must go through.
	if prod && txInfo.Environment == "Sandbox" && !sandboxAllowed(claims.Email) {
		log.Warn("apple_verify_sandbox_in_prod", "transaction_id", txInfo.TransactionID)
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "sandbox receipt not accepted"})
		return
	}

	if txInfo.Environment != "Production" && txInfo.Environment != "Sandbox" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "receipt environment mismatch"})
		return
	}
	if err := services.CheckAppleRefund(h.db.WithContext(r.Context()), txInfo); err != nil {
		writeAppleRefundError(w, err)
		return
	}

	// The package is the one whose apple_product_id is the receipt's
	// productId — never the client's word, which would let a cheap
	// receipt buy an expensive package. An explicit package_id must agree.
	var pkg models.Package
	if txInfo.ProductID == "" || h.db.Where("apple_product_id = ?", txInfo.ProductID).First(&pkg).Error != nil {
		log.Warn("apple_verify_unknown_product", "product_id", txInfo.ProductID)
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "package not found"})
		return
	}
	if req.PackageID != 0 && req.PackageID != pkg.ID {
		log.Warn("apple_verify_wrong_product", "package_id", req.PackageID, "received", txInfo.ProductID)
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "receipt product mismatch"})
		return
	}

	// Duplicate guard — same transaction can't activate twice. A retry
	// for the same pet (lost response, StoreKit re-delivery) is a success
	// so the app can finish the transaction; another pet is refused.
	var existing models.Subscription
	if err := h.db.Where("order_id = ? AND provider = 'apple'", txInfo.TransactionID).First(&existing).Error; err == nil {
		if strings.TrimSpace(existing.UUID) == formatUint(req.PetID) {
			writeJSON(w, http.StatusOK, AppleVerifyResponse{Message: "subscription activated", AlreadyProcessed: true})
			return
		}
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: "transaction already used for another pet"})
		return
	}

	// Receipts from the new app must match the account and pet. Keep
	// tokenless receipts compatible until the minimum mobile release rises.
	if txInfo.AppAccountToken != "" {
		var expected string
		err := h.db.Raw(`SELECT token::text FROM vetapp_private.apple_purchase_accounts WHERE user_id = ? AND pet_id = ?`,
			claims.UserID, req.PetID).Scan(&expected).Error
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: "purchase account unavailable"})
			return
		}
		if !strings.EqualFold(txInfo.AppAccountToken, expected) {
			writeJSON(w, http.StatusConflict, ErrorResponse{Error: "receipt belongs to another purchase account"})
			return
		}
	} else if os.Getenv("APPLE_REQUIRE_ACCOUNT_TOKEN") == "true" {
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: "receipt has no purchase account"})
		return
	}

	// Pick the strongest expiry signal: receipt > package duration.
	expiry := time.UnixMilli(txInfo.PurchaseDate).UTC().AddDate(0, 0, pkg.Duration).Format("2006-01-02")
	if txInfo.ExpiresDate > 0 {
		expiry = time.UnixMilli(txInfo.ExpiresDate).UTC().Format("2006-01-02")
	}

	sub := models.Subscription{
		UUID:      formatUint(req.PetID),
		Amount:    pkg.Price,
		Status:    "success",
		OrderID:   txInfo.TransactionID,
		Date:      time.Now().Format("2006-01-02"),
		Package:   pkg.Name,
		Provider:  "apple",
		Receipt:   req.SignedTransaction,
		ProductID: txInfo.ProductID,
	}

	err = h.db.Transaction(func(tx *gorm.DB) error {
		if err := services.LockAppleTransaction(tx, txInfo); err != nil {
			return err
		}
		if err := services.CheckAppleRefund(tx, txInfo); err != nil {
			return err
		}
		if err := lockOwnedPet(tx, req.PetID, claims.PersonalID()); err != nil {
			return err
		}
		if err := tx.Create(&sub).Error; err != nil {
			return err
		}
		// A recovered receipt can arrive after support has extended access.
		// ISO date strings sort in calendar order.
		return tx.Model(&models.Pet{}).Where("id = ?", req.PetID).
			Updates(map[string]interface{}{
				"status": 1,
				"birth2": gorm.Expr(`CASE
					WHEN birth2 ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$' AND birth2 > ? THEN birth2
					ELSE ? END`, expiry, expiry),
			}).Error
	})
	if errors.Is(err, services.ErrRefundedAppleTransaction) {
		writeAppleRefundError(w, err)
		return
	}
	if err != nil && h.db.Where("order_id = ? AND provider = 'apple'", txInfo.TransactionID).First(&existing).Error == nil {
		// A simultaneous retry of this transaction won the insert.
		if strings.TrimSpace(existing.UUID) == formatUint(req.PetID) {
			writeJSON(w, http.StatusOK, AppleVerifyResponse{Message: "subscription activated", AlreadyProcessed: true})
			return
		}
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: "transaction already used for another pet"})
		return
	}
	if err != nil {
		log.Error("apple_verify_persist_failed", "transaction_id", txInfo.TransactionID, "error", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to record subscription"})
		return
	}

	log.Info("apple_verify_success", "transaction_id", txInfo.TransactionID, "pet_id", req.PetID, "expiry", expiry)
	writeJSON(w, http.StatusOK, AppleVerifyResponse{Message: "subscription activated"})
}

// Return is the page the card gateway sends the customer's browser (the
// app's WebView) to after checkout. The app watches for this path and
// then confirms the activation itself; the page is for anyone who lands
// here outside the app. Activation happens in Callback, never here.
// @Summary Card payment return page
// @Tags subscriptions
// @Produce html
// @Param status query string false "success or fail (BOG)"
// @Success 200 {string} string "HTML page"
// @Router /subscriptions/return [get]
func (h *SubscriptionHandler) Return(w http.ResponseWriter, r *http.Request) {
	msg := [3]string{"გადახდა მუშავდება. დაბრუნდით VetApp-ის აპლიკაციაში.",
		"Payment is being processed. Please return to the VetApp app.",
		"Платёж обрабатывается. Вернитесь в приложение VetApp."}
	switch r.URL.Query().Get("status") {
	case "success":
		msg = [3]string{"გადახდა მიღებულია. დაბრუნდით VetApp-ის აპლიკაციაში.",
			"Payment received. Please return to the VetApp app.",
			"Оплата получена. Вернитесь в приложение VetApp."}
	case "fail":
		msg = [3]string{"გადახდა ვერ შესრულდა.", "The payment was not completed.", "Платёж не выполнен."}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>VetApp</title></head>`+
		`<body style="font-family:system-ui,sans-serif;text-align:center;padding:48px 16px;color:#0b2545">`+
		`<h2>VetApp</h2><p>%s</p><p>%s</p><p>%s</p></body></html>`,
		html.EscapeString(msg[0]), html.EscapeString(msg[1]), html.EscapeString(msg[2]))
}

// sandboxAllowed reports whether email is in the comma-separated
// APPLE_SANDBOX_EMAILS list (the App Review demo accounts).
func sandboxAllowed(email string) bool {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return false
	}
	for _, e := range strings.Split(os.Getenv("APPLE_SANDBOX_EMAILS"), ",") {
		if strings.ToLower(strings.TrimSpace(e)) == email {
			return true
		}
	}
	return false
}
