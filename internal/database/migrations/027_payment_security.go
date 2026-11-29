package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{
		ID: "027_payment_security",
		Up: func(db *gorm.DB) error {
			return db.Exec(`
				ALTER TABLE payments_ipay
					ADD COLUMN IF NOT EXISTS entitlement_days INTEGER NOT NULL DEFAULT 0,
					ADD COLUMN IF NOT EXISTS gateway_reference TEXT NOT NULL DEFAULT '';
				CREATE TABLE IF NOT EXISTS vetapp_private.apple_purchase_accounts (
					user_id BIGINT NOT NULL,
					pet_id BIGINT NOT NULL,
					token UUID NOT NULL UNIQUE DEFAULT gen_random_uuid(),
					PRIMARY KEY (user_id, pet_id)
				);
				ALTER TABLE vetapp_private.apple_purchase_accounts ENABLE ROW LEVEL SECURITY;
				REVOKE ALL ON vetapp_private.apple_purchase_accounts FROM PUBLIC;
			`).Error
		},
	})
}
