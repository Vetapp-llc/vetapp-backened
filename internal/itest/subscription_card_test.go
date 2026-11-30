package itest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"vetapp-backend/internal/config"
	"vetapp-backend/internal/models"
	"vetapp-backend/internal/router"
	"vetapp-backend/internal/services"
)

func TestBOGCheckoutAndCallback(t *testing.T) {
	reset(t)
	var mode atomic.Int32
	var reference atomic.Value
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/realms/bog/protocol/openid-connect/token":
			fmt.Fprint(w, `{"access_token":"local-test","expires_in":600}`)
		case "/payments/v1/ecommerce/orders":
			var order struct {
				ID string `json:"external_order_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&order); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			reference.Store(order.ID)
			w.WriteHeader(201)
			fmt.Fprintf(w, `{"id":"order-%d","_links":{"redirect":{"href":"http://127.0.0.1/qa-bank"}}}`, mode.Load())
		case "/payments/v1/receipt/order-0", "/payments/v1/receipt/order-1", "/payments/v1/receipt/order-2":
			states := []string{"completed", "rejected", "processing", "completed", "completed", "completed"}
			state := mode.Load()
			amount, currency := "14.99", "GEL"
			if state == 4 {
				amount = "1.00"
			}
			if state == 5 {
				currency = "USD"
			}
			fmt.Fprintf(w, `{"order_id":%q,"external_order_id":%q,"order_status":{"key":%q},"purchase_units":{"transfer_amount":%q,"currency_code":%q}}`,
				strings.TrimPrefix(r.URL.Path, "/payments/v1/receipt/"), reference.Load(), states[state], amount, currency)
		default:
			t.Errorf("unexpected mock gateway path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer gateway.Close()
	cfg := &config.Config{BOGAuthURL: gateway.URL, BOGAPIURL: gateway.URL, BOGClientID: "qa", BOGSecretKey: "qa"}
	old := srv
	srv = httptest.NewServer(router.Setup(db, auth, services.NewSMSService(cfg), services.NewEmailService(cfg), services.NewIPayService(cfg), services.NewBOGService(cfg), services.NewStorageService(cfg), "bog", "http://127.0.0.1", "http://127.0.0.1"))
	defer func() { srv.Close(); srv = old }()
	must(t, db.Exec("DELETE FROM mprice").Error)
	must(t, db.Create(&models.Package{ID: 1, Name: "3m", Price: "14.99", Duration: 90}).Error)
	checkout := func(pet uint) {
		expect(t, call(t, owner, "POST", "/api/subscriptions/checkout", map[string]uint{"pet_id": pet, "package_id": 1}), http.StatusOK)
	}
	callback := func(order string) {
		expect(t, call(t, 0, "POST", "/api/subscriptions/callback", map[string]interface{}{"body": map[string]string{"order_id": order}}), http.StatusOK)
	}
	stored := func(order string) string {
		var p models.Subscription
		must(t, db.Where("order_id = ?", order).Take(&p).Error)
		return p.Status
	}
	checkout(petA)
	if stored("order-0") != "pending" {
		t.Fatal("checkout must initially be pending")
	}
	callback("order-0")
	callback("order-0")
	if stored("order-0") != "success" {
		t.Fatal("expected completed")
	}
	var pet models.Pet
	must(t, db.First(&pet, petA).Error)
	if pet.Birth2 == "" {
		t.Fatal("completed order did not activate pet")
	}
	mode.Store(1)
	checkout(petB)
	callback("order-1")
	if stored("order-1") != "failed" {
		t.Fatal("expected rejection")
	}
	pet = models.Pet{}
	must(t, db.First(&pet, petB).Error)
	if pet.Birth2 != "" {
		t.Fatal("rejection activated pet")
	}
	t.Log("Mock BOG checkout, completed activation, duplicate callback, and rejected payment verified.")

	t.Run("ProcessingMustNotPreventLaterActivation", func(t *testing.T) {
		must(t, db.Model(&models.Pet{}).Where("id = ?", petB).Update("status", 0).Error)
		mode.Store(2)
		checkout(petB)
		callback("order-2")
		interim := stored("order-2")
		for _, state := range []int32{4, 5} {
			mode.Store(state)
			expect(t, call(t, 0, "POST", "/api/subscriptions/callback", map[string]interface{}{
				"body": map[string]string{"order_id": "order-2"},
			}), http.StatusConflict)
			if stored("order-2") != "pending" {
				t.Fatal("unmatched settlement changed the order")
			}
		}
		must(t, db.Model(&models.Package{}).Where("id = ?", 1).Update("price", "19.99").Error)
		mode.Store(3)
		callback("order-2")
		final := stored("order-2")
		if interim != "pending" || final != "success" {
			t.Errorf("processing=%s, later completed=%s, want pending then success", interim, final)
		}
		var updated models.Pet
		must(t, db.First(&updated, petB).Error)
		if updated.Status != 1 || updated.Birth2 == "" {
			t.Fatal("completed order did not activate pet")
		}
	})
}
