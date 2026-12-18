package migrations

import "gorm.io/gorm"

// Retain the ID when a location temporarily loses all scheduled staff.
// The legacy booking and reporting tables still use the hospital's local code.
func init() {
	Register(Migration{ID: "053_branch_grants", Up: func(db *gorm.DB) error {
		return db.Exec(`
 CREATE TABLE vetapp_private.branches (
  id bigserial PRIMARY KEY, zip text NOT NULL, code text NOT NULL,
  UNIQUE(zip,code), UNIQUE(zip,id));
 CREATE TABLE vetapp_private.branch_grants (
  zip text NOT NULL, branch_id bigint NOT NULL, user_id bigint NOT NULL,
  team_id bigint NOT NULL REFERENCES vetapp_private.team(id) ON DELETE CASCADE,
  permissions jsonb NOT NULL,
  PRIMARY KEY(user_id,branch_id),
  FOREIGN KEY(zip,branch_id) REFERENCES vetapp_private.branches(zip,id));
 CREATE INDEX branch_grants_team ON vetapp_private.branch_grants(team_id);
 ALTER TABLE vetapp_private.branches ENABLE ROW LEVEL SECURITY;
 ALTER TABLE vetapp_private.branch_grants ENABLE ROW LEVEL SECURITY;
 REVOKE ALL ON vetapp_private.branches,vetapp_private.branch_grants FROM PUBLIC;

 CREATE FUNCTION vetapp_private.update_branch_grants() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
  DELETE FROM vetapp_private.branch_grants WHERE team_id=NEW.id;
  INSERT INTO vetapp_private.branches(zip,code)
   SELECT DISTINCT NEW.zip,s->>'branch' FROM jsonb_array_elements(NULLIF(NEW.profile->'shifts','null')) s
   WHERE coalesce(s->>'branch','')<>'' ORDER BY 2 ON CONFLICT DO NOTHING;
  IF NEW.vet_id IS NOT NULL AND NEW.profile->>'inactive' IS DISTINCT FROM 'true' THEN
   INSERT INTO vetapp_private.branch_grants(zip,branch_id,user_id,team_id,permissions)
    SELECT NEW.zip,b.id,NEW.vet_id,NEW.id,coalesce(NEW.profile->'access'->b.code,'{}'::jsonb)
    FROM vetapp_private.branches b WHERE b.zip=NEW.zip
     AND NEW.profile->'shifts' @> jsonb_build_array(jsonb_build_object('branch',b.code));
  END IF;
  RETURN NEW;
 END $$;
 CREATE TRIGGER sync_branch_grants AFTER INSERT OR UPDATE OF profile,vet_id,zip ON vetapp_private.team
 FOR EACH ROW EXECUTE FUNCTION vetapp_private.update_branch_grants();
 UPDATE vetapp_private.team SET profile=profile;
 `).Error
	}})
}
