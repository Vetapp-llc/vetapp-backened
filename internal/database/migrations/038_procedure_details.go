package migrations

import "gorm.io/gorm"

// procedure_details: what the legacy `vaccination` row has no columns
// for — a drug's expiry date and the amount given (1 dose, 0.5 tablet,
// 2 ml …). App-only, like the other vetapp_private tables: the two-way
// sync never copies it. No foreign key: the sync may rewrite procedure
// rows; the row is removed with its procedure by the delete handler.
func init() {
	Register(Migration{
		ID: "038_procedure_details",
		Up: func(db *gorm.DB) error {
			return db.Exec(`
				CREATE TABLE vetapp_private.procedure_details (
					procedure_id BIGINT PRIMARY KEY,
					expires_on DATE,
					quantity NUMERIC(10,3) CHECK (quantity > 0 AND quantity < 100000),
					unit TEXT CHECK (char_length(unit) <= 20),
					updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
					CHECK (unit IS NULL OR quantity IS NOT NULL)
				);
				ALTER TABLE vetapp_private.procedure_details ENABLE ROW LEVEL SECURITY;
				REVOKE ALL ON vetapp_private.procedure_details FROM PUBLIC;
			`).Error
		},
	})
}
