package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{ID: "056_clinic_access", Up: func(db *gorm.DB) error {
		return db.Exec(`
 CREATE TABLE vetapp_private.login_failures (
 identity text PRIMARY KEY, failures int NOT NULL, until_at timestamptz NOT NULL);
 CREATE INDEX login_failure_expiry ON vetapp_private.login_failures(until_at);
 CREATE TABLE vetapp_private.clinic_recovery (
 id text PRIMARY KEY, member bigint NOT NULL, email text NOT NULL, phone text NOT NULL,
 stage text NOT NULL, digest text NOT NULL, attempts int NOT NULL DEFAULT 0, expires timestamptz NOT NULL);
 CREATE INDEX recovery_expiry ON vetapp_private.clinic_recovery(expires);
 CREATE TABLE vetapp_private.clinic_applications (
 id bigserial PRIMARY KEY, clinic text NOT NULL, contact text NOT NULL, address text NOT NULL,
 email text NOT NULL, phone text NOT NULL, password_hash text NOT NULL, consent_at timestamptz NOT NULL DEFAULT now(),
 status text NOT NULL DEFAULT 'pending', decided_by bigint, decided_at timestamptz);
 CREATE UNIQUE INDEX pending_email ON vetapp_private.clinic_applications(email) WHERE status='pending';
 ALTER TABLE vetapp_private.login_failures ENABLE ROW LEVEL SECURITY;
 ALTER TABLE vetapp_private.clinic_recovery ENABLE ROW LEVEL SECURITY;
 ALTER TABLE vetapp_private.clinic_applications ENABLE ROW LEVEL SECURITY;
 REVOKE ALL ON vetapp_private.login_failures,vetapp_private.clinic_recovery,vetapp_private.clinic_applications FROM PUBLIC;
 `).Error
	}})
}
