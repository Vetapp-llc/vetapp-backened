package handlers

import (
	"errors"
	"net/http"
	"time"

	"vetapp-backend/internal/fiscal"
	"vetapp-backend/internal/middleware"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const shifts = "vetapp_private.fiscal_shifts"

func shiftPending(tx *gorm.DB, zip string) (bool, error) {
	var pending bool
	err := tx.Raw("SELECT EXISTS (SELECT FROM "+shifts+" WHERE zip=? AND finished_at IS NULL)", zip).Scan(&pending).Error
	return pending, err
}

func (h *PaymentHandler) FiscalShift(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	var req struct {
		Action string `json:"action" validate:"oneof=OpenShift CloseShift"`
	}
	if decodeAndValidate(r, &req) != nil {
		writeJSON(w, 400, ErrorResponse{Error: "invalid shift action"})
		return
	}
	err := h.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var reg register
		if err := tx.Table(registers).Clauses(clause.Locking{Strength: "UPDATE"}).Where("zip=?", claims.Zip).Take(&reg).Error; err != nil {
			return err
		}
		if !reg.online() || (req.Action == "OpenShift" && reg.Shift != 1) || (req.Action == "CloseShift" && reg.Shift != 2 && reg.Shift != 3) {
			return errRegister
		}
		c, _, err := fiscalProfile(tx, reg.Zip, claims.UserID)
		if err != nil {
			return err
		}
		if c.Name == "" {
			return errRegister
		}
		res := tx.Exec("INSERT INTO "+shifts+" (id,zip,user_id,action) SELECT gen_random_uuid()::text,?,?,? WHERE NOT EXISTS (SELECT FROM "+sales+" WHERE zip=? AND (state <> 'issued' OR refund_owner IS NOT NULL)) ON CONFLICT DO NOTHING", reg.Zip, claims.UserID, req.Action, reg.Zip)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return errRegister
		}
		return nil
	})
	if errors.Is(err, errRegister) || errors.Is(err, gorm.ErrRecordNotFound) {
		writeJSON(w, 409, ErrorResponse{Error: "check register status"})
		return
	}
	if err != nil {
		writeJSON(w, 503, ErrorResponse{Error: "shift unavailable"})
		return
	}
	writeJSON(w, 202, MessageResponse{Message: "queued"})
}

// GetDataKKT is authoritative. Never repeat a command on missing acknowledgement.
// Expire an unsent request if the workstation went offline after the click.
func dispatchShift(tx *gorm.DB, zip string, health fiscal.Health, task *fiscal.Task) error {
	var job struct {
		ID, Action string
		UserID     uint
		CreatedAt  time.Time
		SentAt     *time.Time
	}
	res := tx.Table(shifts).Where("zip=? AND finished_at IS NULL", zip).Scan(&job)
	if res.Error != nil || job.ID == "" {
		return res.Error
	}
	q := tx.Table(shifts).Where("id=?", job.ID)
	reached := (job.Action == "OpenShift" && health.SessionState == 2) || (job.Action == "CloseShift" && health.SessionState == 1)
	finish := func(ok bool) error {
		return q.Updates(map[string]any{"confirmed": ok, "finished_at": time.Now()}).Error
	}
	if reached {
		return finish(true)
	}
	if job.SentAt != nil {
		return nil
	}
	if time.Since(job.CreatedAt) > 20*time.Second || (job.Action == "OpenShift" && health.SessionState != 1) ||
		(job.Action == "CloseShift" && health.SessionState != 2 && health.SessionState != 3) {
		return finish(false)
	}
	c, _, err := fiscalProfile(tx, zip, job.UserID)
	if err != nil {
		return err
	}
	if c.Name == "" {
		return finish(false)
	}
	task.Command = job.Action
	task.IdCommand = job.ID
	task.Shift = &fiscal.Shift{Device: task.Device, Command: job.Action, IdCommand: job.ID, CashierName: c.Name, CashierVATIN: c.Inn}
	return q.Update("sent_at", time.Now()).Error
}
