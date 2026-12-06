#!/usr/bin/env bash
# check-login-health.sh — detects the "clinics can't log in" outage.
#
# Why this exists: on 2026-12-06 the Supabase DB ended up in a read-only
# state (a session `default_transaction_read_only=on` leaked through the
# transaction pooler onto the app's connections). Every login then failed
# because the login path must WRITE (rate-limit counter + last_login), and
# the API returned 503 {"error":"try again later"}. Nothing alerted us
# until a clinic complained.
#
# This probe hits ONLY the public login endpoint with throwaway credentials.
# It never touches the database directly, so it is completely safe to run
# anywhere, as often as you like (e.g. from cron / an uptime monitor).
#
# Exit codes:  0 = healthy (DB is accepting writes)
#              1 = DB WRITE BROKEN (read-only / 503)  -> clinics can't log in
#              2 = API unreachable
#
# Usage:  scripts/check-login-health.sh
#         API=https://your-host scripts/check-login-health.sh

set -u
API="${API:-https://vetapp-backened-production-00e8.up.railway.app}"
EMAIL="healthprobe+$(date +%s)@vetapp.invalid"   # never a real account
ATTEMPTS="${ATTEMPTS:-5}"

readonly_hits=0
write_ok=0
unreachable=0

for i in $(seq 1 "$ATTEMPTS"); do
  body=$(curl -s --max-time 10 -w $'\n%{http_code}' -X POST "$API/api/auth/login" \
    -H 'Content-Type: application/json' \
    --data-binary "{\"email\":\"$EMAIL\",\"password\":\"x\"}" 2>/dev/null)
  code=$(printf '%s' "$body" | tail -1)
  text=$(printf '%s' "$body" | sed '$d')

  case "$code" in
    # 503 + "try again later" is the read-only / DB-write-failure signature.
    503) if printf '%s' "$text" | grep -q 'try again later'; then
           readonly_hits=$((readonly_hits+1))
         fi ;;
    # 401 (bad creds), 429 (rate limited), 200 all mean the write for the
    # rate-limit counter SUCCEEDED -> the DB is read/write.
    401|429|200) write_ok=$((write_ok+1)) ;;
    000) unreachable=$((unreachable+1)) ;;
    *) echo "  unexpected HTTP $code: $(printf '%s' "$text" | head -c 120)" ;;
  esac
done

ts=$(date '+%Y-%m-%d %H:%M:%S')
if [ "$write_ok" -gt 0 ] && [ "$readonly_hits" -eq 0 ]; then
  echo "[$ts] OK — login works, DB is accepting writes (write_ok=$write_ok/$ATTEMPTS)"
  exit 0
elif [ "$readonly_hits" -gt 0 ]; then
  echo "[$ts] ALERT — DB is READ-ONLY, clinics CANNOT log in (503=$readonly_hits/$ATTEMPTS)."
  echo "        Fix: a session set default_transaction_read_only=on leaked through the"
  echo "        Supabase pooler, or the Supabase project is in read-only mode."
  echo "        See scripts/README or the git history of this file."
  exit 1
else
  echo "[$ts] ALERT — login API unreachable (unreachable=$unreachable/$ATTEMPTS)."
  exit 2
fi
