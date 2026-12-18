package handlers

import (
	"encoding/json"
	"github.com/go-chi/chi/v5"
	"net/http"
	"strconv"
	"strings"
	"vetapp-backend/internal/middleware"
)

func (h *StaffHandler) Ledger(w http.ResponseWriter, r *http.Request) {
	c := middleware.GetClaims(r)
	b := branchOf(r)
	w.Header().Set("Cache-Control", "no-store")
	if c.Zip == "" {
		writeJSON(w, 403, ErrorResponse{Error: "clinic required"})
		return
	}
	bad := func() { writeJSON(w, 400, ErrorResponse{Error: "invalid expense or dates"}) }
	fail := func() { writeJSON(w, 500, ErrorResponse{Error: "could not access records"}) }
	if r.Method == "GET" {
		from, to := r.URL.Query().Get("from"), r.URL.Query().Get("to")
		if !isISODate(from) || !isISODate(to) || from > to {
			bad()
			return
		}
		if strings.HasSuffix(r.URL.Path, "/reminders") {
			rows := []struct {
				ID          uint   `json:"id"`
				Pet         string `json:"pet"`
				Day         string `json:"day"`
				Description string `json:"description"`
				Name        string `json:"name"`
			}{}
			if h.db.Raw(`SELECT v.id,v.uuid AS pet,v.date2 AS day,v.tpname AS description,p.name FROM vaccination v JOIN pets p ON p.id::text=v.uuid WHERE v.sk=? AND (?='' OR v.vetapp_branch='' OR v.vetapp_branch=?) AND v.date2 BETWEEN ? AND ? ORDER BY v.date2,v.id`, c.Zip, branchOf(r), branchOf(r), from, to).Scan(&rows).Error != nil {
				fail()
				return
			}
			writeJSON(w, 200, rows)
			return
		}
		rows := []struct {
			ID          uint   `json:"id"`
			Branch      string `json:"branch"`
			Day         string `json:"day"`
			Description string `json:"description"`
			Amount      int64  `json:"amount"`
		}{}
		if h.db.Raw("SELECT id,branch,to_char(day,'YYYY-MM-DD') AS day,description,amount FROM vetapp_private.expenses WHERE zip=? AND (?='' OR branch=?) AND day BETWEEN ? AND ? ORDER BY day DESC,id DESC", c.Zip, b, b, from, to).Scan(&rows).Error != nil {
			fail()
			return
		}
		writeJSON(w, 200, rows)
		return
	}
	if r.Method == "DELETE" {
		id, err := strconv.ParseUint(chi.URLParam(r, "id"), 10, 63)
		if err != nil {
			bad()
			return
		}
		res := h.db.Exec("DELETE FROM vetapp_private.expenses WHERE zip=? AND (?='' OR branch=?) AND id=?", c.Zip, b, b, id)
		if res.Error != nil {
			fail()
			return
		}
		if res.RowsAffected == 0 {
			writeJSON(w, 404, ErrorResponse{Error: "expense unavailable"})
			return
		}
		w.WriteHeader(204)
		return
	}
	var item struct{ Day, Description, Amount string }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&item) != nil || !isISODate(item.Day) || strings.TrimSpace(item.Description) == "" || len(item.Description) > 1000 || len(item.Amount) > 14 || !isMoney(item.Amount) || moneyCents(item.Amount) <= 0 {
		bad()
		return
	}
	if h.db.Exec("INSERT INTO vetapp_private.expenses(zip,branch,member,day,description,amount) VALUES(?,?,?,?,?,?)", c.Zip, b, c.UserID, item.Day, strings.TrimSpace(item.Description), moneyCents(item.Amount)).Error != nil {
		fail()
		return
	}
	writeJSON(w, 201, MessageResponse{Message: "ok"})
}
