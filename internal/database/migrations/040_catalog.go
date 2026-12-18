package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{ID: "040_catalog", Up: func(db *gorm.DB) error {
		return db.Exec(`CREATE TABLE vetapp_private.catalog (
price_id bigint PRIMARY KEY, zip text NOT NULL, metadata jsonb NOT NULL);
ALTER TABLE vetapp_private.catalog ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON vetapp_private.catalog FROM PUBLIC;`).Error
	}})
}
