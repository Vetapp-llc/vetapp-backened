package migrations

import "gorm.io/gorm"

// No foreign keys to vaccination / operationdate: those are synced with
// the old site, and cmd/sync renumbers and truncates them (see
// privateReferences in cmd/sync). Rows of deleted visits are removed by
// the handlers.
func init() {
	Register(Migration{ID: "049_visit_progress", Up: func(db *gorm.DB) error {
		return db.Exec(`
 CREATE TABLE vetapp_private.visit_completion(
 procedure_id bigint PRIMARY KEY,
 member bigint NOT NULL, finished_at timestamptz NOT NULL DEFAULT now());
 CREATE TABLE vetapp_private.visit_start(
 appointment bigint PRIMARY KEY,
 member bigint NOT NULL, started_at timestamptz NOT NULL DEFAULT now(),
 day text NOT NULL, slot text NOT NULL, vet text NOT NULL, pet text NOT NULL);
 ALTER TABLE vetapp_private.alerts ADD COLUMN procedure_id bigint;
 ALTER TABLE vetapp_private.visit_completion ENABLE ROW LEVEL SECURITY;
 ALTER TABLE vetapp_private.visit_start ENABLE ROW LEVEL SECURITY;
 REVOKE ALL ON vetapp_private.visit_completion,vetapp_private.visit_start FROM PUBLIC;
 `).Error
	}})
}
