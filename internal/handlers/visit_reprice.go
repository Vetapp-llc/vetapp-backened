package handlers

import (
	"encoding/json"
	"errors"
	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"net/http"
	"slices"
	"vetapp-backend/internal/models"
)

// A partially saved visit can be resumed. Lock the same row as checkout,
// require the previous snapshot and never accept a replacement service fee.
func (h *ProcedureHandler) ReplaceLines(w http.ResponseWriter, r *http.Request) {
	p, ok := h.findOwnProcedure(r, chi.URLParam(r, "id"))
	if !ok {
		writeJSON(w, 404, ErrorResponse{Error: "procedure not found"})
		return
	}
	var input struct {
		VisitKey string             `json:"visitKey"`
		Base     string             `json:"base"`
		Previous []models.VisitLine `json:"previous"`
		Lines    []models.VisitLine `json:"lines"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&input) != nil || input.VisitKey == "" || !isMoney(input.Base) {
		writeJSON(w, 400, ErrorResponse{Error: "invalid visit"})
		return
	}
	stale := errors.New("visit changed or already closed")
	err := h.db.Transaction(func(tx *gorm.DB) error {
		var row models.Procedure
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND sk=? AND phone='0' AND vetapp_branch=?", p.ID, p.SK, p.Branch).First(&row).Error; err != nil {
			return err
		}
		var data string
		if err := tx.Raw("SELECT lines::text FROM vetapp_private.visit_lines WHERE procedure_id=? AND visit_key=? AND NOT EXISTS(SELECT 1 FROM vetapp_private.visit_completion WHERE procedure_id=?)", p.ID, input.VisitKey, p.ID).Scan(&data).Error; err != nil {
			return err
		}
		var current []models.VisitLine
		if data == "" || json.Unmarshal([]byte(data), &current) != nil {
			return stale
		}
		expected := moneyCents(input.Base)
		for _, line := range current {
			if !line.Excluded {
				expected += lineCents(line)
			}
		}
		if expected != moneyCents(row.Price) {
			return stale
		}
		if slices.Equal(current, input.Lines) {
			return nil
		}
		if !slices.Equal(current, input.Previous) {
			return stale
		}
		row.Price = input.Base
		if err := priceVisit(tx, &row, CreateProcedureRequest{VisitKey: input.VisitKey, Price: input.Base, Lines: input.Lines}); err != nil {
			return err
		}
		row.Lines = current
		if err := syncStock(tx, row, "lines", stockLines(input.Lines), true); err != nil {
			return err
		}
		if err := tx.Model(&row).Update("price", row.Price).Error; err != nil {
			return err
		}
		payload, err := json.Marshal(input.Lines)
		if err != nil {
			return err
		}
		return tx.Exec("UPDATE vetapp_private.visit_lines SET lines=?::jsonb WHERE procedure_id=?", string(payload), row.ID).Error
	})
	var invalid badRequestError
	if errors.As(err, &invalid) {
		writeJSON(w, 400, ErrorResponse{Error: err.Error()})
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, stale) {
		writeJSON(w, 409, ErrorResponse{Error: stale.Error()})
		return
	}
	if err != nil {
		writeJSON(w, 500, ErrorResponse{Error: "could not save visit items"})
		return
	}
	writeJSON(w, 200, MessageResponse{Message: "ok"})
}
