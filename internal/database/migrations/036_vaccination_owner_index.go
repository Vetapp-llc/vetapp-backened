package migrations

import "gorm.io/gorm"

// The owner card sums an owner's procedures by vaccination.owner (the
// owner recorded on each procedure), so the history stays with the owner
// when a pet changes hands. An index only: the two-way sync copies rows
// and columns, never indexes.
func init() {
	Register(Migration{
		ID: "036_vaccination_owner_index",
		Up: func(db *gorm.DB) error {
			return db.Exec(`CREATE INDEX IF NOT EXISTS idx_vaccination_owner_trim ON vaccination ((TRIM(owner)), sk)`).Error
		},
	})
}
