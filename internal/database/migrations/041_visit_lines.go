package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{ID: "041_visit_lines", Up: func(db *gorm.DB) error {
		return db.Exec(`CREATE TABLE vetapp_private.visit_lines (
 procedure_id bigint PRIMARY KEY, visit_key text NOT NULL, lines jsonb NOT NULL);
 ALTER TABLE vetapp_private.visit_lines ENABLE ROW LEVEL SECURITY;
 REVOKE ALL ON vetapp_private.visit_lines FROM PUBLIC;`).Error
	}})
}
