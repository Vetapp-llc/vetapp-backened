-- Run with psql under a role that can see all team profiles.
-- Aggregate counts only. Investigate any nonzero result before rollout.
\set ON_ERROR_STOP on
BEGIN READ ONLY;
SELECT to_regclass('vetapp_private.team') IS NOT NULL AS has_team \gset
\if :has_team
SELECT count(*) AS unrecognized_employee_accounts FROM memberlogin_members m
 WHERE m.group_id='5' AND NOT EXISTS (
 SELECT 1 FROM vetapp_private.team t WHERE t.vet_id=m.id AND t.zip=m.zip AND t.profile->>'employee'='true');
\else
SELECT count(*) AS unrecognized_employee_accounts FROM memberlogin_members WHERE group_id='5';
\endif
SELECT count(*) AS ambiguous_active_owner_ids FROM (
 SELECT lower(trim(last_name)) FROM memberlogin_members
 WHERE status='T' AND group_id='1' AND trim(last_name)<>''
 GROUP BY 1 HAVING count(*)>1
) duplicates;
ROLLBACK;
