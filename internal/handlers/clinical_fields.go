package handlers

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"slices"
	"strings"
	"vetapp-backend/internal/models"
)

// Validate fields being entered. Older records may lack a serial or next
// visit date; editing a comment must not require inventing either value.
func checkClinicalFields(tp int, species string, values map[string]any) error {
	require := func(key string) error {
		if v, present := values[key].(string); present && strings.TrimSpace(v) == "" {
			return badRequest(key + " is required")
		}
		return nil
	}
	if tp == tpMicrochip {
		if chip, ok := values["coment"].(string); ok && !onlyDigits(chip) {
			return badRequest("chip must be digits")
		}
		return require("coment")
	}
	if tp == tpSterilisation {
		return require("vac")
	}
	if tp != 1 {
		return nil
	}
	for _, key := range []string{"vac", "date2", "ser", "coment"} {
		if err := require(key); err != nil {
			return err
		}
	}
	if speciesKey(species) != "other" {
		if err := require("vacn"); err != nil {
			return err
		}
		if kind, changed := values["vac"].(string); changed {
			f := formFor(1, speciesKey(species))
			if f == nil || !slices.Contains(f.Fields[0].Options, kind) {
				return badRequest("select a valid vaccine type")
			}
		}
	}
	return nil
}

// Avoid overwriting a manual correction or a newer implant when correcting
// an older procedure. Only the current patient summary is updated.
func refreshClinicalSummary(tx *gorm.DB, prev models.Procedure) error {
	if prev.TP != tpMicrochip && prev.TP != tpSterilisation {
		return nil
	}
	var pet models.Pet
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", prev.UUID).First(&pet).Error; err != nil {
		return err
	}
	chip := prev.TP == tpMicrochip
	if chip && (pet.Chip != prev.Coment || pet.ChipDate != prev.Date) {
		return nil
	}
	if !chip && (pet.Cast != prev.Vac || pet.CastDate != prev.Date) {
		return nil
	}
	var latest models.Procedure
	column := "vac"
	if chip {
		column = "coment"
	}
	if err := tx.Where("uuid=? AND tp=? AND "+column+" <> ''", prev.UUID, prev.TP).Order("date DESC,id DESC").Limit(1).Find(&latest).Error; err != nil {
		return err
	}
	if chip {
		return tx.Model(&pet).Updates(map[string]any{"chip": latest.Coment, "chipd": latest.Date}).Error
	}
	return tx.Model(&pet).Updates(map[string]any{"cast": latest.Vac, "castdate": latest.Date}).Error
}
