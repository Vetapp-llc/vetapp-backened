package handlers

import (
	"encoding/json"
	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
	"net/http"
	"strconv"
	"strings"
	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"
)

type credential struct {
	ID        uint   `json:"id"`
	Name      string `json:"name"`
	Visible   bool   `json:"visible"`
	ObjectKey string `json:"-"`
}

const credentialTable = "vetapp_private.credentials"

func (h *ProcedureFileHandler) Credentials(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	c := middleware.GetClaims(r)
	id, err := strconv.ParseUint(chi.URLParam(r, "vet"), 10, 64)
	if c.Zip == "" || err != nil || id == 0 || c.GroupID != models.RoleVet {
		writeJSON(w, 403, ErrorResponse{Error: "vet required"})
		return
	}
	if c.UserID != uint(id) {
		role, _ := clinicRole(h.db, c.UserID, c.Zip)
		until, _ := unlockedUntil(h.db, c.SessionID, c.UserID)
		if role != clinicRoleOwner || until == nil {
			writeJSON(w, 403, ErrorResponse{Error: "owner required"})
			return
		}
	}
	var count int64
	if h.db.Model(&models.User{}).Where("id=? AND zip=? AND group_id=? AND status='T'", id, c.Zip, models.RoleVet).Count(&count).Error != nil || count != 1 {
		writeJSON(w, 404, ErrorResponse{Error: "vet unavailable"})
		return
	}
	h.credentialRequest(w, r, c.Zip, uint(id), nil)
}

// The owner may see only the published profile linked to their own pet's record.
func (h *ProcedureFileHandler) Specialist(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	pet, proc := chi.URLParam(r, "id"), chi.URLParam(r, "procId")
	var row models.Procedure
	if !h.allowed(r, pet, proc) || h.db.Where("uuid=? AND id=?", pet, proc).First(&row).Error != nil {
		writeJSON(w, 404, ErrorResponse{Error: "procedure unavailable"})
		return
	}
	id, err := strconv.ParseUint(strings.TrimSpace(row.VetName), 10, 64)
	if err != nil || id == 0 || row.SK == "" {
		writeJSON(w, 200, nil)
		return
	}
	data, err := loadTeam(h.db, row.SK, uint(id))
	var count int64
	if err != nil || len(data) != 1 || !data[0].Public || data[0].Inactive || h.db.Model(&models.User{}).Where("id=? AND zip=? AND group_id=? AND status='T'", id, row.SK, models.RoleVet).Count(&count).Error != nil || count != 1 {
		writeJSON(w, 200, nil)
		return
	}
	h.credentialRequest(w, r, row.SK, uint(id), &data[0])
}

func (h *ProcedureFileHandler) credentialRequest(w http.ResponseWriter, r *http.Request, zip string, vet uint, public *teamProfile) {
	fail := func() { writeJSON(w, 500, ErrorResponse{Error: "document unavailable"}) }
	query := h.db.Table(credentialTable).Where("zip=? AND vet=?", zip, vet)
	if public != nil {
		query = query.Where("visible=true")
	}
	fid := chi.URLParam(r, "file")
	if fid == "" && r.Method == "GET" {
		list := []credential{}
		if query.Select("id,name,visible").Order("id").Find(&list).Error != nil {
			fail()
			return
		}
		if public != nil {
			writeJSON(w, 200, map[string]any{"position": public.Position, "bio": public.Bio, "documents": list})
			return
		}
		writeJSON(w, 200, list)
		return
	}
	if r.Method == "POST" && public == nil {
		if !h.storage.Enabled() {
			writeJSON(w, 503, ErrorResponse{Error: "storage unavailable"})
			return
		}
		key, name, _, _, ok := h.uploadChecked(w, r, "credentials-"+formatUint(vet))
		if !ok {
			return
		}
		if h.db.Exec("INSERT INTO vetapp_private.credentials(zip,vet,object_key,name) VALUES(?,?,?,?)", zip, vet, key, name).Error != nil {
			_ = h.storage.Delete(key)
			fail()
			return
		}
		writeJSON(w, 201, MessageResponse{Message: "ok"})
		return
	}
	id, err := strconv.ParseUint(fid, 10, 64)
	var doc credential
	if err != nil || query.Where("id=?", id).Take(&doc).Error != nil {
		writeJSON(w, 404, ErrorResponse{Error: "file not found"})
		return
	}
	if r.Method == "GET" {
		if !h.storage.Enabled() {
			writeJSON(w, 503, ErrorResponse{Error: "storage unavailable"})
			return
		}
		url, err := h.storage.SignedURL(doc.ObjectKey, signedURLTTL)
		if err != nil {
			fail()
			return
		}
		writeJSON(w, 200, map[string]string{"url": url})
		return
	}
	if public != nil {
		writeJSON(w, 403, ErrorResponse{Error: "read only"})
		return
	}
	if r.Method == "PUT" {
		var body struct {
			Visible *bool `json:"visible"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Visible == nil {
			writeJSON(w, 400, ErrorResponse{Error: "visibility required"})
			return
		}
		err = h.db.Table(credentialTable).Where("id=? AND zip=? AND vet=?", id, zip, vet).Update("visible", *body.Visible).Error
	} else if r.Method == "DELETE" {
		err = h.db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("INSERT INTO vetapp_private.file_deletions(object_key) VALUES(?) ON CONFLICT DO NOTHING", doc.ObjectKey).Error; err != nil {
				return err
			}
			return tx.Exec("DELETE FROM vetapp_private.credentials WHERE id=? AND zip=? AND vet=?", id, zip, vet).Error
		})
	}
	if err != nil {
		fail()
		return
	}
	writeJSON(w, 200, MessageResponse{Message: "ok"})
}
