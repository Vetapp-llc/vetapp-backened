package handlers

import (
	"cmp"
	"fmt"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"math"
	"slices"
	"strconv"
	"strings"
	"vetapp-backend/internal/models"
)

type stockUse struct{ name, unit, quantity, serial, expiry string }

func medicine(p models.Procedure, d procedureDetails) []stockUse {
	var name string
	switch p.TP {
	case 1:
		name = p.VacN
		if name == "" {
			name = p.Vac
		}
	case 12:
		name = p.Deh
		if name == "" || name == otherOption {
			name = p.Vac
		}
	case 11:
		items := extractEctoItems(&p)
		if len(items) != 1 {
			return nil
		}
		name = items[0].Name
	default:
		return nil
	}
	if strings.TrimSpace(name) == "" {
		return nil
	}
	return []stockUse{{name, d.Unit, d.Quantity, p.Ser, d.Expiry}}
}

func stockLines(lines []models.VisitLine) []stockUse {
	var uses []stockUse
	for _, l := range lines {
		// Excluding a charge has no effect on how many physical units were used.
		uses = append(uses, stockUse{name: l.Name, unit: l.Unit, quantity: l.Quantity})
	}
	return uses
}

// The caller holds the procedure lock. Serialize allocations within a hospital
// across both sources, then lock lots in ID order against sales and recounts.
func syncStock(tx *gorm.DB, p models.Procedure, source string, uses []stockUse, edit bool) error {
	if p.SK == "" {
		return nil
	}
	if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", "clinical-stock:"+p.SK).Error; err != nil {
		return err
	}
	var prior []struct {
		ProductID uint
		Quantity  float64
	}
	if err := tx.Table("vetapp_private.stock_usage").Where("procedure_id=? AND source=?", p.ID, source).Find(&prior).Error; err != nil {
		return err
	}
	if edit && source == "clinical" && len(prior) == 0 {
		return nil
	} // no retroactive debits
	if len(prior) == 0 && len(uses) == 0 {
		return nil
	}
	names := []string{}
	ids := []uint{}
	for _, u := range uses {
		names = append(names, strings.ToLower(strings.TrimSpace(u.name)))
	}
	for _, r := range prior {
		ids = append(ids, r.ProductID)
	}
	var lots []models.ShopProduct
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("zip=? AND (id IN ? OR (clinical_unit<>'' AND lower(trim(name)) IN ? AND (vetapp_branch='' OR vetapp_branch=?)))", p.SK, ids, names, p.Branch).Order("id").Find(&lots).Error; err != nil {
		return err
	}
	// Keep existing lot allocations on line edits. Only the difference is
	// chargeable to inventory, including for records predating the ledger.
	remaining, debit := map[uint]int64{}, map[uint]int64{}
	for _, l := range lots {
		remaining[l.ID] = int64(math.Round(l.Quantity * 1000))
	}
	for _, r := range prior {
		n := int64(math.Round(r.Quantity * 1000))
		if edit && source == "lines" {
			debit[r.ProductID] = n
		} else {
			remaining[r.ProductID] += n
		}
	}
	if edit && source == "clinical" && len(uses) == 0 {
		return badRequest("tracked treatment requires a single product")
	}
	// Acquire locks in ID order above, then use the earliest dated lots first.
	slices.SortStableFunc(lots, func(a, b models.ShopProduct) int {
		if (a.Expiry == "") != (b.Expiry == "") {
			if a.Expiry == "" {
				return 1
			}
			return -1
		}
		return cmp.Compare(a.Expiry, b.Expiry)
	})
	type key struct{ name, unit string }
	norm := func(v string) string { return strings.ToLower(strings.TrimSpace(v)) }
	delta := map[key]int64{}
	add := func(items []stockUse, sign int64) {
		for _, u := range items {
			qty, _ := strconv.ParseFloat(strings.ReplaceAll(u.quantity, ",", "."), 64)
			delta[key{norm(u.name), norm(u.unit)}] += sign * int64(math.Round(qty*1000))
		}
	}
	add(uses, 1)
	if edit && source == "lines" {
		add(stockLines(p.Lines), -1)
	}
	for k, n := range delta {
		if n < 0 {
			for i := len(lots) - 1; i >= 0 && n < 0; i-- {
				l := lots[i]
				if norm(l.Name) != k.name || norm(l.ClinicalUnit) != k.unit {
					continue
				}
				refund := min(-n, debit[l.ID])
				debit[l.ID] -= refund
				remaining[l.ID] += refund
				n += refund
			}
			continue
		}
		if n == 0 && source == "lines" {
			continue
		}
		matched := false
		for _, l := range lots {
			if norm(l.Name) != k.name {
				continue
			}
			matched = true
			if norm(l.ClinicalUnit) != k.unit || l.Expiry != "" && l.Expiry < p.Date {
				continue
			}
			if source == "clinical" {
				u := uses[0]
				if l.Serial != strings.TrimSpace(u.serial) || l.Expiry != u.expiry || remaining[l.ID] < n || n <= 0 {
					continue
				}
			}
			take := min(n, remaining[l.ID])
			remaining[l.ID] -= take
			debit[l.ID] += take
			n -= take
			if n == 0 {
				break
			}
		}
		if matched && (n != 0 || (source == "clinical" && delta[k] == 0)) {
			return badRequest("check clinical stock, unit, batch and available quantity: " + k.name)
		}
	}
	if len(prior) > 0 {
		if err := tx.Exec("DELETE FROM vetapp_private.stock_usage WHERE procedure_id=? AND source=?", p.ID, source).Error; err != nil {
			return err
		}
	}
	for _, l := range lots {
		if remaining[l.ID] != int64(math.Round(l.Quantity*1000)) {
			if err := tx.Exec("UPDATE shop_products SET quantity=?,updated_at=now() WHERE id=? AND zip=?", fmt.Sprintf("%.3f", float64(remaining[l.ID])/1000), l.ID, p.SK).Error; err != nil {
				return err
			}
		}
		if n := debit[l.ID]; n > 0 {
			if err := tx.Exec("INSERT INTO vetapp_private.stock_usage(procedure_id,source,product_id,quantity) VALUES(?,?,?,?)", p.ID, source, l.ID, fmt.Sprintf("%.3f", float64(n)/1000)).Error; err != nil {
				return err
			}
		}
	}
	return nil
}
