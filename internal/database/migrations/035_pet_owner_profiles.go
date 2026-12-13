package migrations

import "gorm.io/gorm"

// Pet and owner card fields the PHP schema has no columns for
// (handlers/pet_profile.go, handlers/owner_profile.go):
//
//   - pet_profiles: weight and death, facts about the animal shared by
//     every clinic that can open it.
//   - clinic_pet_notes / clinic_owner_profiles: one clinic's own notes,
//     address and standing discount. Another clinic never sees them.
//
// App-only tables: the two-way sync never sees vetapp_private, so the
// legacy site neither receives nor overwrites them. No foreign keys to
// pets: the sync may rewrite pet rows, and a card note must not vanish
// with them.
func init() {
	Register(Migration{
		ID: "035_pet_owner_profiles",
		Up: func(db *gorm.DB) error {
			return db.Exec(`
				CREATE TABLE vetapp_private.pet_profiles (
					pet_id BIGINT PRIMARY KEY,
					weight_kg NUMERIC(6,2) CHECK (weight_kg > 0 AND weight_kg < 1000),
					died BOOLEAN NOT NULL DEFAULT false,
					died_on DATE,
					updated_by BIGINT NOT NULL,
					updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
					CHECK (died OR died_on IS NULL)
				);
				CREATE TABLE vetapp_private.clinic_pet_notes (
					zip TEXT NOT NULL,
					pet_id BIGINT NOT NULL,
					notes TEXT NOT NULL,
					updated_by BIGINT NOT NULL,
					updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
					PRIMARY KEY (zip, pet_id)
				);
				CREATE TABLE vetapp_private.clinic_owner_profiles (
					zip TEXT NOT NULL,
					personal_id TEXT NOT NULL,
					address TEXT NOT NULL DEFAULT '',
					discount_pct SMALLINT NOT NULL DEFAULT 0 CHECK (discount_pct BETWEEN 0 AND 100),
					notes TEXT NOT NULL DEFAULT '',
					updated_by BIGINT NOT NULL,
					updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
					PRIMARY KEY (zip, personal_id)
				);
				ALTER TABLE vetapp_private.pet_profiles ENABLE ROW LEVEL SECURITY;
				ALTER TABLE vetapp_private.clinic_pet_notes ENABLE ROW LEVEL SECURITY;
				ALTER TABLE vetapp_private.clinic_owner_profiles ENABLE ROW LEVEL SECURITY;
				REVOKE ALL ON vetapp_private.pet_profiles, vetapp_private.clinic_pet_notes,
					vetapp_private.clinic_owner_profiles FROM PUBLIC;
			`).Error
		},
	})
}
