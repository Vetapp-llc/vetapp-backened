package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{ID: "042_team", Up: func(db *gorm.DB) error {
		return db.Exec(`CREATE TABLE vetapp_private.team (
 id bigserial PRIMARY KEY, zip text NOT NULL, vet_id bigint, profile jsonb NOT NULL, UNIQUE(zip,vet_id));
 ALTER TABLE vetapp_private.team ENABLE ROW LEVEL SECURITY;
 REVOKE ALL ON vetapp_private.team FROM PUBLIC;`).Error
	}})
}
