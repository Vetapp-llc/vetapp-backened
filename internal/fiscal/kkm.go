// Package fiscal describes the small subset of KKMServer supported by the clinic agent.
package fiscal

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type Device struct {
	Serial string `json:"KktNumber"`
	INN    string `json:"InnKkm"`
}

type Line struct {
	Name                                              string
	Quantity                                          int
	Price, Amount                                     json.Number
	Tax, SignMethodCalculation, SignCalculationObject int
}
type Item struct{ Register Line }
type Receipt struct {
	Device
	Command, IdCommand                       string
	IsFiscalCheck, NotPrint, PayByProcessing bool
	TypeCheck                                int
	CashierName, CashierVATIN, TaxVariant    string
	Cash, ElectronicPayment                  json.Number
	CheckStrings                             []Item
}

func Rubles(kopecks int64) json.Number {
	return json.Number(fmt.Sprintf("%d.%02d", kopecks/100, kopecks%100))
}

// Round the cumulative discount, then take the difference for each line.
// This keeps the printed total equal to the payment, even for odd kopecks.
func (r *Receipt) AddService(name string, price, previous int64, discount, vat int) bool {
	reduction := func(n int64) int64 { return (n*int64(discount) + 50) / 100 }
	amount := price - (reduction(previous+price) - reduction(previous))
	if amount <= 0 || strings.TrimSpace(name) == "" {
		return false
	}
	r.CheckStrings = append(r.CheckStrings, Item{Line{name, 1, Rubles(price), Rubles(amount), vat, 4, 4}})
	return true
}

type Health struct {
	Device
	FnNumber     string
	SessionState int
}
type Result struct {
	Status                            *int
	Command, IdCommand, QRCode, Error string
	CheckNumber                       int64
	Cash, ElectronicPayment           json.Number
}
type Poll struct {
	Refunds bool
	Health  Health
	Result  *Result
}
type Shift struct {
	Device
	Command, IdCommand, CashierName, CashierVATIN string
	NotPrint                                      bool
}
type Task struct {
	Shift *Shift `json:",omitempty"`
	Device
	Command, IdCommand string
	Sale               *Receipt `json:",omitempty"`
}

var digits = regexp.MustCompile(`^[0-9]+$`)

func matches(s string, n int64) bool {
	whole, part, _ := strings.Cut(s, ".")
	return digits.MatchString(whole) && len(part) <= 2 && whole+"."+(part + "00")[:2] == Rubles(n).String()
}

// KKMServer exposes fiscal identifiers in QRCode, not a guaranteed FiscalSign field.
func (r Result) Proof(id, fn string, cash, card int64, refund bool) (document, signature string, ok bool) {
	if r.Status == nil || *r.Status != 0 || r.Error != "" || r.IdCommand != id || r.Command != "RegisterCheck" || r.CheckNumber <= 0 ||
		!matches(r.Cash.String(), cash) || !matches(r.ElectronicPayment.String(), card) {
		return
	}
	q, err := url.ParseQuery(r.QRCode)
	if err != nil {
		return
	}
	for _, key := range []string{"fn", "i", "fp", "s", "n", "t"} {
		if len(q[key]) != 1 || q.Get(key) == "" {
			return
		}
	}
	kind := "1"
	if refund {
		kind = "2"
	}
	if q.Get("fn") != fn || q.Get("n") != kind || !matches(q.Get("s"), cash+card) ||
		q.Get("i") != strconv.FormatInt(r.CheckNumber, 10) || !digits.MatchString(q.Get("fp")) || len(q.Get("fp")) > 10 {
		return
	}
	return q.Get("i"), q.Get("fp"), true
}
