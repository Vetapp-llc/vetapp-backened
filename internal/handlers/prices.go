package handlers

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
)

// PriceHandler handles clinic price endpoints.
type PriceHandler struct {
	db *gorm.DB
}

// NewPriceHandler creates a new PriceHandler.
func NewPriceHandler(db *gorm.DB) *PriceHandler {
	return &PriceHandler{db: db}
}

// --- Request/Response types ---

// CreatePriceRequest is the request body for adding a price.
type CreatePriceRequest struct {
	Catalog *Catalog `json:"catalog,omitempty"`
	Name    string   `json:"name" validate:"required"`
	Price   string   `json:"price" validate:"required"`
}

// PriceResponse is the API response for a price entry.
type PriceResponse struct {
	Catalog *Catalog `json:"catalog,omitempty"`
	ID      uint     `json:"id" validate:"required"`
	Name    string   `json:"name" validate:"required"`
	Price   string   `json:"price" validate:"required"`
}

func priceToResponse(p models.Price) PriceResponse {
	return PriceResponse{ID: p.ID, Name: p.Name, Price: p.Price}
}

// --- Handlers ---

// List returns prices for a clinic.
// @Summary List prices
// @Tags prices
// @Produce json
// @Security BearerAuth
// @Param clinic query string false "Clinic code"
// @Success 200 {array} PriceResponse
// @Failure 500 {object} ErrorResponse
// @Router /prices [get]
func (h *PriceHandler) List(w http.ResponseWriter, r *http.Request) {
	clinic, ok := resolveClinic(w, r)
	if !ok {
		return
	}

	var prices []models.Price
	if err := h.db.Where("zip = ?", clinic).Order("name ASC").Find(&prices).Error; err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to fetch prices"})
		return
	}

	items := make([]PriceResponse, len(prices))
	for i, p := range prices {
		items[i] = priceToResponse(p)
	}

	if err := loadCatalog(h.db, clinic, items); err != nil {
		writeJSON(w, 500, ErrorResponse{Error: "failed to load catalog"})
		return
	}
	if branch := branchOf(r); branch != "" && !isAdmin(r) {
		scope, _ := r.Context().Value(branchKey{}).(branchScope)
		if scope.Grant.Role != "owner" && !(scope.GlobalAdmin && scope.Grant.Role == "admin") {
			items = slices.DeleteFunc(items, func(p PriceResponse) bool {
				return p.Catalog != nil && len(p.Catalog.Branches) > 0 && !slices.Contains(p.Catalog.Branches, branch)
			})
		}
	}
	writeJSON(w, http.StatusOK, items)
}

// Create adds a new price entry.
// @Summary Add price
// @Tags prices
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body CreatePriceRequest true "Price data"
// @Success 201 {object} PriceResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /prices [post]
func (h *PriceHandler) Create(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)

	var req CreatePriceRequest
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}

	if msg := validatePrice(req.Name, req.Price); msg != "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: msg})
		return
	}
	if claims.Zip == "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "this account has no clinic"})
		return
	}

	price := models.Price{
		Name:  req.Name,
		Price: req.Price,
		SK:    claims.Zip,
	}

	if !setLocalPrice(r, &req.Catalog) {
		writeJSON(w, 403, ErrorResponse{Error: "price outside branch"})
		return
	}
	if msg := req.Catalog.validate(h.db, price.SK, price.Name); msg != "" {
		writeJSON(w, 400, ErrorResponse{Error: msg})
		return
	}
	if err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&price).Error; err != nil {
			return err
		}
		return saveCatalog(tx, price, req.Catalog)
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to create price"})
		return
	}

	response := priceToResponse(price)
	response.Catalog = req.Catalog
	writeJSON(w, http.StatusCreated, response)
}

// Update edits an existing price.
// @Summary Update price
// @Tags prices
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path int true "Price ID"
// @Param body body object true "Fields to update"
// @Success 200 {object} PriceResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /prices/{id} [put]
func (h *PriceHandler) Update(w http.ResponseWriter, r *http.Request) {
	var price models.Price
	if err := ownedByCaller(h.db, r, "zip").Where("id = ?", chi.URLParam(r, "id")).First(&price).Error; err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "price not found"})
		return
	}

	var req UpdatePriceRequest
	if err := decodeAndValidate(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	if req.Name != nil {
		price.Name = *req.Name
	}
	if req.Price != nil {
		price.Price = *req.Price
	}
	if msg := validatePrice(price.Name, price.Price); msg != "" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: msg})
		return
	}

	if req.Catalog != nil && !setLocalPrice(r, &req.Catalog) {
		writeJSON(w, 403, ErrorResponse{Error: "price outside branch"})
		return
	}
	if msg := req.Catalog.validate(h.db, price.SK, price.Name); msg != "" {
		writeJSON(w, 400, ErrorResponse{Error: msg})
		return
	}
	if err := h.db.Transaction(func(tx *gorm.DB) error {
		if !localPrice(tx, r, price.ID) {
			return gorm.ErrRecordNotFound
		}
		if err := tx.Model(&price).Select("name", "price").Updates(&price).Error; err != nil {
			return err
		}
		return saveCatalog(tx, price, req.Catalog)
	}); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeJSON(w, 403, ErrorResponse{Error: "shared or other branch price"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to update price"})
		return
	}
	response := priceToResponse(price)
	response.Catalog = req.Catalog
	writeJSON(w, http.StatusOK, response)
}

// UpdatePriceRequest is a partial update; omitted fields keep their value.
type UpdatePriceRequest struct {
	Catalog *Catalog `json:"catalog,omitempty"`
	Name    *string  `json:"name"`
	Price   *string  `json:"price"`
}

// validatePrice checks a price-list entry. The price is free text on
// purpose: clinics list ranges such as "15/125" and "130+".
func validatePrice(name, price string) string {
	switch {
	case strings.TrimSpace(name) == "":
		return "name is required"
	case strings.TrimSpace(price) == "":
		return "price is required"
	case len(name) > 500 || len(price) > 100:
		return "name or price is too long"
	}
	return ""
}

// Delete removes a price entry.
// @Summary Delete price
// @Tags prices
// @Produce json
// @Security BearerAuth
// @Param id path int true "Price ID"
// @Success 200 {object} MessageResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /prices/{id} [delete]
func (h *PriceHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")

	var price models.Price
	if err := ownedByCaller(h.db, r, "zip").Where("id = ?", id).First(&price).Error; err != nil {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "price not found"})
		return
	}

	if err := h.db.Transaction(func(tx *gorm.DB) error {
		if !localPrice(tx, r, price.ID) {
			return gorm.ErrRecordNotFound
		}
		if err := tx.Delete(&price).Error; err != nil {
			return err
		}
		return tx.Exec("DELETE FROM vetapp_private.catalog WHERE price_id = ? AND zip = ?", price.ID, price.SK).Error
	}); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeJSON(w, 403, ErrorResponse{Error: "shared or other branch price"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to delete price"})
		return
	}

	writeJSON(w, http.StatusOK, MessageResponse{Message: "price deleted"})
}
