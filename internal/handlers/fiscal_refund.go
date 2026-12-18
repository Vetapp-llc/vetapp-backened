package handlers

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"

	"vetapp-backend/internal/fiscal"
	"vetapp-backend/internal/middleware"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Reserve before returning any money on the external terminal. A reservation
// survives refresh and blocks other cashiers until confirmed or cancelled.
func (h *PaymentHandler) FiscalRefund(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	var req struct {
		Sale        string `json:"sale" validate:"required,len=40,hexadecimal"`
		Action      string `json:"action" validate:"oneof=reserve cancel confirm"`
		Reservation string `json:"reservation" validate:"omitempty,len=40,hexadecimal"`
		Returned    bool   `json:"returned"`
	}
	if decodeAndValidate(r, &req) != nil || req.Returned != (req.Action == "confirm") || (req.Action == "reserve") != (req.Reservation == "") {
		writeJSON(w, 400, ErrorResponse{Error: "invalid refund request"})
		return
	}
	err := h.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var reg register
		if err := tx.Table(registers).Clauses(clause.Locking{Strength: "UPDATE"}).Where("zip=?", claims.Zip).Take(&reg).Error; err != nil {
			return err
		}
		var c cashier
		if err := tx.Table("vetapp_private.cashiers").Where("zip=? AND user_id=? AND can_refund", reg.Zip, claims.UserID).Take(&c).Error; err != nil {
			return err
		}
		var original struct {
			Payload     []byte
			RefundOwner uint
			Reservation string
		}
		if err := tx.Table(sales).Where("zip=? AND id=? AND state='issued' AND refund_of IS NULL AND (?='' OR branch='' OR branch=?)", reg.Zip, req.Sale, branchOf(r), branchOf(r)).Take(&original).Error; err != nil {
			return err
		}
		var prior struct {
			ID        string
			CashierID uint
		}
		if err := tx.Table(sales).Where("zip=? AND refund_of=?", reg.Zip, req.Sale).Scan(&prior).Error; err != nil {
			return err
		}
		if prior.ID != "" {
			if req.Action == "confirm" && prior.ID == req.Reservation && prior.CashierID == claims.UserID {
				return nil
			}
			return errRegister
		}
		release := func() error {
			return tx.Table(sales).Where("zip=? AND id=?", reg.Zip, req.Sale).Updates(map[string]any{"refund_owner": nil, "reservation": nil}).Error
		}
		if req.Action != "reserve" {
			if original.RefundOwner != claims.UserID || req.Reservation != original.Reservation {
				return errRegister
			}
			if req.Action == "cancel" {
				return release()
			}
		}
		var receipt fiscal.Receipt
		if err := json.Unmarshal(original.Payload, &receipt); err != nil {
			return err
		}
		if receipt.Device != (fiscal.Device{Serial: reg.Serial, INN: reg.Inn}) || receipt.TypeCheck != 0 || receipt.PayByProcessing || receipt.IdCommand != req.Sale {
			return errRegister
		}
		if req.Action == "reserve" {
			if !reg.RefundAgent || !reg.online() || reg.Shift != 2 || reg.Fn == "" {
				return errRegister
			}
			pending, err := shiftPending(tx, reg.Zip)
			if err != nil {
				return err
			}
			var n int64
			if err := tx.Table(sales).Where("zip=? AND (state <> 'issued' OR refund_owner IS NOT NULL)", reg.Zip).Count(&n).Error; err != nil {
				return err
			}
			if pending || n > 0 {
				return errRegister
			}
			nonce := make([]byte, 20)
			if _, err := rand.Read(nonce); err != nil {
				return err
			}
			return tx.Table(sales).Where("zip=? AND id=?", reg.Zip, req.Sale).Updates(map[string]any{"refund_owner": claims.UserID, "reservation": hex.EncodeToString(nonce)}).Error
		}
		// Record a completed manual payout even if connectivity dropped after
		// reservation. The agent only dispatches with an open shift and matching FN.
		receipt.IdCommand = req.Reservation
		receipt.TypeCheck = 1
		receipt.CashierName = c.Name
		receipt.CashierVATIN = c.Inn
		payload, err := json.Marshal(receipt)
		if err != nil {
			return err
		}
		if err := release(); err != nil {
			return err
		}
		// The service remains settled and immutable. Returning the payment
		// must not create a new unpaid item.
		if err := tx.Exec(`UPDATE vaccination SET company='RUB-refunded'
          WHERE sk=? AND phone='1' AND id IN (
            SELECT jsonb_array_elements_text(procedure_ids)::bigint FROM `+sales+` WHERE zip=? AND id=?
          )`, reg.Zip, reg.Zip, req.Sale).Error; err != nil {
			return err
		}
		return tx.Exec("INSERT INTO "+sales+`
   (id,zip,pet,cashier_id,request_key,cash,card,discount,procedure_ids,payload,fn,state,refund_of,branch)
   SELECT ?,zip,pet,?,?,cash,card,discount,procedure_ids,?::jsonb,?,'queued',id,branch FROM `+sales+`
   WHERE zip=? AND id=?`, req.Reservation, claims.UserID, "return-"+req.Reservation, string(payload), reg.Fn, reg.Zip, req.Sale).Error
	})
	switch {
	case err == nil:
		writeJSON(w, 200, MessageResponse{Message: "ok"})
	case errors.Is(err, errRegister), errors.Is(err, gorm.ErrRecordNotFound):
		writeJSON(w, 409, ErrorResponse{Error: "check receipt and cashier access"})
	default:
		writeJSON(w, 503, ErrorResponse{Error: "refund unavailable"})
	}
}
