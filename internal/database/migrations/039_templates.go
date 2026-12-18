package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{ID: "039_templates", Up: func(db *gorm.DB) error {
		return db.Exec(`CREATE TABLE vetapp_private.templates (
 id BIGSERIAL PRIMARY KEY, zip text NOT NULL, author bigint NOT NULL,
 name text NOT NULL, kind text NOT NULL, species text NOT NULL, shared boolean NOT NULL,
 payload jsonb NOT NULL);
 CREATE INDEX templates_clinic ON vetapp_private.templates(zip,kind);
 ALTER TABLE vetapp_private.templates ENABLE ROW LEVEL SECURITY;
 REVOKE ALL ON vetapp_private.templates FROM PUBLIC;`).Error
	}})
}
