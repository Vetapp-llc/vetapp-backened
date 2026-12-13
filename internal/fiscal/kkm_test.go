package fiscal

import "testing"

func TestDiscountCumulative(t *testing.T) {
	var r Receipt
	if !r.AddService("A", 1005, 0, 10, 22) || !r.AddService("B", 1005, 1005, 10, 22) {
		t.Fatal("service")
	}
	if r.CheckStrings[0].Register.Amount != "9.04" || r.CheckStrings[1].Register.Amount != "9.05" {
		t.Fatal("rounding drift")
	}
	if r.AddService("", 200, 0, 10, 22) || r.AddService("A", 1, 0, 99, 22) {
		t.Fatal("invalid line accepted")
	}
}
func TestReceiptProof(t *testing.T) {
	status := 0
	const qr = "t=20261213T115509&fn=9999078900002838&i=4&s=10.00&n=1&fp=123"
	r := Result{Status: &status, Command: "RegisterCheck", IdCommand: "id", QRCode: qr, Cash: "0", ElectronicPayment: "10.0", CheckNumber: 4}
	valid := func(r Result) bool { _, _, ok := r.Proof("id", "9999078900002838", 0, 1000, false); return ok }
	if !valid(r) {
		t.Fatal("valid receipt")
	}
	for _, change := range []func(*Result){
		func(x *Result) { x.Status = nil }, func(x *Result) { x.Error = "error" }, func(x *Result) { x.CheckNumber = 5 },
		func(x *Result) { x.IdCommand = "other" }, func(x *Result) { x.QRCode += "&s=10.00" }, func(x *Result) { x.Cash = "1" }, func(x *Result) { x.ElectronicPayment = "9.99" }, func(x *Result) { x.QRCode = "" }, func(x *Result) { x.Command = "CloseShift" },
	} {
		invalid := r
		change(&invalid)
		if valid(invalid) {
			t.Fatal("accepted invalid proof")
		}
	}
}
