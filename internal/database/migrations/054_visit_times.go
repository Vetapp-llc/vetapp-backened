package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{ID: "054_visit_times", Up: func(db *gorm.DB) error {
		return db.Exec(`BEGIN; SET LOCAL lock_timeout = '5s';
 ALTER TABLE operationdate ADD COLUMN IF NOT EXISTS vetapp_minutes integer NOT NULL DEFAULT 30;
 ALTER TABLE vaccination ADD COLUMN IF NOT EXISTS vetapp_start text NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS vetapp_end text NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS vetapp_joint_vet text NOT NULL DEFAULT '';
 COMMIT;`).Error
	}})
}
