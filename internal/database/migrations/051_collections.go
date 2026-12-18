package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{ID: "051_collections", Up: func(db *gorm.DB) error {
		return db.Exec(`CREATE TABLE vetapp_private.collections (
  payment_id bigint PRIMARY KEY, -- paymethod.id; no FK: paymethod is synced
  zip text NOT NULL, paid_on date NOT NULL, amount bigint NOT NULL CHECK(amount>=0), procedure_ids jsonb NOT NULL
 );
 CREATE INDEX collections_period ON vetapp_private.collections(zip,paid_on);
 ALTER TABLE vetapp_private.collections ENABLE ROW LEVEL SECURITY;
 REVOKE ALL ON vetapp_private.collections FROM PUBLIC;`).Error
	}})
}
