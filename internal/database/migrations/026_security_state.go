package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{
		ID: "026_security_state",
		Up: func(db *gorm.DB) error {
			return db.Exec(`
				CREATE TABLE vetapp_private.auth_sessions (
					id TEXT PRIMARY KEY,
					user_id BIGINT NOT NULL,
					refresh_hash BYTEA NOT NULL,
					expires_at TIMESTAMPTZ NOT NULL
				);
				CREATE INDEX auth_sessions_user ON vetapp_private.auth_sessions (user_id);
				CREATE INDEX auth_sessions_expiry ON vetapp_private.auth_sessions (expires_at);
				CREATE TABLE vetapp_private.request_limits (
					scope TEXT NOT NULL,
					key_hash BYTEA NOT NULL,
					attempts INTEGER NOT NULL,
					expires_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (scope, key_hash)
				);
				CREATE INDEX request_limits_expiry ON vetapp_private.request_limits (expires_at);
				ALTER TABLE vetapp_private.auth_sessions ENABLE ROW LEVEL SECURITY;
				ALTER TABLE vetapp_private.request_limits ENABLE ROW LEVEL SECURITY;
				REVOKE ALL ON vetapp_private.auth_sessions, vetapp_private.request_limits FROM PUBLIC;
			`).Error
		},
	})
}
