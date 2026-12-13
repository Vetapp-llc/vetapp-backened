package migrations

import "gorm.io/gorm"

// Clinic admin mode (handlers/admin_mode.go). clinic_admins lists the
// vets a clinic owner promoted; admin_unlocks holds the one-time code
// and the unlock window of a single sign-in session. App-only tables:
// the two-way sync never sees vetapp_private.
func init() {
	Register(Migration{
		ID: "034_clinic_admin_mode",
		Up: func(db *gorm.DB) error {
			return db.Exec(`
				CREATE TABLE vetapp_private.clinic_admins (
					user_id BIGINT PRIMARY KEY,
					zip TEXT NOT NULL,
					granted_by BIGINT NOT NULL,
					granted_at TIMESTAMPTZ NOT NULL DEFAULT now()
				);
				CREATE TABLE vetapp_private.admin_unlocks (
					session_id TEXT PRIMARY KEY,
					user_id BIGINT NOT NULL,
					code_hash BYTEA,
					tries INTEGER NOT NULL DEFAULT 0,
					code_expires_at TIMESTAMPTZ,
					unlocked_until TIMESTAMPTZ,
					expires_at TIMESTAMPTZ NOT NULL
				);
				CREATE INDEX admin_unlocks_user ON vetapp_private.admin_unlocks (user_id);
				CREATE INDEX admin_unlocks_expiry ON vetapp_private.admin_unlocks (expires_at);
				ALTER TABLE vetapp_private.clinic_admins ENABLE ROW LEVEL SECURITY;
				ALTER TABLE vetapp_private.admin_unlocks ENABLE ROW LEVEL SECURITY;
				REVOKE ALL ON vetapp_private.clinic_admins, vetapp_private.admin_unlocks FROM PUBLIC;
			`).Error
		},
	})
}
