package handlers

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gorm.io/gorm"

	"vetapp-backend/internal/models"
)

// Procedure details the legacy `vaccination` row has no columns for —
// the drug's expiry date and the amount given — kept in
// vetapp_private.procedure_details (migration 038) and returned on the
// procedure as expiry / quantity / unit.

// procedureUnits are the units a clinic picks from for each procedure
// type that records an amount. Only these types take details.
var procedureUnits = map[int][]string{
	1:  {"დოზა", "ფლაკონი", "მლ"},         // vaccination
	12: {"აბი", "წვეთი", "მლ"},            // dehelminization
	11: {"პიპეტი", "მლ", "აბი", "საყელო"}, // ectoparasite prevention
}

type procedureDetails struct {
	Expiry   string
	Quantity string
	Unit     string
}

func (d procedureDetails) empty() bool {
	return d.Expiry == "" && d.Quantity == "" && d.Unit == ""
}

// Up to five digits, then up to three decimals: 1, 0.25, 2,5 (comma
// as typed on a Georgian keyboard).
var quantityRe = regexp.MustCompile(`^[0-9]{1,5}([.,][0-9]{1,3})?$`)

var errNoDetails = errors.New("this procedure type has no expiry date or amount")

// cleanProcedureDetails validates the details for a procedure type and
// returns them normalised ("0,50" → "0.5"). Errors are badRequestError.
func cleanProcedureDetails(tp int, expiry, quantity, unit string) (procedureDetails, error) {
	d := procedureDetails{Expiry: strings.TrimSpace(expiry), Quantity: strings.TrimSpace(quantity), Unit: strings.TrimSpace(unit)}
	if d.empty() {
		return d, nil
	}
	units, ok := procedureUnits[tp]
	if !ok {
		return d, badRequest(errNoDetails.Error())
	}
	// The column is a real DATE (vaccination's dates are text), so the
	// year must be one Postgres and a clinic would accept.
	if d.Expiry != "" && (!isISODate(d.Expiry) || d.Expiry < "1900-01-01" || d.Expiry > "2199-12-31") {
		return d, badRequest("expiry must be YYYY-MM-DD")
	}
	if d.Quantity != "" {
		if !quantityRe.MatchString(d.Quantity) {
			return d, badRequest("quantity must be a number, e.g. 1 or 0.5")
		}
		q, _ := strconv.ParseFloat(strings.Replace(d.Quantity, ",", ".", 1), 64)
		if q <= 0 {
			return d, badRequest("quantity must be more than 0")
		}
		// "00,50" → "0.5": the same text Postgres' numeric gives back.
		d.Quantity = strconv.FormatFloat(q, 'f', -1, 64)
	}
	if d.Unit != "" {
		if d.Quantity == "" {
			return d, badRequest("a unit needs a quantity")
		}
		if !slices.Contains(units, d.Unit) {
			return d, badRequest("unit must be one of: " + strings.Join(units, ", "))
		}
	}
	return d, nil
}

// saveProcedureDetails writes a procedure's details; empty details
// remove the row.
func saveProcedureDetails(tx *gorm.DB, procedureID uint, d procedureDetails) error {
	if d.empty() {
		return tx.Exec(`DELETE FROM vetapp_private.procedure_details WHERE procedure_id = ?`, procedureID).Error
	}
	return tx.Exec(`
		INSERT INTO vetapp_private.procedure_details (procedure_id, expires_on, quantity, unit, updated_at)
		VALUES (?, NULLIF(?, '')::date, NULLIF(?, '')::numeric, NULLIF(?, ''), now())
		ON CONFLICT (procedure_id) DO UPDATE
		SET expires_on = EXCLUDED.expires_on, quantity = EXCLUDED.quantity, unit = EXCLUDED.unit, updated_at = now()`,
		procedureID, d.Expiry, d.Quantity, d.Unit).Error
}

// loadProcedureDetails reads one procedure's details. Callers that
// rewrite them hold the procedure row's lock, which serialises them.
func loadProcedureDetails(tx *gorm.DB, procedureID uint) (procedureDetails, error) {
	var rows []struct{ Expiry, Quantity, Unit string }
	q := tx.Table("vetapp_private.procedure_details").
		Select(`COALESCE(to_char(expires_on, 'YYYY-MM-DD'), '') AS expiry, COALESCE(quantity::text, '') AS quantity, COALESCE(unit, '') AS unit`).
		Where("procedure_id = ?", procedureID)
	if err := q.Scan(&rows).Error; err != nil || len(rows) == 0 {
		return procedureDetails{}, err
	}
	r := rows[0]
	return procedureDetails{Expiry: r.Expiry, Quantity: trimMoney(r.Quantity), Unit: r.Unit}, nil
}

// attachProcedureDetails fills Expiry / Quantity / Unit on the given
// procedures from one query.
func attachProcedureDetails(db *gorm.DB, procs []models.Procedure) error {
	if len(procs) == 0 {
		return nil
	}
	ids := make([]uint, len(procs))
	for i, p := range procs {
		ids[i] = p.ID
	}
	var rows []struct {
		ProcedureID uint
		Expiry      string
		Quantity    string
		Unit        string
	}
	err := db.Table("vetapp_private.procedure_details").
		Select(`procedure_id, COALESCE(to_char(expires_on, 'YYYY-MM-DD'), '') AS expiry, COALESCE(quantity::text, '') AS quantity, COALESCE(unit, '') AS unit`).
		Where("procedure_id IN ?", ids).Scan(&rows).Error
	if err != nil {
		return err
	}
	byID := make(map[uint]int, len(procs))
	for i, p := range procs {
		byID[p.ID] = i
	}
	for _, r := range rows {
		if i, ok := byID[r.ProcedureID]; ok {
			procs[i].Expiry, procs[i].Quantity, procs[i].Unit = r.Expiry, trimMoney(r.Quantity), r.Unit
		}
	}
	return attachVisitLines(db, ids, byID, procs)
}

// attachOne is attachProcedureDetails for a single procedure.
func attachOne(db *gorm.DB, p *models.Procedure) error {
	s := []models.Procedure{*p}
	if err := attachProcedureDetails(db, s); err != nil {
		return err
	}
	*p = s[0]
	return nil
}
