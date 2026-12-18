package handlers

import (
	"encoding/json"
	"github.com/go-chi/chi/v5"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"vetapp-backend/internal/middleware"
)

type templateData struct {
	Notes   []string   `json:"notes"`
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
	Prices  []uint     `json:"prices"`
}
type templateInput struct {
	Name    string       `json:"name"`
	Kind    string       `json:"kind"`
	Species string       `json:"species"`
	Shared  bool         `json:"shared"`
	Data    templateData `json:"data"`
}
type templateResult struct {
	templateInput
	ID       uint `json:"id"`
	Mine     bool `json:"mine"`
	Editable bool `json:"editable"`
}

func (v templateInput) valid() bool {
	if v.Name == "" || len(v.Name) > 500 || !slices.Contains([]string{"all", "dog", "cat", "other"}, v.Species) {
		return false
	}
	d := v.Data
	switch v.Kind {
	case "diagnosis":
		return len(d.Notes) == 3 && strings.TrimSpace(strings.Join(d.Notes, "")) != ""
	case "procedure":
		return len(d.Prices) > 0 && len(d.Prices) <= 100
	case "lab", "test":
		if len(d.Columns) < 2 || len(d.Columns) > 40 || len(d.Rows) == 0 || len(d.Rows) > 500 || len(d.Prices) > 1 {
			return false
		}
		for _, r := range d.Rows {
			if len(r) != len(d.Columns) {
				return false
			}
		}
		return true
	}
	return false
}

const templatesTable = "vetapp_private.templates"

func (h *PriceHandler) Templates(w http.ResponseWriter, r *http.Request) {
	clinic, ok := resolveClinic(w, r)
	if !ok {
		return
	}
	if clinic == "" {
		writeJSON(w, 400, ErrorResponse{Error: "clinic required"})
		return
	}
	uid := middleware.GetClaims(r).UserID
	role, err := clinicRole(h.db, uid, clinic)
	fail := func() { writeJSON(w, 500, ErrorResponse{Error: "could not access templates"}) }
	if err != nil {
		fail()
		return
	}
	owner := role == clinicRoleOwner || isAdmin(r)
	q := h.db.Table(templatesTable).Where("zip = ?", clinic)
	if r.Method == "GET" {
		if !owner {
			q = q.Where("(shared OR author = ?)", uid)
		}
		var rows []struct {
			ID, Author                   uint
			Name, Kind, Species, Payload string
			Shared                       bool
		}
		if q.Order("name, id").Find(&rows).Error != nil {
			fail()
			return
		}
		result := []templateResult{}
		for _, row := range rows {
			v := templateResult{ID: row.ID, Mine: row.Author == uid, Editable: owner || row.Author == uid}
			v.Name, v.Kind, v.Species, v.Shared = row.Name, row.Kind, row.Species, row.Shared
			if json.Unmarshal([]byte(row.Payload), &v.Data) != nil {
				fail()
				return
			}
			if v.Data.Notes == nil {
				v.Data.Notes = []string{}
			}
			if v.Data.Columns == nil {
				v.Data.Columns = []string{}
			}
			if v.Data.Rows == nil {
				v.Data.Rows = [][]string{}
			}
			if v.Data.Prices == nil {
				v.Data.Prices = []uint{}
			}
			result = append(result, v)
		}
		writeJSON(w, 200, result)
		return
	}
	if r.Method != "POST" {
		id, e := strconv.ParseUint(chi.URLParam(r, "id"), 10, 63)
		if e != nil {
			writeJSON(w, 400, ErrorResponse{Error: "invalid template"})
			return
		}
		q = q.Where("id = ?", id)
		if !owner {
			q = q.Where("author = ?", uid)
		}
	}
	if r.Method == "DELETE" {
		q = q.Delete(map[string]any{})
	} else {
		var v templateInput
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&v) != nil {
			writeJSON(w, 400, ErrorResponse{Error: "invalid template"})
			return
		}
		v.Name = strings.TrimSpace(v.Name)
		if !v.valid() {
			writeJSON(w, 400, ErrorResponse{Error: "invalid template fields"})
			return
		}
		if len(v.Data.Prices) > 0 {
			var count int64
			if h.db.Table("prices").Where("zip = ? AND id IN ?", clinic, v.Data.Prices).Count(&count).Error != nil {
				fail()
				return
			}
			unique := map[uint]bool{}
			for _, id := range v.Data.Prices {
				unique[id] = true
			}
			if int(count) != len(unique) {
				writeJSON(w, 400, ErrorResponse{Error: "invalid price list selection"})
				return
			}
		}
		payload, _ := json.Marshal(v.Data)
		fields := map[string]any{"name": v.Name, "kind": v.Kind, "species": v.Species, "shared": v.Shared, "payload": string(payload)}
		if r.Method == "POST" {
			fields["zip"] = clinic
			fields["author"] = uid
			q = q.Create(fields)
		} else {
			q = q.Updates(fields)
		}
	}
	if q.Error != nil {
		fail()
		return
	}
	if q.RowsAffected == 0 {
		writeJSON(w, 404, ErrorResponse{Error: "template not found"})
		return
	}
	writeJSON(w, 200, MessageResponse{Message: "ok"})
}
