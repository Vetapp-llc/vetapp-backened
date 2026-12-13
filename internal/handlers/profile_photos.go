package handlers

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"net/http"
	"strconv"
	"time"

	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"
	"vetapp-backend/internal/services"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
)

// Clinic and vet photos.
//
// The portal crops and re-encodes every photo in the browser to a small
// square JPEG before upload, which also drops camera metadata such as
// GPS. The server accepts only a JPEG that decodes, at most
// maxPhotoBytes and maxPhotoSide pixels a side. Images are stored in the
// private bucket and served through this API (the portal's CSP allows
// images from its own origin only), to members of the same clinic.

const (
	maxPhotoBytes = 1 << 20 // 1 MiB; a 512 px JPEG is ~50–150 KB
	maxPhotoSide  = 2048
	photoTable    = "vetapp_private.profile_photos"
	photoClinic   = "clinic"
	photoMember   = "member"
)

type ProfilePhotoHandler struct {
	db      *gorm.DB
	storage *services.StorageService
}

func NewProfilePhotoHandler(db *gorm.DB, storage *services.StorageService) *ProfilePhotoHandler {
	return &ProfilePhotoHandler{db: db, storage: storage}
}

type photoRow struct {
	OwnerRef  string
	ObjectKey string
	UpdatedAt time.Time
}

// PhotoIndexResponse says which photos exist, with a version (the update
// time in unix seconds) for the image URL so a new photo is not cached.
type PhotoIndexResponse struct {
	Clinic  *int64           `json:"clinic"`
	Members map[string]int64 `json:"members"`
}

// Index lists the clinic photo and the clinic's vets' photos.
// @Summary Which clinic and vet photos exist
// @Tags photos
// @Produce json
// @Security BearerAuth
// @Success 200 {object} PhotoIndexResponse
// @Router /photos [get]
func (h *ProfilePhotoHandler) Index(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	db := h.db.WithContext(r.Context())
	resp := PhotoIndexResponse{Members: map[string]int64{}}

	var clinic photoRow
	if err := db.Raw("SELECT owner_ref, object_key, updated_at FROM "+photoTable+" WHERE owner_kind = ? AND owner_ref = ?",
		photoClinic, claims.Zip).Take(&clinic).Error; err == nil {
		v := clinic.UpdatedAt.Unix()
		resp.Clinic = &v
	}

	var members []photoRow
	db.Raw(`SELECT p.owner_ref, p.object_key, p.updated_at FROM `+photoTable+` AS p
		JOIN memberlogin_members AS m ON m.id::text = p.owner_ref
		WHERE p.owner_kind = ? AND m.zip = ? AND m.status = 'T'`, photoMember, claims.Zip).Scan(&members)
	for _, m := range members {
		resp.Members[m.OwnerRef] = m.UpdatedAt.Unix()
	}
	writeJSON(w, http.StatusOK, resp)
}

// GetClinic serves the caller's clinic photo.
// @Summary Clinic photo
// @Tags photos
// @Produce jpeg
// @Security BearerAuth
// @Success 200 {file} binary
// @Failure 404 {object} ErrorResponse
// @Router /photos/clinic [get]
func (h *ProfilePhotoHandler) GetClinic(w http.ResponseWriter, r *http.Request) {
	h.serve(w, r, photoClinic, middleware.GetClaims(r).Zip)
}

// GetMember serves a vet's photo to a member of the same clinic.
// @Summary Vet photo
// @Tags photos
// @Produce jpeg
// @Security BearerAuth
// @Param id path int true "Member id"
// @Success 200 {file} binary
// @Failure 404 {object} ErrorResponse
// @Router /photos/members/{id} [get]
func (h *ProfilePhotoHandler) GetMember(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	id, err := strconv.ParseUint(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "photo not found"})
		return
	}
	if uint(id) != claims.UserID {
		var sameClinic bool
		h.db.WithContext(r.Context()).Raw("SELECT EXISTS (SELECT 1 FROM memberlogin_members WHERE id = ? AND zip = ? AND status = 'T')",
			id, claims.Zip).Scan(&sameClinic)
		if !sameClinic {
			writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "photo not found"})
			return
		}
	}
	h.serve(w, r, photoMember, strconv.FormatUint(id, 10))
}

func (h *ProfilePhotoHandler) serve(w http.ResponseWriter, r *http.Request, kind, ref string) {
	var row photoRow
	if err := h.db.WithContext(r.Context()).Raw("SELECT owner_ref, object_key, updated_at FROM "+photoTable+" WHERE owner_kind = ? AND owner_ref = ?",
		kind, ref).Take(&row).Error; err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "photo not found"})
		return
	}
	body, err := h.storage.Fetch(row.ObjectKey)
	if err != nil {
		middleware.RequestLogger(r).Error("photo_fetch_failed", "kind", kind, "error", err)
		writeJSON(w, http.StatusBadGateway, ErrorResponse{Error: "photo unavailable"})
		return
	}
	defer body.Close()
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.Copy(w, io.LimitReader(body, maxPhotoBytes))
}

// PutClinic replaces the clinic photo. Any vet of the clinic may, as with staff.
// @Summary Upload clinic photo
// @Tags photos
// @Accept multipart/form-data
// @Security BearerAuth
// @Param file formData file true "JPEG, at most 1 MiB"
// @Success 204
// @Router /photos/clinic [put]
func (h *ProfilePhotoHandler) PutClinic(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	if claims.GroupID != models.RoleVet || claims.Zip == "" {
		writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "clinic account required"})
		return
	}
	h.put(w, r, photoClinic, claims.Zip)
}

// PutMe replaces the caller's own photo.
// @Summary Upload own photo
// @Tags photos
// @Accept multipart/form-data
// @Security BearerAuth
// @Param file formData file true "JPEG, at most 1 MiB"
// @Success 204
// @Router /photos/me [put]
func (h *ProfilePhotoHandler) PutMe(w http.ResponseWriter, r *http.Request) {
	h.put(w, r, photoMember, strconv.FormatUint(uint64(middleware.GetClaims(r).UserID), 10))
}

// DeleteClinic removes the clinic photo.
// @Summary Remove clinic photo
// @Tags photos
// @Security BearerAuth
// @Success 204
// @Router /photos/clinic [delete]
func (h *ProfilePhotoHandler) DeleteClinic(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	if claims.GroupID != models.RoleVet || claims.Zip == "" {
		writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "clinic account required"})
		return
	}
	h.remove(w, r, photoClinic, claims.Zip)
}

// DeleteMe removes the caller's own photo.
// @Summary Remove own photo
// @Tags photos
// @Security BearerAuth
// @Success 204
// @Router /photos/me [delete]
func (h *ProfilePhotoHandler) DeleteMe(w http.ResponseWriter, r *http.Request) {
	h.remove(w, r, photoMember, strconv.FormatUint(uint64(middleware.GetClaims(r).UserID), 10))
}

// readPhoto takes the "file" part and checks it is a JPEG of sane size.
func readPhoto(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxPhotoBytes+(64<<10))
	if err := r.ParseMultipartForm(maxPhotoBytes + (64 << 10)); err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, ErrorResponse{Error: "photo too large or malformed upload"})
		return nil, false
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "missing 'file' field"})
		return nil, false
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxPhotoBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxPhotoBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, ErrorResponse{Error: "photo too large"})
		return nil, false
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > maxPhotoSide || cfg.Height > maxPhotoSide {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "photo must be a JPEG up to 2048 px"})
		return nil, false
	}
	return data, true
}

func (h *ProfilePhotoHandler) put(w http.ResponseWriter, r *http.Request, kind, ref string) {
	log := middleware.RequestLogger(r)
	if !h.storage.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: "photo storage is not configured"})
		return
	}
	data, ok := readPhoto(w, r)
	if !ok {
		return
	}
	if err := h.storage.ScanUpload(r.Context(), bytes.NewReader(data)); err != nil {
		if errors.Is(err, services.ErrUnsafeUpload) {
			writeJSON(w, http.StatusUnprocessableEntity, ErrorResponse{Error: "photo failed safety scan"})
		} else {
			writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: "upload scanner unavailable"})
		}
		return
	}

	var suffix [12]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "could not store photo"})
		return
	}
	key := fmt.Sprintf("profile/%s/%s/%s.jpg", kind, ref, hex.EncodeToString(suffix[:]))
	if err := h.storage.Upload(key, "image/jpeg", bytes.NewReader(data)); err != nil {
		log.Error("photo_upload_failed", "kind", kind, "error", err)
		writeJSON(w, http.StatusBadGateway, ErrorResponse{Error: "could not store photo"})
		return
	}

	claims := middleware.GetClaims(r)
	var old string
	err := h.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		tx.Raw("SELECT object_key FROM "+photoTable+" WHERE owner_kind = ? AND owner_ref = ? FOR UPDATE", kind, ref).Scan(&old)
		return tx.Exec(`INSERT INTO `+photoTable+` (owner_kind, owner_ref, object_key, updated_by, updated_at) VALUES (?, ?, ?, ?, now())
			ON CONFLICT (owner_kind, owner_ref) DO UPDATE SET object_key = EXCLUDED.object_key, updated_by = EXCLUDED.updated_by, updated_at = now()`,
			kind, ref, key, claims.UserID).Error
	})
	if err != nil {
		_ = h.storage.Delete(key)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "could not save photo"})
		return
	}
	if old != "" && old != key {
		if err := h.storage.Delete(old); err != nil {
			log.Warn("photo_old_delete_failed", "kind", kind, "error", err)
		}
	}
	log.Info("photo_set", "kind", kind, "ref", ref, "by", claims.UserID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *ProfilePhotoHandler) remove(w http.ResponseWriter, r *http.Request, kind, ref string) {
	var old string
	db := h.db.WithContext(r.Context())
	db.Raw("DELETE FROM "+photoTable+" WHERE owner_kind = ? AND owner_ref = ? RETURNING object_key", kind, ref).Scan(&old)
	if old != "" {
		if err := h.storage.Delete(old); err != nil {
			middleware.RequestLogger(r).Warn("photo_delete_failed", "kind", kind, "error", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
