package itest

import (
	"fmt"
	"net/url"

	"gorm.io/gorm"
	"vetapp-backend/internal/models"
)

// Opt-in empty schema for isolated release tests. Never imports a production
// dump, and refuses remote hosts or a database without the test suffix.
func bootstrapReleaseTestDB(db *gorm.DB, dsn string) error {
	u, err := url.Parse(dsn)
	if err != nil || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost") || (u.Path != "/vetapp_release_test" && u.Path != "/vetapp_ci_test") {
		return fmt.Errorf("bootstrap requires local vetapp_release_test")
	}
	if err := db.AutoMigrate(&models.User{}, &models.Pet{}, &models.Procedure{}, &models.Payment{}, &models.Shop{}, &models.Price{}, &models.Allergy{}, &models.Appointment{}, &models.HomeProcedure{}, &models.HomeProcedureDone{}, &models.Subscription{}, &models.OTP{}, &models.Package{}); err != nil {
		return err
	}
	return db.Exec(`
		ALTER TABLE pets ADD COLUMN IF NOT EXISTS happy TEXT;
		ALTER TABLE memberlogin_members ADD COLUMN IF NOT EXISTS website TEXT, ADD COLUMN IF NOT EXISTS created TIMESTAMP;
		ALTER TABLE payments_ipay ADD COLUMN IF NOT EXISTS created_at TIMESTAMP, ADD COLUMN IF NOT EXISTS updated_at TIMESTAMP,
			ADD COLUMN IF NOT EXISTS transaction_order_id TEXT;
		ALTER TABLE payments_ipay ALTER COLUMN pet_id TYPE BIGINT USING NULLIF(pet_id::text, '')::bigint;
		ALTER TABLE vaccination ALTER COLUMN tp TYPE TEXT USING tp::text;
		CREATE TABLE IF NOT EXISTS alergy (id BIGSERIAL PRIMARY KEY);
		CREATE TABLE IF NOT EXISTS analysefile (id BIGSERIAL PRIMARY KEY, location TEXT, caseid TEXT);
	`).Error
}
