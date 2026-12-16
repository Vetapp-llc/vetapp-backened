package handlers

import (
	"math"
	"net/http"
	"strconv"
	"strings"

	"vetapp-backend/internal/middleware"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
)

// OwnerHandler handles owner-related endpoints.
type OwnerHandler struct {
	db *gorm.DB
}

// NewOwnerHandler creates a new OwnerHandler.
func NewOwnerHandler(db *gorm.DB) *OwnerHandler {
	return &OwnerHandler{db: db}
}

// --- Response types ---

type OwnerItem struct {
	PersonalID string `json:"personalId" validate:"required"`
	Name       string `json:"name" validate:"required"`
	Phone      string `json:"phone" validate:"required"`
	Email      string `json:"email" validate:"required"`
	PetCount   int    `json:"petCount" validate:"required"`
	// PetNames lists the owner's pets, newest first, in list and search
	// results so a clinic can recognise the owner by the animal's name.
	PetNames []string `json:"petNames,omitempty"`
}

// petNameSep separates names inside the string_agg below; a control
// character no pet name contains.
const petNameSep = "\x1f"

func splitPetNames(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, petNameSep)
}

type OwnerWithPets struct {
	AdditionalPhones []string `json:"additionalPhones"`
	OwnerItem
	Pets []PetListItem `json:"pets" validate:"required"`
	// HasAccount: the owner signed up in the app, so their name and
	// contacts are theirs to change, not the clinic's.
	HasAccount bool `json:"hasAccount"`
	// The caller's clinic's own card fields and visit summary.
	Address  string        `json:"address"`
	Discount int           `json:"discount"`
	Notes    string        `json:"notes"`
	Summary  *OwnerSummary `json:"summary,omitempty"`
}

// List returns owners grouped from the pets table.
// @Summary List owners
// @Tags owners
// @Produce json
// @Security BearerAuth
// @Param search query string false "Search by owner or pet name, phone, email, personal ID"
// @Param page query int false "Page number" default(1)
// @Param pageSize query int false "Page size" default(20)
// @Success 200 {object} PaginatedResponse
// @Failure 500 {object} ErrorResponse
// @Router /owners [get]
func (h *OwnerHandler) List(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)

	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	pageSize, _ := strconv.Atoi(r.URL.Query().Get("pageSize"))
	search := r.URL.Query().Get("search")
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 50 {
		pageSize = 20
	}
	offset := (page - 1) * pageSize

	// An exact personal ID searches every clinic, like vet/search2.php: a
	// pet registered elsewhere must be found (and counted) when its owner
	// walks in. Only a whole-ID match crosses clinics; anything else falls
	// through to browsing this clinic alone, so other clinics' owners
	// cannot be listed by partial matches. IDs are not all 11 digits
	// (9-digit, foreign and passport numbers exist), so no format check.
	search = strings.TrimSpace(search)
	if search != "" && h.exactOwnerLookup(w, search) {
		return
	}

	// Build search condition. Browsing lists the clinic's registered
	// pets; a search also covers pets it has treated (clinicPatientsSQL)
	// and matches the pet's name as well as the owner's.
	scope := "vet = ?"
	args := []interface{}{claims.Zip}
	searchCond := ""
	if search != "" {
		scope = clinicPatientsSQL
		args = append(args, claims.Zip)
		// Strip leading zeros from search term for uuid numeric comparison
		// (uuid column is bigint — leading zeros are dropped on storage)
		trimmed := strings.TrimLeft(search, "0")
		if trimmed == "" {
			trimmed = "0"
		}
		like := "%" + search + "%"
		trimmedLike := "%" + trimmed + "%"
		searchCond = "AND (first_name ILIKE ? OR name ILIKE ? OR phone ILIKE ? OR email ILIKE ? OR uuid::text ILIKE ? OR uuid::text ILIKE ? OR code ILIKE ?)"
		args = append(args, like, like, like, like, like, trimmedLike, like)
	}

	// Count distinct owners (group by uuid — the owner's actual personal ID)
	var total int64
	h.db.Raw(
		`SELECT COUNT(DISTINCT uuid) FROM pets WHERE `+scope+` `+searchCond,
		args...,
	).Scan(&total)

	// Fetch grouped owners
	type ownerRow struct {
		PersonalID string `gorm:"column:personal_id"`
		Name       string
		Phone      string
		Email      string
		PetCount   int    `gorm:"column:pet_count"`
		PetNames   string `gorm:"column:pet_names"`
	}
	var rows []ownerRow
	h.db.Raw(
		`SELECT
			uuid::text AS personal_id,
			MAX(first_name) AS name,
			MAX(phone) AS phone,
			MAX(email) AS email,
			COUNT(*)::int AS pet_count,
			COALESCE(string_agg(NULLIF(TRIM(name), ''), chr(31) ORDER BY id DESC), '') AS pet_names
		FROM pets
		WHERE `+scope+` `+searchCond+`
		GROUP BY uuid
		ORDER BY MAX(first_name) ASC
		LIMIT ? OFFSET ?`,
		append(args, pageSize, offset)...,
	).Scan(&rows)

	owners := make([]OwnerItem, len(rows))
	for i, r := range rows {
		owners[i] = OwnerItem{
			PersonalID: r.PersonalID,
			Name:       r.Name,
			Phone:      r.Phone,
			Email:      r.Email,
			PetCount:   r.PetCount,
			PetNames:   splitPetNames(r.PetNames),
		}
	}

	writeJSON(w, http.StatusOK, PaginatedResponse{
		Data:       owners,
		Total:      total,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: int(math.Ceil(float64(total) / float64(pageSize))),
	})
}

// Get returns an owner's details and their pets.
// @Summary Get owner by personal ID
// @Tags owners
// @Produce json
// @Security BearerAuth
// @Param personalId path string true "Owner personal ID"
// @Success 200 {object} OwnerWithPets
// @Failure 404 {object} ErrorResponse
// @Router /owners/{personalId} [get]
func (h *OwnerHandler) Get(w http.ResponseWriter, r *http.Request) {
	personalID := strings.TrimSpace(chi.URLParam(r, "personalId"))
	pets := ownerPets(h.db, personalID)
	if len(pets) == 0 {
		middleware.RequestLogger(r).Warn("owner_not_found")
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "owner not found"})
		return
	}
	writeJSON(w, http.StatusOK, h.ownerCard(r, personalID, pets))
}

// exactOwnerLookup writes the one owner with exactly this personal ID,
// across all clinics with every pet counted, and reports whether there
// was one (uses the TRIM(uuid) index).
func (h *OwnerHandler) exactOwnerLookup(w http.ResponseWriter, personalID string) bool {
	trimmed := strings.TrimLeft(personalID, "0")
	var row struct {
		Name     string
		Phone    string
		Email    string
		PetCount int    `gorm:"column:pet_count"`
		PetNames string `gorm:"column:pet_names"`
	}
	h.db.Raw(`SELECT MAX(first_name) AS name, MAX(phone) AS phone, MAX(email) AS email, COUNT(*)::int AS pet_count,
			COALESCE(string_agg(NULLIF(TRIM(name), ''), chr(31) ORDER BY id DESC), '') AS pet_names
		FROM pets WHERE TRIM(uuid) IN (?, ?)`, personalID, trimmed).Scan(&row)
	if row.PetCount == 0 {
		return false
	}
	owners := []OwnerItem{{PersonalID: personalID, Name: row.Name, Phone: row.Phone, Email: row.Email, PetCount: row.PetCount, PetNames: splitPetNames(row.PetNames)}}
	writeJSON(w, http.StatusOK, PaginatedResponse{Data: owners, Total: 1, Page: 1, PageSize: 1, TotalPages: 1})
	return true
}
