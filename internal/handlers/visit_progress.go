package handlers

import (
	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
	"net/http"
	"time"
	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"
)

// Finish and enqueue together. The unique procedure key also protects a retry
// after the client loses the response. Completion never changes paid status.
func (h *ProcedureHandler) Finish(w http.ResponseWriter, r *http.Request) {
	p, ok := h.findOwnProcedure(r, chi.URLParam(r, "id"))
	if !ok || (branchOf(r) != "" && p.Branch != "" && p.Branch != branchOf(r)) {
		writeJSON(w, 404, ErrorResponse{Error: "procedure not found"})
		return
	}
	err := h.db.Transaction(func(tx *gorm.DB) error {
		var rows []models.Procedure
		// Resolve the group from the stored visit, never from client-supplied IDs.
		if err := tx.Raw(`SELECT v.* FROM vaccination v
            JOIN vaccination anchor ON anchor.id=? AND anchor.sk=v.sk AND anchor.uuid=v.uuid AND anchor.vetapp_branch=v.vetapp_branch
            LEFT JOIN vetapp_private.visit_lines l ON l.procedure_id=v.id
            LEFT JOIN vetapp_private.visit_lines origin ON origin.procedure_id=anchor.id
            WHERE v.sk=? AND (v.id=anchor.id OR (origin.visit_key<>'' AND origin.visit_key=l.visit_key))
            ORDER BY v.id FOR UPDATE OF v`, p.ID, p.SK).Scan(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return gorm.ErrRecordNotFound
		}
		var notify *models.Procedure
		for _, locked := range rows {
			q := tx.Exec("INSERT INTO vetapp_private.visit_completion(procedure_id,member) VALUES(?,?) ON CONFLICT DO NOTHING", locked.ID, middleware.GetClaims(r).UserID)
			if q.Error != nil {
				return q.Error
			}
			if q.RowsAffected > 0 && locked.Phone == "0" && moneyCents(locked.Price) > 0 {
				notify = &locked
			}
		}
		if notify == nil {
			return nil
		}
		return tx.Exec("INSERT INTO vetapp_private.alerts(zip,kind,pet,vet,branch,procedure_id) VALUES(?,'checkout',?,?,?,?)", notify.SK, notify.UUID, notify.VetName, notify.Branch, notify.ID).Error
	})
	if err != nil {
		writeJSON(w, 500, ErrorResponse{Error: "could not finish visit"})
		return
	}
	writeJSON(w, 200, MessageResponse{Message: "ok"})
}

// A visit is opened explicitly by its assigned vet. A second appointment for
// the same pet today must still trigger its own overdue notification.
func (h *AppointmentHandler) StartVisit(w http.ResponseWriter, r *http.Request) {
	a, ok := h.findOwn(r)
	if !ok || a.UUID == "" {
		writeJSON(w, 404, ErrorResponse{Error: "appointment not found"})
		return
	}
	id := middleware.GetClaims(r).UserID
	if a.VetName != formatUint(id) {
		writeJSON(w, 403, ErrorResponse{Error: "assigned vet required"})
		return
	}
	if a.Date != time.Now().In(georgia).Format("2006-01-02") {
		writeJSON(w, 409, ErrorResponse{Error: "appointment is not today"})
		return
	}
	q := h.db.Exec(`INSERT INTO vetapp_private.visit_start(appointment,member,day,slot,vet,pet)
 VALUES(?,?,?,?,?,?) ON CONFLICT(appointment) DO UPDATE SET member=excluded.member,day=excluded.day,slot=excluded.slot,vet=excluded.vet,pet=excluded.pet,started_at=now()
 WHERE (visit_start.day,visit_start.slot,visit_start.vet,visit_start.pet) IS DISTINCT FROM (excluded.day,excluded.slot,excluded.vet,excluded.pet)`, a.ID, id, a.Date, a.Time, a.VetName, a.UUID)
	if q.Error != nil {
		writeJSON(w, 500, ErrorResponse{Error: "could not open visit"})
		return
	}
	writeJSON(w, 200, MessageResponse{Message: "ok"})
}
