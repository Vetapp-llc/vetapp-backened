package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{ID: "045_credentials", Up: func(db *gorm.DB) error {
		return db.Exec(`CREATE TABLE vetapp_private.credentials(id bigserial PRIMARY KEY,zip text NOT NULL, vet bigint NOT NULL, object_key text NOT NULL UNIQUE, name text NOT NULL, visible boolean NOT NULL DEFAULT false);
 CREATE INDEX credentials_vet ON vetapp_private.credentials(zip,vet);
 ALTER TABLE vetapp_private.credentials ENABLE ROW LEVEL SECURITY;
 REVOKE ALL ON vetapp_private.credentials FROM PUBLIC;`).Error
	}})
}
