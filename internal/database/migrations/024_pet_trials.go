package migrations

import "gorm.io/gorm"

// 024 — one free trial month per pet.
//
// pet_trials records that a pet's free month was used (keyed by pet, so
// handing the pet to another owner doesn't unlock a second trial). The
// activation itself is the usual pets.status = 1 / pets.birth2 = expiry.
// App-only table (not in MySQL): no app_changes trigger, RLS on like the
// other app-only tables.
func init() {
	Register(Migration{
		ID: "024_pet_trials",
		Up: func(db *gorm.DB) error {
			return db.Exec(`
				CREATE TABLE IF NOT EXISTS pet_trials (
					pet_id            BIGINT PRIMARY KEY,
					owner_personal_id TEXT NOT NULL,
					started_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
					expires_on        TEXT NOT NULL
				);
				ALTER TABLE pet_trials ENABLE ROW LEVEL SECURITY;
				DO $$
				BEGIN
					IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'anon') THEN
						REVOKE ALL ON pet_trials FROM anon, authenticated;
					END IF;
				END $$;
			`).Error
		},
	})
}
