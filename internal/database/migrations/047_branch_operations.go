package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{ID: "047_branch_operations", Up: func(db *gorm.DB) error {
		return db.Exec(`ALTER TABLE vetapp_private.login_log ADD COLUMN IF NOT EXISTS branch text NOT NULL DEFAULT '';
 CREATE TABLE IF NOT EXISTS vetapp_private.expenses(id bigserial PRIMARY KEY,zip text NOT NULL,branch text NOT NULL,member bigint NOT NULL,day date NOT NULL,description text NOT NULL,amount bigint NOT NULL CHECK(amount>0));
 CREATE INDEX IF NOT EXISTS expenses_clinic_day ON vetapp_private.expenses(zip,day);
 ALTER TABLE vetapp_private.expenses ENABLE ROW LEVEL SECURITY;
 REVOKE ALL ON vetapp_private.expenses FROM PUBLIC;`).Error
	}})
}
