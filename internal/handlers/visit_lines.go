package handlers

import (
	"encoding/json"
	"fmt"
	"gorm.io/gorm"
	"slices"
	"strconv"
	"strings"
	"vetapp-backend/internal/models"
)

func priceVisit(tx *gorm.DB, proc *models.Procedure, req CreateProcedureRequest) error {
	if len(req.VisitKey) > 100 || len(req.Lines) > 100 {
		return badRequest("invalid visit")
	}
	proc.VisitKey = req.VisitKey
	if len(req.Lines) == 0 {
		return nil
	}
	total := moneyCents(req.Price)
	ids := []uint{}
	for _, line := range req.Lines {
		ids = append(ids, line.ID)
	}
	var prices []models.Price
	if err := tx.Where("zip = ? AND id IN ?", proc.SK, ids).Find(&prices).Error; err != nil {
		return err
	}
	entries := make([]PriceResponse, len(prices))
	for i, p := range prices {
		entries[i] = priceToResponse(p)
	}
	if err := loadCatalog(tx, proc.SK, entries); err != nil {
		return err
	}
	for _, line := range req.Lines {
		var entry PriceResponse
		for _, p := range entries {
			if p.ID == line.ID {
				entry = p
				break
			}
		}
		c := entry.Catalog
		if c == nil || c.Disabled || (proc.Branch != "" && len(c.Branches) > 0 && !slices.Contains(c.Branches, proc.Branch)) || (c.Category != "supply" && c.Category != "drug") || entry.Name != line.Name || entry.Price != line.UnitPrice || c.Unit != line.Unit || !isMoney(entry.Price) {
			return badRequest("catalog item changed; refresh prices")
		}
		if !quantityRe.MatchString(line.Quantity) {
			return badRequest("invalid quantity")
		}
		whole, frac, _ := strings.Cut(strings.ReplaceAll(line.Quantity, ",", "."), ".")
		qty, _ := strconv.ParseInt(whole+(frac + "000")[:3], 10, 64)
		if qty <= 0 {
			return badRequest("invalid quantity")
		}
		if !line.Excluded {
			cents := moneyCents(entry.Price)
			if cents > 0 && qty > 99999999999000/cents {
				return badRequest("amount too large")
			}
			total += lineCents(line)
		}
	}
	if total > 99999999999 {
		return badRequest("amount too large")
	}
	proc.Price = fmt.Sprintf("%d.%02d", total/100, total%100)
	proc.Lines = req.Lines
	return nil
}
func saveVisitLines(tx *gorm.DB, proc models.Procedure) error {
	if len(proc.Lines) == 0 && proc.VisitKey == "" {
		return nil
	}
	data, err := json.Marshal(proc.Lines)
	if err != nil {
		return err
	}
	return tx.Exec("INSERT INTO vetapp_private.visit_lines(procedure_id,visit_key,lines) VALUES(?,?,?::jsonb)", proc.ID, proc.VisitKey, string(data)).Error
}
func attachVisitLines(db *gorm.DB, ids []uint, index map[uint]int, procs []models.Procedure) error {
	var rows []struct {
		ProcedureID     uint
		VisitKey, Lines string
	}
	if err := db.Table("vetapp_private.visit_lines").Where("procedure_id IN ?", ids).Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		p := &procs[index[row.ProcedureID]]
		p.VisitKey = row.VisitKey
		if err := json.Unmarshal([]byte(row.Lines), &p.Lines); err != nil {
			return err
		}
	}
	return nil
}

func lineCents(line models.VisitLine) int64 {
	whole, frac, _ := strings.Cut(strings.ReplaceAll(line.Quantity, ",", "."), ".")
	qty, _ := strconv.ParseInt(whole+(frac + "000")[:3], 10, 64)
	return (moneyCents(line.UnitPrice)*qty + 500) / 1000
}
