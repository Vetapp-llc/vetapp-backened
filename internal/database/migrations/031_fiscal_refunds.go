package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{
		ID: "031_fiscal_refunds",
		Up: func(db *gorm.DB) error {
			return db.Exec(`
    ALTER TABLE vetapp_private.cashiers ADD COLUMN IF NOT EXISTS can_refund boolean NOT NULL DEFAULT false;
    ALTER TABLE vetapp_private.registers ADD COLUMN IF NOT EXISTS refund_agent boolean NOT NULL DEFAULT false;
    ALTER TABLE vetapp_private.fiscal_sales
      ADD COLUMN IF NOT EXISTS refund_of text REFERENCES vetapp_private.fiscal_sales(id),
      ADD COLUMN IF NOT EXISTS refund_owner bigint, ADD COLUMN IF NOT EXISTS reservation text;
    CREATE UNIQUE INDEX IF NOT EXISTS fiscal_one_return ON vetapp_private.fiscal_sales(refund_of) WHERE refund_of IS NOT NULL;
    CREATE UNIQUE INDEX IF NOT EXISTS fiscal_one_reservation ON vetapp_private.fiscal_sales(zip) WHERE refund_owner IS NOT NULL;
   `).Error
		},
	})
}
