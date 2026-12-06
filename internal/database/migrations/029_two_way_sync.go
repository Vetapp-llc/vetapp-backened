package migrations

import (
	"fmt"

	"gorm.io/gorm"
)

// 029 — state for the two-way sync (cmd/sync --push).
//
// Until now the sync only copied MySQL (the live PHP app) into Supabase,
// so nothing done in the new app reached the PHP side. --push writes the
// new app's work back to MySQL. It needs three things:
//
//  1. The version each app edit started from. When a legacy row is
//     changed in both systems, comparing the app's value and PHP's value
//     with that base decides, column by column, which side changed it —
//     so a PHP edit to one field and an app edit to another both survive,
//     and only a true clash on the same field is held back for review.
//     The trigger records the base only when the entry is created: later
//     app edits of the same row don't move it, because MySQL still has
//     the original. (The push itself moves it forward after a sync.)
//
//  2. sync_id_map: rows the app created (ids from AppIDBase) get a new
//     MySQL id on insert. A MySQL AUTO_INCREMENT can never be moved back
//     down, so writing the app's own id would push PHP's next ids into
//     the app range. The map links the two ids both ways.
//
//  3. sync_push_log: every MySQL row as it was before the sync changed or
//     deleted it, so a whole run can be undone (cmd/sync --undo-run).
//
// All of it lives in vetapp_private, out of reach of Supabase's REST roles.
func init() {
	Register(Migration{
		ID: "029_two_way_sync",
		Up: func(db *gorm.DB) error {
			stmts := []string{
				`ALTER TABLE app_changes ADD COLUMN IF NOT EXISTS base_row JSONB`,
				fmt.Sprintf(`CREATE OR REPLACE FUNCTION track_app_change() RETURNS trigger AS $$
				DECLARE
					rid BIGINT;
					base JSONB;
					bookkeeping TEXT[] := ARRAY['password_hash', 'last_login', 'refreshToken', 'fcm_token', 'emailVerified', 'phoneVerified'];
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
					-- base_row is set only when the entry is created: later edits
					-- start from a row the app already changed, which is not what
					-- MySQL has. Entries from before this migration keep NULL
					-- (the push treats them as conflicts, never guesses).
					RETURN NULL;
				END
				$$ LANGUAGE plpgsql`, AppIDBase),
				`CREATE SCHEMA IF NOT EXISTS vetapp_private`,
				`REVOKE ALL ON SCHEMA vetapp_private FROM PUBLIC`,
				`CREATE TABLE IF NOT EXISTS vetapp_private.sync_id_map (
					table_name       TEXT NOT NULL,
					app_id           BIGINT NOT NULL,
					mysql_id         BIGINT,
					state            TEXT NOT NULL CHECK (state IN ('pending', 'done', 'gone_upstream')),
					mysql_max_before BIGINT,
					intended         JSONB,
					pg_hash          TEXT,
					my_hash          TEXT,
					updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
					PRIMARY KEY (table_name, app_id)
				)`,
				`CREATE UNIQUE INDEX IF NOT EXISTS sync_id_map_mysql_id
					ON vetapp_private.sync_id_map (table_name, mysql_id) WHERE mysql_id IS NOT NULL`,
				`CREATE TABLE IF NOT EXISTS vetapp_private.sync_push_log (
					id         BIGSERIAL PRIMARY KEY,
					run_id     TEXT NOT NULL,
					at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
					table_name TEXT NOT NULL,
					side       TEXT NOT NULL CHECK (side IN ('mysql', 'pg', 'app_changes')),
					action     TEXT NOT NULL,
					row_id     BIGINT,
					app_id     BIGINT,
					before_row JSONB,
					after_row  JSONB,
					note       TEXT
				)`,
				`CREATE INDEX IF NOT EXISTS sync_push_log_run ON vetapp_private.sync_push_log (run_id, id)`,
				`CREATE TABLE IF NOT EXISTS vetapp_private.sync_runs (
					run_id      TEXT PRIMARY KEY,
					started_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
					finished_at TIMESTAMPTZ,
					mode        TEXT NOT NULL,
					status      TEXT NOT NULL,
					summary     JSONB
				)`,
			}
			for _, t := range []string{"sync_id_map", "sync_push_log", "sync_runs"} {
				stmts = append(stmts,
					fmt.Sprintf(`ALTER TABLE vetapp_private.%s ENABLE ROW LEVEL SECURITY`, t),
					fmt.Sprintf(`REVOKE ALL ON vetapp_private.%s FROM PUBLIC`, t))
			}
			for _, s := range stmts {
				if err := db.Exec(s).Error; err != nil {
					return err
				}
			}
			return nil
		},
	})
}
