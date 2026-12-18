package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{ID: "046_stock_batches", Up: func(db *gorm.DB) error {
		return db.Exec(`ALTER TABLE shop_products ADD COLUMN serial text NOT NULL DEFAULT '', ADD COLUMN expiry text NOT NULL DEFAULT ''`).Error
	}})
}
