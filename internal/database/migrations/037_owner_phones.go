package migrations

import "gorm.io/gorm"

// Contact-only numbers stay out of pets.phone, the registration and SMS source.
func init() {
	Register(Migration{ID: "037_owner_phones", Up: func(db *gorm.DB) error {
		return db.Exec(`ALTER TABLE vetapp_private.clinic_owner_profiles
 ADD COLUMN additional_phones JSONB NOT NULL DEFAULT '[]'::jsonb
 CHECK (jsonb_typeof(additional_phones) = 'array')`).Error
	}})
}
