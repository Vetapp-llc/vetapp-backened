# Sync: MySQL (live PHP app) ⇄ Supabase (new stack)

The PHP app and its MySQL database are **production**, and clinics also
work in the new stack (Go backend, portal, mobile app). `cmd/sync` keeps
the two in step until the old stack retires.

## Run it

```bash
go run ./cmd/sync --two-way --dry-run  # see what would change, both directions
go run ./cmd/sync --two-way --anytime  # the nightly job, by hand (outside 03:00–06:00)
go run ./cmd/sync --update             # one way only: MySQL → Supabase
```

The nightly job (`--two-way`) runs on Railway at **00:00 UTC = 04:00
Tbilisi**, when clinics are closed — see [Nightly job](#nightly-job).

**Use `--update` while the PHP app is still live.** Plain incremental
mode compares ids only, so a row edited upstream after it first synced
is never refreshed. Measured on 2026-07-27, before `--update` existed:
592 of 31,958 pets (1.9%) had drifted, including **388 microchip
numbers** present in MySQL but blank in Supabase, because the chip was
registered after the pet first synced. A microchip is a pet's legal
identifier.

| Mode | Copies | Use when |
|---|---|---|
| (default) | rows whose id is missing from PG | append-only tables |
| `--update` | missing rows **and** rows edited upstream | **routine, while PHP is live** |
| `--full` | TRUNCATE + everything (implies `--update`); refuses if new-app data exists | rebuilding from scratch |
| `--relocate-app-rows` | moves pre-016 app rows into the app id range | once, after deploying migration 016 |
| `--dry-run` | nothing; prints the diff | always, before a real run |
| `--push` | first writes the new app's work to MySQL, then syncs as asked | see [Two-way](#two-way---push) |
| `--two-way` | `--push --update` | **the nightly job** |
| `--undo-run <id>` | reverses one push run from its log | something went wrong |

## Work done in the new app is kept (migration 016)

MySQL stays the source of truth for rows that come from it, but the sync no
longer destroys what the new app does:

| New app does | Before | Now |
|---|---|---|
| Edits a row that came from MySQL | reverted by the next `--update` | kept; the sync skips that row |
| Deletes a row that came from MySQL | re-inserted as "missing" | stays deleted |
| Creates a row | took the next id after MySQL's highest, so it was overwritten once PHP issued that id | gets an id from 1,000,000,000 up, which MySQL never reaches |

How: a trigger on every legacy table the app writes to records each app-side
edit or delete in `app_changes`; the sync skips those rows and re-applies the
deletes. The sync marks its own writes (`SET LOCAL vetapp.sync = 'on'`) so they
are not recorded. Updates that only touch login bookkeeping (`last_login`,
`password_hash`, push/refresh tokens, verification flags) are not edits.

App writes and sync writes on the same table take turns (migration 017): each
app statement takes a shared per-table lock before touching rows, each sync batch
takes it exclusively. Without this, an app edit committing while a sync statement
waited on that row was overwritten anyway (reproduced before the fix). App writes
wait at most one sync batch, a few milliseconds.

Every run ends with a "Kept the new app's version" section listing how many
MySQL rows were skipped per table.

Without `--push`, sync is one way: PHP users do not see anything done in
the new app. `--push` (below) closes that gap.

### Rows created before migration 016

Rows the app created earlier sit just above MySQL's highest id and will still
be overwritten when PHP reaches them. Every run lists them
(`WARN … created by the app before migration 016`). Move them into the app range:

```bash
go run ./cmd/sync --update --relocate-app-rows
```

References to a moved row are updated in the same transaction (a pet's
procedures, appointments, allergies, home procedures, payments and files; a
member's records and uploads). A moved **pet gets a new id**, so any QR tag
already printed for it must be reprinted.

Run it **once, right after deploying migrations 016/017**. Rows are detected by
being above MySQL's current highest id; an app row whose id MySQL has *already*
issued cannot be told apart from the MySQL row and has already been (or will be)
overwritten. Those need manual reconciliation: compare `--dry-run`'s per-table
"PG has N extra" counts with the rows the app is known to have created.

### `--full` refuses to erase app data

`--full` truncates every table. It now aborts if any new-app data exists; pass
`--discard-app-data` only when losing it is intended.

**At cutover, run a final `--update`, not `--full`,** then stop writing to MySQL.

## Two-way (`--push`)

`--push` writes what was done in the new app to MySQL, so clinics on the
old site see it, then the usual MySQL → Supabase pass runs. Code:
`cmd/sync/push.go`; state: migration 029.

| In the new app | What reaches MySQL |
|---|---|
| A new pet, procedure, home procedure, payment, member… (id ≥ 1,000,000,000) | inserted with a **new MySQL id** (MySQL's AUTO_INCREMENT can't take the app's ids without breaking PHP's own numbering). `vetapp_private.sync_id_map` links the two ids; references (a procedure's pet, its vet…) are translated both ways |
| Later edits to such a row | copied to MySQL; PHP's edits to the copy come back to the app (`pull`) |
| Deleting such a row | the MySQL copy is deleted, unless PHP edited it since |
| Editing a row that came from MySQL | merged **field by field** against the version the edit started from (`app_changes.base_row`): fields only the app changed go to MySQL, fields only PHP changed come to the app |
| Deleting a row that came from MySQL | deleted in MySQL, unless PHP edited it since |

**Conflicts.** A field changed differently in both systems since the last
sync is never overwritten in either direction. The run prints
`CONFLICT …` and leaves both rows alone (an app row that came from MySQL
stays protected). Settle it by making the two rows equal by hand; the next
run notices and moves on.

**Never pushed:**
- Test data: the QA accounts (`*.test@vetapp.ge`, `@example.com`,
  `codex`), personal IDs starting `999`, test clinic `999000999`, and
  everything that belongs to them. Add more with
  `SYNC_PUSH_EXCLUDE=table:appid,table:appid`.
- **Passwords of existing accounts.** MySQL keeps them under two AES keys
  (most rows `DW3Z07FI`, some `RZ8HU1EB`) and people who changed their
  password in the app have a different one there. Copying would silently
  change someone's login on the other system, so each system keeps its own.
  A member whose passwords differ stays protected (`app_changes`) so the
  forward pass doesn't overwrite the app's copy either. An account
  **created** in the app gets its encrypted password in MySQL as is.
- Login bookkeeping (`last_login`, `modified`, `ip`).

**Safety.**
- **Plan first.** The whole run is planned and printed before the first
  write. It is refused, writing nothing, if it would insert more than 300,
  update more than 200 or delete more than 30 MySQL rows, or update more
  than 1000 app rows (`--max-push-*` to raise them deliberately).
- **Quiet hours.** MySQL is written only between 03:00 and 06:00 Tbilisi;
  outside it the push is skipped unless `--anytime` is given.
- **One at a time.** Every non-dry run holds the MySQL lock `vetapp-sync`.
- **Backups.** Every MySQL row is saved to `vetapp_private.sync_push_log`
  before it is changed or deleted. Runs are listed in
  `vetapp_private.sync_runs`.
- **Undo.** `go run ./cmd/sync --undo-run <run id> [--dry-run]` reverses a
  run, newest first. Rows someone changed after the run are left alone and
  reported. Every row the run touched is held as a conflict afterwards
  (legacy rows lose their base), so the next night doesn't quietly redo the
  undone change; an undone insert is pushed again by the next run, so fix
  the cause (or pause the job) first.
- **Crash-safe inserts.** The legacy tables are MyISAM (no transactions).
  An insert is recorded as `pending`, with MySQL's highest id at that moment
  and the values, before it is written. The next run finds an interrupted
  insert among the newer MySQL rows and adopts it; if no newer row exists
  it inserts again; anything else (no exact match among newer rows, or
  several) stops the push and asks for a person. While anything is `pending` the
  forward pass refuses to run (it could import the half-pushed row as a
  duplicate).
- **Guarded writes.** A MySQL update or delete only lands if the row is
  still byte-for-byte what the run read (one statement, so atomic even on
  MyISAM); an app row is changed in a transaction holding the table's sync
  lock, after re-checking it. A row that moved in between is skipped,
  reported, and retried the next night.
- **No guessing on duplicates.** A new app account whose email or personal
  ID already exists in PHP is not copied (reported as a conflict). App rows
  from before migration 016 still in MySQL's id range block the push until
  `--relocate-app-rows` moves them.
- A row MySQL refuses (value too long, …) is reported and skipped; the run
  exits 1 so it shows on Railway, and the forward pass still runs.
- A run that stops part-way for any other reason exits 1 without running
  the forward pass.

Rows edited in the app **before** migration 029 have no recorded base, so
nobody can tell which side changed a differing field: they are reported as
conflicts (and stay protected) until the two rows are made equal by hand.
Guessing "app wins" there could blank a field PHP filled in later.

## Nightly job

Railway service **`vetapp-sync`** (project thorough-art) runs
`./sync --two-way` with cron `0 0 * * *` — 00:00 UTC = 04:00 Tbilisi
(Georgia has no daylight saving), inside the 03:00–06:00 write window.
Started outside that window (a redeploy, "run now"), `--two-way` does
nothing and exits 0; `--anytime` forces a run.
It has `SYNC_MYSQL_DSN` and `SYNC_PG_DSN` set, and is **not** connected
to GitHub: deploy a change with `scripts/deploy-sync.sh` (tests, then
uploads only `go.mod`, `go.sum` and `cmd/sync`). The repo's `railway.json`
is the API's; build, start and cron settings live on the service.

A failed or refused run (or one that skipped a row MySQL refused) exits 1
and shows as a failed cron run; its log has the plan and the conflicts.
Runs are also recorded in `vetapp_private.sync_runs`.

The sync only ever uses `SET LOCAL` (scoped to its own transaction), which
is safe through Supabase's transaction pooler. Never add a plain session
`SET` to this tool: through the pooler it leaks onto the app's connections
(that took login down on 2026-12-06; see `scripts/check-login-health.sh`).

## What the tool handles

- **Passwords** are re-encrypted from `SYNC_MYSQL_SALT` to
  `SYNC_PG_SALT` where they decrypt under the former, and copied as they
  are otherwise (most MySQL rows already use the Supabase key). The
  backend's `AES_SALT` must match the Supabase salt or no migrated customer
  can log in — both values are in the deployment environment, not in this
  repo.
- **Binary columns** (AES ciphertext in `*.password`) are passed
  through as bytes. Forcing them through a Go string produced invalid
  UTF-8 that Postgres rejected (SQLSTATE 22021) — it silently failed
  the admin row on every run for weeks.
- **Composite primary keys.** The upsert conflict target is read from
  the Postgres catalog per table. `memberlogin_options` is keyed on
  `(foreign_id, key)`; assuming `id` failed all 83 of its rows.
- **Identity sequences** are fast-forwarded after every run. An
  explicit-id INSERT never advances a Postgres sequence, so without
  this the next natural INSERT collides — this broke pet creation and
  procedure recording entirely in July 2026.
- **Row-level errors are logged**, not just counted. The previous
  behaviour hid real failures behind a bare error count.

## Expected post-sync warnings

```
WARN prices       MySQL=115     PG=132     (diff=-17)
WARN vaccination  MySQL=146293  PG=146294  (diff=-1)
```

Postgres having **more** rows than MySQL is normal — those are records
created by the new backend during development. Postgres having
**fewer** is a real problem: it means rows failed to copy.

A healthy run reports `missing-from-PG = 0` for every table.
