package migrations

import "gorm.io/gorm"

// A blank unit keeps existing products retail-only. Never guess a pack conversion.
func init() {
	Register(Migration{ID: "055_clinical_stock", Up: func(db *gorm.DB) error {
		return db.Exec(`BEGIN; SET LOCAL lock_timeout = '5s';
 ALTER TABLE shop_products ALTER COLUMN quantity TYPE numeric(15,3), ADD COLUMN clinical_unit text NOT NULL DEFAULT '';
 CREATE TABLE vetapp_private.stock_usage (
 procedure_id bigint NOT NULL, source text NOT NULL CHECK(source IN ('clinical','lines')),
 product_id bigint NOT NULL REFERENCES shop_products(id) ON DELETE RESTRICT,
 quantity numeric(15,3) NOT NULL CHECK(quantity>0), PRIMARY KEY(procedure_id,source,product_id));
 CREATE INDEX stock_usage_product ON vetapp_private.stock_usage(product_id);
 ALTER TABLE vetapp_private.stock_usage ENABLE ROW LEVEL SECURITY;
 REVOKE ALL ON vetapp_private.stock_usage FROM PUBLIC;
 COMMIT;`).Error
	}})
}
