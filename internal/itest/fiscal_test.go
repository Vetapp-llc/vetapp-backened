package itest

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"vetapp-backend/internal/fiscal"
	"vetapp-backend/internal/models"
)

func TestFiscalCheckout(t *testing.T) {
	reset(t)
	const token = "fixture-only-no-actual-agent-token"
	const fn = "9999078900002838"
	const endpoint = "/api/payments/fiscal"
	pet := fmt.Sprint(petA)
	must(t, db.Exec("INSERT INTO vetapp_private.registers(zip,token_hash,serial,inn,tax_system,vat) VALUES (?,?, 'device','1234567890',2,22)", clinicA, fmt.Sprintf("%x", sha256.Sum256([]byte(token)))).Error)
	t.Cleanup(func() { db.Exec("TRUNCATE vetapp_private.registers CASCADE") })
	must(t, db.Exec("INSERT INTO vetapp_private.cashiers VALUES (?,?, 'Кассир Иванов','123456789012')", clinicA, vetA).Error)
	must(t, db.Exec("INSERT INTO vetapp_private.fiscal_services VALUES (?,101,'Осмотр')", clinicA).Error)
	p := insertProc(t, models.Procedure{UUID: pet, TP: 101, SK: clinicA, Phone: "0", Price: "100.05"})
	other := insertProc(t, models.Procedure{UUID: pet, TP: 101, SK: clinicB, Phone: "0", Price: "100.05"})
	body := map[string]any{"pet": pet, "procedure_ids": []uint{p.ID}, "cash": 4000, "card": 5004, "discount": 10, "received": true}
	pay := func(user uint, key string) resp {
		return callWithHeader(t, user, "POST", endpoint, body, "Idempotency-Key", key)
	}
	expect(t, pay(vetA, "one"), 409)
	expect(t, call(t, vetA, "POST", "/api/payments/record", map[string]any{"uuid": pet, "method": "cash", "amount": "100.05"}), 409)
	expect(t, call(t, vetA, "POST", "/api/fiscal/poll", nil), 401)
	status := func(user uint) string {
		r := call(t, user, "GET", endpoint+"?pet="+pet, nil)
		expect(t, r, 200)
		if strings.Contains(string(r.Body), "123456789012") {
			t.Fatal("cashier INN exposed")
		}
		return string(r.Body)
	}
	check := func(substr string) {
		t.Helper()
		if s := status(vetA); !strings.Contains(s, substr) {
			t.Fatalf("wanted %s in %s", substr, s)
		}
	}
	health := fiscal.Health{Device: fiscal.Device{Serial: "device", INN: "1234567890"}, FnNumber: fn, SessionState: 3}
	poll := func(result *fiscal.Result) fiscal.Task {
		r := callWithHeader(t, 0, "POST", "/api/fiscal/poll", fiscal.Poll{Refunds: true, Health: health, Result: result}, "Authorization", "Bearer "+token)
		expect(t, r, 200)
		var task fiscal.Task
		r.json(t, &task)
		return task
	}
	poll(nil)
	expect(t, pay(vetA, "one"), 409)
	shift := func(action string) resp {
		return call(t, vetA, "POST", endpoint+"/shift", map[string]string{"action": action})
	}
	expect(t, shift("OpenShift"), 409)
	expect(t, shift("CloseShift"), 202)
	expect(t, shift("CloseShift"), 409)
	if task := poll(nil); task.Command != "CloseShift" || task.Shift == nil {
		t.Fatal("shift not sent")
	}
	if task := poll(nil); task.Command != "" {
		t.Fatal("duplicate shift command")
	}
	health.SessionState = 1
	poll(nil)
	expect(t, shift("OpenShift"), 202)
	if task := poll(nil); task.Command != "OpenShift" {
		t.Fatal("opening shift")
	}
	health.SessionState = 2
	poll(nil)
	expect(t, pay(vetA2, "one"), 409)
	must(t, db.Exec(`INSERT INTO vetapp_private.team(zip,vet_id,profile) VALUES(?,?,?::jsonb)`, clinicA, vetA2, `{"shifts":[{"branch":"North"},{"branch":"South"}]}`).Error)
	must(t, db.Model(&p).Update("vetapp_branch", "South").Error)
	expect(t, callWithHeaders(t, vetA, "POST", endpoint, body, map[string]string{"X-Vetapp-Branch": "North", "Idempotency-Key": "cross-branch"}), 409)
	body["procedure_ids"] = []uint{other.ID}
	expect(t, pay(vetA, "one"), 409)
	body["procedure_ids"] = []uint{p.ID}
	body["card"] = 5005
	expect(t, pay(vetA, "one"), 409)
	body["card"] = 5004
	expect(t, pay(vetA, "one"), 200)
	expect(t, pay(vetA, "one"), 200)
	body["cash"] = 1
	expect(t, pay(vetA, "one"), 409)
	body["cash"] = 4000
	check(`"state":"queued"`)
	expect(t, shift("CloseShift"), 409)
	if strings.Contains(status(vetB), fn) {
		t.Fatal("cross-clinic receipt leak")
	}
	task := poll(nil)
	if task.Command != "RegisterCheck" || task.Sale == nil || task.Sale.PayByProcessing || task.Sale.CheckStrings[0].Register.Amount.String() != "90.04" || task.Sale.CheckStrings[0].Register.SignCalculationObject != 4 {
		t.Fatalf("bad task: %+v", task)
	}
	if next := poll(nil); next.Command != "GetRezult" || next.IdCommand != task.IdCommand || next.Sale != nil {
		t.Fatalf("replayed sale: %+v", next)
	}
	check(`"state":"checking"`)
	code := 1
	result := &fiscal.Result{Status: &code, IdCommand: task.IdCommand, Command: "RegisterCheck", CheckNumber: 3, Cash: "40", ElectronicPayment: "50.04"}
	poll(result)
	check(`"state":"checking"`)
	code = 0
	result.QRCode = "t=20261213T100000&s=90.03&fn=" + fn + "&i=3&fp=123456&n=1"
	poll(result)
	check(`"state":"review"`)
	result.QRCode = strings.Replace(result.QRCode, "90.03", "90.04", 1)
	poll(result)
	check(`"signature":"123456"`)
	check(`"state":"issued"`)
	expect(t, pay(vetA, "two"), 409)
	if poll(result).Command != "" {
		t.Fatal("reissued completed sale")
	}
	refund := func(user uint, action, reservation string) resp {
		return call(t, user, "POST", endpoint+"/refund", map[string]any{"sale": task.IdCommand, "action": action, "reservation": reservation, "returned": action == "confirm"})
	}
	reservation := func() string {
		var summary struct {
			Receipts []struct{ Reservation string }
		}
		must(t, json.Unmarshal([]byte(status(vetA)), &summary))
		return summary.Receipts[0].Reservation
	}
	expect(t, refund(vetA, "reserve", ""), 409)
	must(t, db.Exec("UPDATE vetapp_private.cashiers SET can_refund=true WHERE zip=?", clinicA).Error)
	must(t, db.Exec("INSERT INTO vetapp_private.cashiers VALUES (?,?,'Кассир Петров','123456789011',true)", clinicA, vetA2).Error)
	expect(t, refund(vetB, "reserve", ""), 409)
	expect(t, refund(vetA, "reserve", ""), 200)
	hold := reservation()
	if len(hold) != 40 || hold != reservation() || strings.Contains(status(vetA2), hold) {
		t.Fatal("invalid reservation access")
	}
	expect(t, shift("CloseShift"), 409)
	expect(t, refund(vetA2, "reserve", ""), 409)
	expect(t, refund(vetA2, "confirm", hold), 409)
	expect(t, refund(vetA, "cancel", hold), 200)
	expect(t, refund(vetA, "reserve", ""), 200)
	expect(t, refund(vetA, "confirm", hold), 409)
	hold = reservation()
	expect(t, refund(vetA, "confirm", hold), 200)
	expect(t, refund(vetA, "confirm", hold), 200)
	expect(t, refund(vetA2, "reserve", ""), 409)
	ret := poll(nil)
	if ret.Sale == nil || ret.Sale.TypeCheck != 1 || ret.Sale.IdCommand != hold || ret.Sale.PayByProcessing || ret.Sale.Cash != task.Sale.Cash || ret.Sale.ElectronicPayment != task.Sale.ElectronicPayment || ret.Sale.CheckStrings[0] != task.Sale.CheckStrings[0] {
		t.Fatal("wrong refund receipt")
	}
	if next := poll(nil); next.Command != "GetRezult" || next.IdCommand != hold {
		t.Fatal("repeated refund")
	}
	result.IdCommand = hold
	result.CheckNumber = 4
	result.QRCode = strings.Replace(result.QRCode, "i=3", "i=4", 1)
	poll(result)
	check(`"refund_state":"review"`)
	result.QRCode = strings.Replace(result.QRCode, "n=1", "n=2", 1)
	poll(result)
	check(`"refund_state":"issued"`)
	check(`"original_document":"3"`)
	expect(t, refund(vetA, "reserve", ""), 409)
	expect(t, pay(vetA, "after-refund"), 409)
	var settled models.Procedure
	must(t, db.First(&settled, p.ID).Error)
	if settled.Phone != "1" || settled.Company != "RUB-refunded" {
		t.Fatal("wrong refunded procedure status")
	}
	var count int64
	must(t, db.Model(&models.Payment{}).Count(&count).Error)
	if count != 0 {
		t.Fatal("RUB in GEL ledger")
	}
}
