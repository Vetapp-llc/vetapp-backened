package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{
		ID: "028_apple_refunds",
		Up: func(db *gorm.DB) error {
			return db.Exec(`
				CREATE TABLE IF NOT EXISTS vetapp_private.apple_transaction_refunds (
					environment TEXT NOT NULL CHECK (environment IN ('Production', 'Sandbox')),
					transaction_id TEXT NOT NULL,
					notification_id TEXT NOT NULL,
					signed_at_ms BIGINT NOT NULL,
					revoked BOOLEAN NOT NULL,
					PRIMARY KEY (environment, transaction_id)
				);
				ALTER TABLE vetapp_private.apple_transaction_refunds ENABLE ROW LEVEL SECURITY;
				REVOKE ALL ON vetapp_private.apple_transaction_refunds FROM PUBLIC;
			`).Error
		},
	})
}
