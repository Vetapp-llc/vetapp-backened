package migrations

import (
	"fmt"

	"gorm.io/gorm"
)

// 048 and 054 put app-only columns on synced tables (vetapp_branch on
// vaccination / paymethod / shop, vetapp_start / vetapp_end /
// vetapp_joint_vet on vaccination, vetapp_minutes on operationdate).
// The old site has no such columns and cmd/sync copies only the shared
// ones — but track_app_change (029) compared whole rows, so setting one of
// them on a row that came from MySQL would mark the row as edited in the
// app and stop the nightly refresh for it. They are bookkeeping now.
func init() {
	Register(Migration{
		ID: "057_sync_ignore_app_columns",
		Up: func(db *gorm.DB) error {
			return db.Exec(fmt.Sprintf(`CREATE OR REPLACE FUNCTION track_app_change() RETURNS trigger AS $$
				DECLARE
					rid BIGINT;
					base JSONB;
					bookkeeping TEXT[] := ARRAY['password_hash', 'last_login', 'refreshToken', 'fcm_token', 'emailVerified', 'phoneVerified',
						'vetapp_branch', 'vetapp_start', 'vetapp_end', 'vetapp_joint_vet', 'vetapp_minutes'];
				BEGIN
					IF current_setting('vetapp.sync', true) = 'on' THEN
						RETURN NULL;
					END IF;
					IF TG_OP = 'DELETE' THEN rid := OLD.id; ELSE rid := NEW.id; END IF;
					IF rid >= %d THEN
						RETURN NULL; -- the app's own range; MySQL never has these ids
					END IF;
					IF TG_OP = 'UPDATE' AND (to_jsonb(NEW) - bookkeeping) = (to_jsonb(OLD) - bookkeeping) THEN
						RETURN NULL;
					END IF;
					IF TG_OP IN ('UPDATE', 'DELETE') THEN
						base := to_jsonb(OLD);
					END IF;
					INSERT INTO app_changes (table_name, row_id, op, base_row) VALUES (TG_TABLE_NAME, rid, lower(TG_OP), base)
					ON CONFLICT (table_name, row_id) DO UPDATE SET op = EXCLUDED.op, changed_at = NOW();
					RETURN NULL;
				END
				$$ LANGUAGE plpgsql`, AppIDBase)).Error
		},
	})
}
