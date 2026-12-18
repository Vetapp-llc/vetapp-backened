package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{ID: "052_split_collection", Up: func(db *gorm.DB) error {
		return db.Exec("ALTER TABLE vetapp_private.collections ADD COLUMN IF NOT EXISTS card_payment_id bigint UNIQUE").Error
	}})
}
