package migrations

import "gorm.io/gorm"

// The legacy synchronizer copies only columns shared by both databases.
// Existing records remain unassigned for hospital-wide reporting.
func init() {
	Register(Migration{ID: "048_branch_activity", Up: func(db *gorm.DB) error {
		// Adding a column with a constant default is instant, but it needs a
		// moment's exclusive lock: give up after 5s rather than queue every
		// request behind a long query (the server then fails to boot and the
		// previous deployment keeps serving).
		return db.Exec(`BEGIN; SET LOCAL lock_timeout = '5s';
 ALTER TABLE vetapp_private.alerts ADD COLUMN IF NOT EXISTS branch text NOT NULL DEFAULT '';
 ALTER TABLE shop_products ADD COLUMN IF NOT EXISTS vetapp_branch text NOT NULL DEFAULT '';
 ALTER TABLE shop ADD COLUMN IF NOT EXISTS vetapp_branch text NOT NULL DEFAULT '';
 ALTER TABLE paymethod ADD COLUMN IF NOT EXISTS vetapp_branch text NOT NULL DEFAULT '';
 ALTER TABLE vaccination ADD COLUMN IF NOT EXISTS vetapp_branch text NOT NULL DEFAULT '';
 COMMIT;`).Error
	}})
}
