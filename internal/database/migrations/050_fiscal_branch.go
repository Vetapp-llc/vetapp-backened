package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{ID: "050_fiscal_branch", Up: func(db *gorm.DB) error {
		return db.Exec("ALTER TABLE vetapp_private.fiscal_sales ADD COLUMN IF NOT EXISTS branch text NOT NULL DEFAULT ''").Error
	}})
}
