package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{ID: "044_booking_branch", Up: func(db *gorm.DB) error {
		return db.Exec(`CREATE TABLE vetapp_private.booking_branch(appointment bigint primary key, zip text not null, branch text not null);
 ALTER TABLE vetapp_private.booking_branch ENABLE ROW LEVEL SECURITY;
 REVOKE ALL ON vetapp_private.booking_branch FROM PUBLIC;`).Error
	}})
}
