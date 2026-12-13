package migrations

import "gorm.io/gorm"

// Quick sign-in for vets on a clinic computer: a 4-digit PIN per vet,
// usable only from a browser that a clinic account already signed in on
// with its password (a "clinic device"). Both tables are app-only and
// live in vetapp_private, so the two-way sync never sees them.
func init() {
	Register(Migration{
		ID: "032_staff_pins",
		Up: func(db *gorm.DB) error {
			return db.Exec(`
				CREATE TABLE vetapp_private.staff_pins (
					user_id BIGINT PRIMARY KEY,
					pin_hash TEXT NOT NULL,
					failed_attempts INTEGER NOT NULL DEFAULT 0,
					updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
				);
				CREATE TABLE vetapp_private.clinic_devices (
					id TEXT PRIMARY KEY,
					zip TEXT NOT NULL,
					token_hash BYTEA NOT NULL UNIQUE,
					created_by BIGINT NOT NULL,
					created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
					last_used_at TIMESTAMPTZ NOT NULL DEFAULT now(),
					expires_at TIMESTAMPTZ NOT NULL
				);
				CREATE INDEX clinic_devices_expiry ON vetapp_private.clinic_devices (expires_at);
				ALTER TABLE vetapp_private.staff_pins ENABLE ROW LEVEL SECURITY;
				ALTER TABLE vetapp_private.clinic_devices ENABLE ROW LEVEL SECURITY;
				REVOKE ALL ON vetapp_private.staff_pins, vetapp_private.clinic_devices FROM PUBLIC;
			`).Error
		},
	})
}
