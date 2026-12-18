package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"gorm.io/gorm"
	"net/http"
	"slices"
	"strings"
	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"
)

type Catalog struct {
	Branches []string `json:"branches"`
	Category string   `json:"category"`
	Disabled bool     `json:"disabled"`
	Species  string   `json:"species"`
	Duration int      `json:"duration"`
	Vets     []uint   `json:"vets"`
	Subtype  string   `json:"subtype"`
	Material string   `json:"material"`
	Product  string   `json:"product"`
	Serial   string   `json:"serial"`
	Expiry   string   `json:"expiry"`
	PerKg    string   `json:"perKg,omitempty"`
	Quantity string   `json:"quantity"`
	Unit     string   `json:"unit"`
}

func (c *Catalog) validate(db *gorm.DB, zip, name string) string {
	if c == nil {
		return ""
	}
	if !slices.Contains([]string{"other", "vaccine", "ecto", "deworm", "lab", "drug", "supply"}, c.Category) || !slices.Contains([]string{"all", "dog", "cat", "other", ""}, c.Species) || c.Duration < 0 || c.Duration > 1440 {
		return "invalid category, species or duration"
	}
	if c.Category == "other" && slices.Contains([]string{"ვაქცინაცია", "დეჰელმინთიზაცია", "ექტოპარაზიტების პრევენცია", "ლაბორატორია", "vaccination", "deworming", "ectoparasite prevention", "laboratory", "вакцинация", "дегельминтизация", "профилактика эктопаразитов", "лаборатория"}, strings.ToLower(strings.TrimSpace(name))) {
		return "reserved category name"
	}
	if c.Category == "vaccine" && c.Subtype != "" &&
		(!slices.Contains([]string{vacTypeComplex, vacTypeRabies, vacTypeKennel, vacTypeAntifungal}, c.Subtype) || (c.Species == "cat" && c.Subtype == vacTypeKennel)) {
		return "select a vaccine type from the list"
	}
	if c.Expiry != "" && !isISODate(c.Expiry) {
		return "invalid expiry"
	}
	if c.PerKg != "" && (c.Category != "deworm" || c.Unit == "" || !quantityRe.MatchString(c.PerKg) || strings.Trim(c.PerKg, "0.,") == "") {
		return "invalid quantity per kg"
	}
	if c.Quantity != "" && (!quantityRe.MatchString(c.Quantity) || strings.Trim(c.Quantity, "0.,") == "") {
		return "invalid quantity"
	}
	if tp := map[string]int{"vaccine": 1, "deworm": 12, "ecto": 11}[c.Category]; tp != 0 {
		if _, err := cleanProcedureDetails(tp, c.Expiry, c.Quantity, c.Unit); err != nil {
			return err.Error()
		}
	}
	for _, branch := range c.Branches {
		if strings.TrimSpace(branch) == "" || len(branch) > 200 || !knownBranch(db, zip, branch) {
			return "invalid branch"
		}
	}
	if len(c.Vets) > 0 {
		var count int64
		if db.Model(&models.User{}).Where("zip = ? AND group_id = ? AND id IN ?", zip, models.RoleVet, c.Vets).Count(&count).Error != nil || int(count) != len(c.Vets) {
			return "invalid veterinarian"
		}
	}
	return ""
}
func saveCatalog(tx *gorm.DB, p models.Price, c *Catalog) error {
	if c == nil {
		return nil
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return tx.Exec("INSERT INTO vetapp_private.catalog(price_id,zip,metadata) VALUES(?,?,?::jsonb) ON CONFLICT(price_id) DO UPDATE SET metadata=EXCLUDED.metadata, zip=EXCLUDED.zip", p.ID, p.SK, string(b)).Error
}
func loadCatalog(db *gorm.DB, zip string, items []PriceResponse) error {
	var rows []struct {
		PriceID  uint
		Metadata string
	}
	if err := db.Table("vetapp_private.catalog").Where("zip = ?", zip).Find(&rows).Error; err != nil {
		return err
	}
	index := map[uint]*Catalog{}
	for _, row := range rows {
		var c Catalog
		if err := json.Unmarshal([]byte(row.Metadata), &c); err != nil {
			return err
		}
		index[row.PriceID] = &c
	}
	for i := range items {
		items[i].Catalog = index[items[i].ID]
	}
	return nil
}

// Import validates and applies a spreadsheet in one transaction.
func (h *PriceHandler) Import(w http.ResponseWriter, r *http.Request) {
	zip := middleware.GetClaims(r).Zip
	var items []PriceResponse
	if zip == "" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 3<<20)).Decode(&items) != nil || len(items) == 0 || len(items) > 2000 {
		writeJSON(w, 400, ErrorResponse{Error: "invalid spreadsheet"})
		return
	}
	row := 1
	err := h.db.Transaction(func(tx *gorm.DB) error {
		for _, v := range items {
			row++
			if msg := validatePrice(v.Name, v.Price); msg != "" {
				return badRequest(msg)
			}
			if (v.ID == 0 || v.Catalog != nil) && !setLocalPrice(r, &v.Catalog) || v.ID != 0 && !localPrice(tx, r, v.ID) {
				return badRequest("shared or other branch price")
			}
			if msg := v.Catalog.validate(tx, zip, v.Name); msg != "" {
				return badRequest(msg)
			}
			p := models.Price{ID: v.ID, SK: zip, Name: v.Name, Price: v.Price}
			if p.ID == 0 {
				if err := tx.Create(&p).Error; err != nil {
					return err
				}
			} else {
				res := tx.Model(&p).Where("zip = ?", zip).Select("price", "name").Updates(&p)
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected != 1 {
					return badRequest("price not found")
				}
			}
			if err := saveCatalog(tx, p, v.Catalog); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		var bad badRequestError
		if errors.As(err, &bad) {
			writeJSON(w, 400, ErrorResponse{Error: fmt.Sprintf("%d: %s", row, bad.Error())})
			return
		}
		writeJSON(w, 500, ErrorResponse{Error: "could not import price list"})
		return
	}
	writeJSON(w, 200, MessageResponse{Message: "ok"})
}
