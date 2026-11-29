package itest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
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
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/realms/bog/protocol/openid-connect/token":
			fmt.Fprint(w, `{"access_token":"local-test","expires_in":600}`)
		case "/payments/v1/ecommerce/orders":
			w.WriteHeader(201)
			fmt.Fprintf(w, `{"id":"order-%d","_links":{"redirect":{"href":"http://127.0.0.1/qa-bank"}}}`, mode.Load())
		case "/payments/v1/receipt/order-0", "/payments/v1/receipt/order-1", "/payments/v1/receipt/order-2":
			states := []string{"completed", "rejected", "processing", "completed"}
			fmt.Fprintf(w, `{"order_status":{"key":"%s"}}`, states[mode.Load()])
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
