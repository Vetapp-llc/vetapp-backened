package migrations

import "gorm.io/gorm"

// Clinic photos and vets' own photos. The images live in Supabase
// Storage; this app-only table maps a clinic (zip) or a member (id) to
// its current object, so the two-way sync never sees it.
func init() {
	Register(Migration{
		ID: "033_profile_photos",
		Up: func(db *gorm.DB) error {
			return db.Exec(`
				CREATE TABLE vetapp_private.profile_photos (
					owner_kind TEXT NOT NULL CHECK (owner_kind IN ('clinic', 'member')),
					owner_ref TEXT NOT NULL,
					object_key TEXT NOT NULL,
					updated_by BIGINT NOT NULL,
					updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
					PRIMARY KEY (owner_kind, owner_ref)
				);
				ALTER TABLE vetapp_private.profile_photos ENABLE ROW LEVEL SECURITY;
				REVOKE ALL ON vetapp_private.profile_photos FROM PUBLIC;
			`).Error
		},
	})
}
