package migrations

import "gorm.io/gorm"

func init() {
	Register(Migration{ID: "043_operations", Up: func(db *gorm.DB) error {
		return db.Exec(`CREATE TABLE vetapp_private.operations(zip text primary key,settings jsonb not null);
 CREATE TABLE vetapp_private.login_log(session_hash text primary key,zip text not null,member bigint not null,peer text not null,started timestamptz default now(),last_seen timestamptz default now());
 CREATE INDEX login_log_clinic ON vetapp_private.login_log(zip,started DESC);
 CREATE TABLE vetapp_private.alerts(id bigserial primary key,zip text not null,kind text not null,pet text not null,vet text not null,appointment bigint,created timestamptz default now(),due timestamptz default now());
 CREATE INDEX alerts_recent ON vetapp_private.alerts(zip,due DESC);
 ALTER TABLE vetapp_private.operations ENABLE ROW LEVEL SECURITY;
 ALTER TABLE vetapp_private.login_log ENABLE ROW LEVEL SECURITY;
 ALTER TABLE vetapp_private.alerts ENABLE ROW LEVEL SECURITY;
 REVOKE ALL ON vetapp_private.operations,vetapp_private.login_log,vetapp_private.alerts FROM PUBLIC;`).Error
	}})
}
