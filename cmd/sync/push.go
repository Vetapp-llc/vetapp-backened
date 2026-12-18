package main

// --- Two-way sync: writing the new app's work back to MySQL (--push) ---
//
// The forward sync (the rest of this tool) makes Supabase a copy of the
// live PHP app's MySQL database. --push is the other direction: it writes
// to MySQL what was created, edited or deleted in the new app, so clinics
// on the old site see it too. Everything here is written to be boring and
// reversible:
//
//   - Plan first, then act. The whole run is planned before the first
//     write, and refused if it is larger than the caps (a bug or a bad
//     import must not be able to rewrite thousands of PHP rows at night).
//   - MySQL writes only inside the quiet window (03:00–06:00 Tbilisi)
//     unless --anytime is given.
//   - One run at a time: a MySQL named lock covers the whole run.
//   - Every MySQL row is saved to vetapp_private.sync_push_log before it
//     is changed or deleted, and --undo-run <id> reverses a run.
//   - Test accounts, the test clinic and everything hanging off them stay
//     in the new app only.
//   - A field changed on BOTH sides since the last sync is never
//     overwritten in either direction; it is reported and left for a person.
//
// Ids. Rows the app creates have ids from 1,000,000,000 (migration 016).
// MySQL can't take those ids: an explicit insert would move PHP's
// AUTO_INCREMENT into the app range for good. So a pushed row gets a new
// MySQL id, and vetapp_private.sync_id_map links the two. References
// (a procedure's pet, its vet, …) are translated through the map in both
// directions, and the forward sync skips MySQL rows that are mirrors of
// app rows, translating references to them back to app ids.
//
// The legacy pet/procedure tables are MyISAM — no transactions. A row is
// therefore recorded as 'pending' (with MySQL's highest id at that moment
// and the values being written) before the MySQL insert, and completed
// after it. A crash in between is recovered on the next run by finding
// the row among MySQL's newer ids; if that is ambiguous the push stops
// and asks for a person instead of guessing.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // Asia/Tbilisi on a minimal container image

	"github.com/go-sql-driver/mysql"
)

// rejected wraps an error MySQL returned for one statement (a value too
// long, strict-mode type error…). Such a statement wrote nothing, so the
// run reports the row and carries on with the others.
type rejected struct{ err error }

func (r rejected) Error() string { return "MySQL refused it: " + r.err.Error() }

func asRejected(err error) error {
	var me *mysql.MySQLError
	if errors.As(err, &me) {
		return rejected{err}
	}
	return err
}

// pushOrder lists the tables --push writes, parents before children:
// procedures need their pet's MySQL id, a pet's home-procedure log needs
// the home procedure's, lab files need the procedure's.
var pushOrder = []string{
	"memberlogin_members", "pets", "homepro", "pro", "vaccination", "analysefile",
	"operationdate", "eals", "alergy", "paymethod", "payments_ipay", "shop", "prices",
}

// skipPushCols are never pushed, pulled or compared: login bookkeeping
// that both systems write on their own, and the password.
//
// Passwords are kept apart on purpose. MySQL holds them AES-encrypted
// under two different keys (most rows DW3Z07FI, some RZ8HU1EB — the PHP
// portals disagree), and people who changed their password in the new
// app have a different one there. Copying a password across would
// silently change how someone logs in to the other system, so existing
// accounts keep each system's password. Only a NEW account created in
// the app is given one in MySQL (see doInsert): its encrypted value as
// is, under the key most PHP rows use.
var skipPushCols = map[string]map[string]bool{
	"memberlogin_members": {"last_login": true, "modified": true, "ip": true, "password": true},
}

// personalIDCols hold an owner's personal ID (not a row id) — used to keep
// test owners' records out of MySQL.
var personalIDCols = map[string]string{"pets": "uuid", "vaccination": "owner", "operationdate": "owner"}

// testClinicZips are clinic codes whose records stay in the new app.
var testClinicZips = map[string]bool{"999000999": true}

// clinicCols hold a clinic code, whatever the table calls it.
var clinicCols = []string{"zip", "vet", "sk"}

// testPersonalIDPrefix marks test owners' personal IDs (no real Georgian
// personal ID starts with 999).
const testPersonalIDPrefix = "999"

// testEmails are the QA accounts (see vetapp-mobile/creds.txt).
var testEmails = map[string]bool{
	"owner.test@vetapp.ge": true, "vet.test@vetapp.ge": true, "admin.test@vetapp.ge": true,
	"vet2.test@vetapp.ge": true, "vet3.test@vetapp.ge": true, "vet4.test@vetapp.ge": true,
}

// Caps on one run. A normal night moves a handful of rows; anything near
// these means something is wrong, and the run stops before writing.
var (
	maxPushInserts = 300
	maxPushUpdates = 200
	maxPushDeletes = 30
	maxPullUpdates = 1000
)

const quietStartHour, quietEndHour = 3, 6 // Tbilisi, [start, end)

var tbilisi = func() *time.Location {
	loc, err := time.LoadLocation("Asia/Tbilisi")
	if err != nil {
		return time.FixedZone("GET", 4*3600)
	}
	return loc
}()

// refCols[child][column] = parent table, from the references inventory.
var refCols = func() map[string]map[string]string {
	out := map[string]map[string]string{}
	for parent, refs := range references {
		for _, r := range refs {
			if out[r[0]] == nil {
				out[r[0]] = map[string]string{}
			}
			out[r[0]][r[1]] = parent
		}
	}
	return out
}()

// --- Column metadata ---

type colInfo struct {
	name       string
	myType     string // MySQL data_type, lower case
	nullable   bool
	hasDefault bool
	pgType     string // Postgres data_type
}

func (c colInfo) binary() bool {
	return strings.Contains(c.myType, "blob") || strings.Contains(c.myType, "binary")
}

func (c colInfo) myNumeric() bool {
	switch c.myType {
	case "int", "tinyint", "smallint", "mediumint", "bigint", "decimal", "float", "double":
		return true
	}
	return false
}

func (c colInfo) myTemporal() bool {
	return c.myType == "date" || c.myType == "datetime" || c.myType == "timestamp"
}

func (c colInfo) pgText() bool {
	return c.pgType == "text" || strings.HasPrefix(c.pgType, "character")
}

type tableMeta struct {
	name string
	cols []colInfo // in both databases, minus id and skipPushCols, sorted by name
}

func (m *tableMeta) col(name string) (colInfo, bool) {
	for _, c := range m.cols {
		if c.name == name {
			return c, true
		}
	}
	return colInfo{}, false
}

func loadTableMeta(my, pg *sql.DB, table string) (*tableMeta, error) {
	pgTypes := map[string]string{}
	rows, err := pg.Query(`SELECT column_name, data_type FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = $1`, table)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var n, t string
		if err := rows.Scan(&n, &t); err != nil {
			rows.Close()
			return nil, err
		}
		pgTypes[n] = t
	}
	rows.Close()

	rows, err = my.Query(`SELECT column_name, data_type, is_nullable, column_default IS NOT NULL
		FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ?`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := &tableMeta{name: table}
	for rows.Next() {
		var c colInfo
		var nullable string
		if err := rows.Scan(&c.name, &c.myType, &nullable, &c.hasDefault); err != nil {
			return nil, err
		}
		c.myType = strings.ToLower(c.myType)
		c.nullable = nullable == "YES"
		pt, inPG := pgTypes[c.name]
		if !inPG || strings.EqualFold(c.name, "id") || skipPushCols[table][c.name] {
			continue
		}
		c.pgType = pt
		m.cols = append(m.cols, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(m.cols) == 0 {
		return nil, fmt.Errorf("%s: no shared columns", table)
	}
	sort.Slice(m.cols, func(i, j int) bool { return m.cols[i].name < m.cols[j].name })
	return m, nil
}

// --- Values ---
//
// A row is map[column]any where a value is nil, string or []byte
// (binary columns only: the AES password).

type row = map[string]any

var (
	reDateTime = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2})(:\d{2})?(\.\d+)?(Z|[+-]\d{2}(:?\d{2})?)?$`)
	reDecimal  = regexp.MustCompile(`^-?\d+\.\d+$`)
)

// canon normalises a value for comparison only (never for writing):
// the same instant or number renders differently in MySQL, in Postgres
// and in a JSON snapshot.
func canon(s string) string {
	if m := reDateTime.FindStringSubmatch(s); m != nil {
		sec := m[3]
		if sec == "" {
			sec = ":00"
		}
		return m[1] + " " + m[2] + sec
	}
	if reDecimal.MatchString(s) {
		s = strings.TrimRight(s, "0")
		return strings.TrimSuffix(s, ".")
	}
	return s
}

// cmpVal renders a value for cross-database comparison.
//
// NULL, ” and MySQL's zero date all mean "empty": PHP stores ” or
// 0000-00-00 where Postgres has NULL, and toMySQL writes them that way.
func cmpVal(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		if strings.HasPrefix(x, "0000-00-00") {
			return ""
		}
		return canon(x)
	case []byte:
		return "hex:" + hex.EncodeToString(x)
	}
	return canon(fmt.Sprint(v))
}

// rowHash fingerprints the columns of a row as stored on one side.
func rowHash(m *tableMeta, r row) string {
	h := sha256.New()
	for _, c := range m.cols {
		fmt.Fprintf(h, "%s=%s\x1f", c.name, cmpVal(r[c.name]))
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// toMySQL converts a Postgres-side value for a MySQL column. ok=false
// means "leave the column out" (use MySQL's default).
func toMySQL(c colInfo, v any) (out any, ok bool) {
	if b, isBin := v.([]byte); isBin {
		return b, true
	}
	s, isStr := v.(string)
	if v == nil || (isStr && s == "" && (c.myNumeric() || c.myTemporal())) {
		switch {
		case c.nullable:
			return nil, true
		case c.hasDefault:
			return nil, false
		case c.myNumeric():
			return "0", true
		case c.myType == "date":
			return "0000-00-00", true
		case c.myTemporal():
			return "0000-00-00 00:00:00", true
		default:
			return "", true
		}
	}
	if c.myTemporal() {
		if m := reDateTime.FindStringSubmatch(s); m != nil {
			if c.myType == "date" {
				return m[1], true
			}
			return canon(s), true
		}
	}
	return s, true
}

// toPG converts a MySQL value for a Postgres column.
func toPG(c colInfo, v any) any {
	if b, isBin := v.([]byte); isBin {
		return b
	}
	s, _ := v.(string)
	if v == nil {
		return nil
	}
	if !c.pgText() && (s == "" || strings.HasPrefix(s, "0000-00-00")) {
		return nil
	}
	return s
}

func asID(v any) (int64, bool) {
	s, ok := v.(string)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return n, err == nil
}

// --- Reading rows ---

func idList(ids []int64) string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(s, ",")
}

// readPG returns rows by id. where is a SQL condition on "id".
func readPG(q interface {
	Query(string, ...any) (*sql.Rows, error)
}, m *tableMeta, where string) (map[int64]row, error) {
	exprs := []string{`id::bigint`}
	for _, c := range m.cols {
		if c.pgType == "bytea" {
			exprs = append(exprs, fmt.Sprintf(`encode(%q, 'hex')`, c.name))
		} else {
			exprs = append(exprs, fmt.Sprintf(`%q::text`, c.name))
		}
	}
	rows, err := q.Query(fmt.Sprintf(`SELECT %s FROM %q WHERE %s`, strings.Join(exprs, ", "), m.name, where))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]row{}
	for rows.Next() {
		var id int64
		vals := make([]sql.NullString, len(m.cols))
		dest := []any{&id}
		for i := range vals {
			dest = append(dest, &vals[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		r := row{}
		for i, c := range m.cols {
			switch {
			case !vals[i].Valid:
				r[c.name] = nil
			case c.pgType == "bytea":
				b, _ := hex.DecodeString(vals[i].String)
				r[c.name] = b
			default:
				r[c.name] = vals[i].String
			}
		}
		out[id] = r
	}
	return out, rows.Err()
}

type myQuerier interface {
	Query(string, ...any) (*sql.Rows, error)
}

func readMy(q myQuerier, m *tableMeta, where string) (map[int64]row, error) {
	cols := []string{"`id`"}
	for _, c := range m.cols {
		cols = append(cols, "`"+c.name+"`")
	}
	rows, err := q.Query(fmt.Sprintf("SELECT %s FROM `%s` WHERE %s", strings.Join(cols, ", "), m.name, where))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]row{}
	for rows.Next() {
		var id int64
		vals := make([]sql.RawBytes, len(m.cols))
		dest := []any{&id}
		for i := range vals {
			dest = append(dest, &vals[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		r := row{}
		for i, c := range m.cols {
			switch {
			case vals[i] == nil:
				r[c.name] = nil
			case c.binary():
				r[c.name] = append([]byte(nil), vals[i]...)
			default:
				r[c.name] = string(vals[i])
			}
		}
		out[id] = r
	}
	return out, rows.Err()
}

// --- The id map ---

type mapEntry struct {
	appID, mysqlID int64
	state          string
	mysqlMaxBefore int64
	intended       row
	pgHash, myHash string
}

type idMap struct {
	byApp   map[string]map[int64]*mapEntry
	byMySQL map[string]map[int64]*mapEntry
}

func newIDMap() *idMap {
	return &idMap{byApp: map[string]map[int64]*mapEntry{}, byMySQL: map[string]map[int64]*mapEntry{}}
}

func (im *idMap) put(table string, e *mapEntry) {
	if im.byApp[table] == nil {
		im.byApp[table] = map[int64]*mapEntry{}
		im.byMySQL[table] = map[int64]*mapEntry{}
	}
	im.byApp[table][e.appID] = e
	if e.mysqlID != 0 {
		im.byMySQL[table][e.mysqlID] = e
	}
}

func (im *idMap) drop(table string, e *mapEntry) {
	delete(im.byApp[table], e.appID)
	if e.mysqlID != 0 {
		delete(im.byMySQL[table], e.mysqlID)
	}
}

func syncMapExists(pg *sql.DB) bool {
	var ok bool
	if err := pg.QueryRow(`SELECT to_regclass('vetapp_private.sync_id_map') IS NOT NULL`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func loadIDMap(pg *sql.DB) (*idMap, error) {
	im := newIDMap()
	if !syncMapExists(pg) {
		return im, nil
	}
	rows, err := pg.Query(`SELECT table_name, app_id, COALESCE(mysql_id, 0), state, COALESCE(mysql_max_before, 0),
		COALESCE(intended::text, ''), COALESCE(pg_hash, ''), COALESCE(my_hash, '') FROM vetapp_private.sync_id_map`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t, intended string
		e := &mapEntry{}
		if err := rows.Scan(&t, &e.appID, &e.mysqlID, &e.state, &e.mysqlMaxBefore, &intended, &e.pgHash, &e.myHash); err != nil {
			return nil, err
		}
		if intended != "" {
			e.intended = jsonToRow(intended)
		}
		im.put(t, e)
	}
	return im, rows.Err()
}

// mirrors[table][mysqlID] = appID, for the forward sync: MySQL rows that
// are copies of app rows must not come back as new rows, and references
// to them must point at the app row.
var mirrors = map[string]map[int64]int64{}

func loadMirrors(pg *sql.DB) {
	im, err := loadIDMap(pg)
	if err != nil {
		log.Fatalf("cannot read sync_id_map: %v", err)
	}
	for t, byApp := range im.byApp {
		for _, e := range byApp {
			if e.state == "pending" {
				log.Fatalf("%s app id %d is half-pushed to MySQL (state pending). Run with --push first so it is "+
					"recovered; importing now could copy it back as a duplicate.", t, e.appID)
			}
		}
	}
	n := 0
	for t, byMy := range im.byMySQL {
		for myID, e := range byMy {
			if mirrors[t] == nil {
				mirrors[t] = map[int64]int64{}
			}
			mirrors[t][myID] = e.appID
			n++
		}
	}
	if n > 0 {
		log.Printf("  %d MySQL row(s) are copies of new-app rows and will not be imported again", n)
	}
}

// translateForward rewrites, in rows read from MySQL, references to
// mirrored rows so they point at the app's row.
func translateForward(table string, cols []string, batch [][]interface{}) {
	refs := refCols[table]
	if len(refs) == 0 || len(mirrors) == 0 {
		return
	}
	for i, c := range cols {
		parent, ok := refs[c]
		if !ok || len(mirrors[parent]) == 0 {
			continue
		}
		for _, r := range batch {
			if id, ok := asInt64(r[i]); ok {
				if appID, ok := mirrors[parent][id]; ok {
					r[i] = strconv.FormatInt(appID, 10)
				}
			}
		}
	}
}

// --- JSON snapshots (binary values as {"$hex": …}) ---

func rowToJSON(r row) []byte {
	if r == nil {
		return nil
	}
	o := map[string]any{}
	for k, v := range r {
		if b, ok := v.([]byte); ok {
			o[k] = map[string]string{"$hex": hex.EncodeToString(b)}
		} else {
			o[k] = v
		}
	}
	b, _ := json.Marshal(o)
	return b
}

func jsonToRow(s string) row {
	var o map[string]any
	if json.Unmarshal([]byte(s), &o) != nil {
		return nil
	}
	r := row{}
	for k, v := range o {
		switch x := v.(type) {
		case map[string]any:
			if h, ok := x["$hex"].(string); ok {
				b, _ := hex.DecodeString(h)
				r[k] = b
			}
		case nil:
			r[k] = nil
		case string:
			r[k] = x
		case bool:
			r[k] = strconv.FormatBool(x)
		case float64:
			r[k] = strconv.FormatFloat(x, 'f', -1, 64)
		default:
			r[k] = fmt.Sprint(x)
		}
	}
	return r
}

// baseFromJSON reads an app_changes.base_row (to_jsonb of the Postgres
// row) into the same shape readPG returns.
func baseFromJSON(m *tableMeta, s string) row {
	var o map[string]any
	if json.Unmarshal([]byte(s), &o) != nil {
		return nil
	}
	r := row{}
	for _, c := range m.cols {
		v, ok := o[c.name]
		if !ok {
			continue
		}
		switch x := v.(type) {
		case nil:
			r[c.name] = nil
		case string:
			if c.pgType == "bytea" {
				b, _ := hex.DecodeString(strings.TrimPrefix(x, `\x`))
				r[c.name] = b
			} else {
				r[c.name] = x
			}
		case bool:
			r[c.name] = strconv.FormatBool(x)
		case float64:
			r[c.name] = strconv.FormatFloat(x, 'f', -1, 64)
		default:
			b, _ := json.Marshal(x)
			r[c.name] = string(b)
		}
	}
	return r
}

// --- Test data ---

type exclusions struct {
	personalIDs map[string]bool
	zips        map[string]bool
	rows        map[string]map[int64]string // table → app id → reason
}

func isTestMember(r row) bool {
	s := func(k string) string { v, _ := r[k].(string); return strings.TrimSpace(v) }
	email := strings.ToLower(s("email"))
	switch {
	case testEmails[email], strings.HasSuffix(email, "@example.com"), strings.Contains(email, "codex"):
		return true
	case testClinicZips[s("zip")]:
		return true
	case strings.HasPrefix(s("last_name"), testPersonalIDPrefix):
		return true
	}
	return false
}

func (ex *exclusions) excluded(table string, id int64) (string, bool) {
	r, ok := ex.rows[table][id]
	return r, ok
}

func (ex *exclusions) mark(table string, id int64, reason string) {
	if ex.rows[table] == nil {
		ex.rows[table] = map[int64]string{}
	}
	ex.rows[table][id] = reason
}

// rowExclusion says why a row must stay in the new app, or "".
func (ex *exclusions) rowExclusion(table string, r row) string {
	// The clinic code is "zip" on most tables, "vet" on pets and "sk" on
	// procedures, allergies, operations and tests.
	for _, col := range clinicCols {
		if z, _ := r[col].(string); ex.zips[strings.TrimSpace(z)] {
			return "test clinic " + z
		}
	}
	if col, ok := personalIDCols[table]; ok {
		p, _ := r[col].(string)
		p = strings.TrimSpace(p)
		// 999… is the test personal-ID range, with or without an account.
		if ex.personalIDs[p] || strings.HasPrefix(p, testPersonalIDPrefix) {
			return "test owner " + p
		}
	}
	for col, parent := range refCols[table] {
		if id, ok := asID(r[col]); ok {
			if reason, ok := ex.excluded(parent, id); ok {
				return fmt.Sprintf("%s → %s %d (%s)", col, parent, id, reason)
			}
		}
	}
	return ""
}

func extraExclusions() map[string]map[int64]bool {
	out := map[string]map[int64]bool{}
	for _, item := range strings.Split(os.Getenv("SYNC_PUSH_EXCLUDE"), ",") {
		t, id, ok := strings.Cut(strings.TrimSpace(item), ":")
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			continue
		}
		if out[t] == nil {
			out[t] = map[int64]bool{}
		}
		out[t][n] = true
	}
	return out
}

// --- Merging a legacy row changed on both sides ---

type colChoice int

const (
	keepBoth colChoice = iota // equal already
	takeApp                   // app changed it: write to MySQL
	takePHP                   // PHP changed it: write to Postgres
	clash                     // both changed it differently
)

// decide picks a side for one column from the app value, the PHP value
// and the value both started from. Without a base (an edit made before
// migration 029) nobody can tell which side changed a differing field,
// so it is a clash: guessing "app wins" could blank a microchip PHP
// registered after the app's edit.
func decide(app, php, base string, hasBase bool) colChoice {
	switch {
	case app == php:
		return keepBoth
	case !hasBase:
		return clash
	case php == base:
		return takeApp
	case app == base:
		return takePHP
	}
	return clash
}

// --- The run ---

type pushAction struct {
	kind      string // insert, update, pull, merge, delete, delete_legacy, clear, gone
	table     string
	appID     int64 // Postgres id
	mysqlID   int64
	changedAt time.Time
	note      string
}

type pushStats struct {
	Inserted, Updated, Pulled, Merged, Deleted, Cleared, Conflicts, Excluded, Skipped, Gone int
}

type pusher struct {
	my, pg    *sql.DB
	myConn    *sql.Conn
	runID     string
	meta      map[string]*tableMeta
	im        *idMap
	ex        *exclusions
	plan      []pushAction
	planned   map[string]map[int64]bool // app ids planned for insert
	stats     map[string]*pushStats
	conflicts []string
}

func (p *pusher) st(t string) *pushStats {
	if p.stats[t] == nil {
		p.stats[t] = &pushStats{}
	}
	return p.stats[t]
}

// toMySQLSpace translates a Postgres row's references into MySQL ids.
// unresolved lists references to app rows that have no MySQL id yet.
func (p *pusher) toMySQLSpace(table string, r row) (row, []string) {
	out := row{}
	for k, v := range r {
		out[k] = v
	}
	var unresolved []string
	for col, parent := range refCols[table] {
		id, ok := asID(r[col])
		if !ok || id < appIDBase {
			continue
		}
		if e := p.im.byApp[parent][id]; e != nil && e.state == "done" {
			out[col] = strconv.FormatInt(e.mysqlID, 10)
			continue
		}
		unresolved = append(unresolved, fmt.Sprintf("%s → %s %d", col, parent, id))
	}
	return out, unresolved
}

// toAppSpace translates a MySQL row's references to mirrored rows into app ids.
func (p *pusher) toAppSpace(table string, r row) row {
	out := row{}
	for k, v := range r {
		out[k] = v
	}
	for col, parent := range refCols[table] {
		if id, ok := asID(r[col]); ok {
			if e := p.im.byMySQL[parent][id]; e != nil {
				out[col] = strconv.FormatInt(e.appID, 10)
			}
		}
	}
	return out
}

// diffCols returns the columns where a Postgres-space row (already in
// MySQL space) and a MySQL row differ.
func (p *pusher) diffCols(m *tableMeta, pgRow, myRow row) []string {
	var out []string
	for _, c := range m.cols {
		if cmpVal(pgRow[c.name]) != cmpVal(myRow[c.name]) {
			out = append(out, c.name)
		}
	}
	return out
}

func newRunID() string {
	b := make([]byte, 3)
	rand.Read(b)
	return time.Now().In(tbilisi).Format("20060102-1504") + "-" + hex.EncodeToString(b)
}

type pushResult int

const (
	pushOK      pushResult = iota
	pushSkipped            // not run (outside the quiet window, no migration 029): nothing written
	pushRefused            // planned but refused (caps, unclear state): nothing written
	pushFailed             // stopped part-way: what was done is logged; do NOT run the forward sync
)

// runPush plans and (unless dry-run) carries out one push.
func runPush(my, pg *sql.DB, anytime bool) pushResult {
	log.Println("\n=== Push: new app → MySQL ===")
	if !syncMapExists(pg) {
		if !dryRun {
			log.Println("  vetapp_private.sync_id_map does not exist — deploy the backend (migration 029) first. Push skipped.")
			return pushSkipped
		}
		log.Println("  (migration 029 not deployed yet: planning as if nothing had been pushed before)")
	}
	haveAppChanges = true // migration 029 implies 016/017: take the table locks in execAsSync
	now := time.Now().In(tbilisi)
	if !dryRun && !anytime && (now.Hour() < quietStartHour || now.Hour() >= quietEndHour) {
		log.Printf("  it is %s in Tbilisi; MySQL is written only between %02d:00 and %02d:00 (or pass --anytime). Push skipped.",
			now.Format("15:04"), quietStartHour, quietEndHour)
		return pushSkipped
	}

	p := &pusher{my: my, pg: pg, runID: newRunID(), meta: map[string]*tableMeta{},
		planned: map[string]map[int64]bool{}, stats: map[string]*pushStats{}}
	for _, t := range pushOrder {
		m, err := loadTableMeta(my, pg, t)
		if err != nil {
			log.Printf("  push stopped: %v", err)
			return pushRefused
		}
		p.meta[t] = m
	}
	var err error
	if p.im, err = loadIDMap(pg); err != nil {
		log.Printf("  push stopped: reading sync_id_map: %v", err)
		return pushRefused
	}
	if !p.recoverPending() {
		return pushFailed
	}
	if n := countEarlyRows(my, pg); n > 0 {
		// Their ids are the ones MySQL hands out next: a pushed row would
		// take one, and references to the early row would point at it.
		log.Printf("  push refused: %d app row(s) from before migration 016 still sit in MySQL's id range — run --relocate-app-rows first", n)
		return pushRefused
	}
	if err := p.buildExclusions(); err != nil {
		log.Printf("  push stopped: %v", err)
		return pushRefused
	}
	if err := p.buildPlan(); err != nil {
		log.Printf("  push stopped: %v", err)
		return pushRefused
	}
	p.printPlan()

	var ins, upd, del, pull int
	for _, a := range p.plan {
		switch a.kind {
		case "insert":
			ins++
		case "update", "merge":
			upd++
		case "delete", "delete_legacy":
			del++
		case "pull":
			pull++
		}
	}
	if ins > maxPushInserts || upd > maxPushUpdates || del > maxPushDeletes || pull > maxPullUpdates {
		log.Printf("  REFUSED: this run would insert %d, update %d, delete %d MySQL rows and update %d Postgres rows; "+
			"caps are %d/%d/%d/%d. Nothing was written. Check the plan above; raise the caps with --max-push-* if it is right.",
			ins, upd, del, pull, maxPushInserts, maxPushUpdates, maxPushDeletes, maxPullUpdates)
		p.recordRun("refused")
		return pushRefused
	}
	if dryRun {
		log.Println("  [dry-run] nothing written")
		return pushOK
	}

	// One connection for every MySQL write. (The whole run also holds the
	// 'vetapp-sync' lock; see main.) Times are read and written in the
	// server's own time zone, as PHP and the forward pass see them.
	ctx := contextBackground()
	if p.myConn, err = my.Conn(ctx); err != nil {
		log.Printf("  push stopped: %v", err)
		return pushRefused
	}
	defer p.myConn.Close()
	// Writes go through one connection that holds its own lock: if the
	// connection drops, the lock goes with it and so does every later write.
	var got sql.NullInt64
	if err := p.myConn.QueryRowContext(ctx, `SELECT GET_LOCK('vetapp-sync-push', 0)`).Scan(&got); err != nil || got.Int64 != 1 {
		log.Println("  push stopped: another push holds the MySQL lock 'vetapp-sync-push'")
		return pushRefused
	}
	p.recordRun("running")

	failed, refusedRows := false, 0
	for _, a := range p.plan {
		err := p.execute(a)
		var rj rejected
		switch {
		case err == nil:
		case errors.Is(err, errMoved):
			p.conflict(a.table, a.appID, a.mysqlID, a.kind+" not done: the row changed while the sync ran; next run retries")
		case errors.As(err, &rj):
			refusedRows++
			p.conflict(a.table, a.appID, a.mysqlID, fmt.Sprintf("%s skipped, %v", a.kind, err))
			log.Printf("  SKIP %s %s app id %d: %v", a.kind, a.table, a.appID, err)
		default:
			log.Printf("  ERROR %s %s id=%d: %v — stopping; everything before this is done and logged", a.kind, a.table, a.appID, err)
			failed = true
		}
		if failed {
			break
		}
	}
	p.printSummary()
	for _, c := range p.conflicts {
		log.Printf("    CONFLICT %s", c)
	}
	switch {
	case failed:
		p.recordRun("failed")
		return pushFailed
	case refusedRows > 0:
		p.recordRun("ok_with_skips")
		return pushRefused // exit 1 so the night's run shows as failed; the forward pass still runs
	}
	p.recordRun("ok")
	return pushOK
}

// recoverPending settles inserts interrupted between the MySQL write and
// the map update.
func (p *pusher) recoverPending() bool {
	for t, entries := range p.im.byApp {
		for _, e := range entries {
			if e.state != "pending" {
				continue
			}
			m := p.meta[t]
			if m == nil || e.intended == nil {
				log.Printf("  push stopped: pending %s app id %d has no recorded values — needs a person", t, e.appID)
				return false
			}
			cands, err := readMy(p.my, m, fmt.Sprintf("id > %d", e.mysqlMaxBefore))
			if err != nil {
				log.Printf("  push stopped: %v", err)
				return false
			}
			var match []int64
			for id, r := range cands {
				if len(p.diffIntended(m, e.intended, r)) == 0 {
					match = append(match, id)
				}
			}
			switch len(match) {
			case 0:
				if len(cands) > 0 {
					// Newer rows exist but none matches: it may be there,
					// altered (PHP edited it, MySQL truncated a value). Inserting
					// again could duplicate it.
					log.Printf("  push stopped: pending %s app id %d — no MySQL row above id %d matches it exactly, but %d newer row(s) exist. "+
						"Check them by hand: if it is there, set sync_id_map.mysql_id and state='done'; if not, delete the pending entry.",
						t, e.appID, e.mysqlMaxBefore, len(cands))
					return false
				}
				log.Printf("  recovered: %s app id %d was not written to MySQL; it will be inserted again", t, e.appID)
				if !dryRun {
					p.pg.Exec(`DELETE FROM vetapp_private.sync_id_map WHERE table_name = $1 AND app_id = $2 AND state = 'pending'`, t, e.appID)
				}
				p.im.drop(t, e)
			case 1:
				log.Printf("  recovered: %s app id %d had been written as MySQL id %d", t, e.appID, match[0])
				e.mysqlID, e.state = match[0], "done"
				e.myHash = rowHash(m, cands[match[0]])
				if pgRows, err := readPG(p.pg, m, fmt.Sprintf("id = %d", e.appID)); err == nil && pgRows[e.appID] != nil {
					e.pgHash = rowHash(m, pgRows[e.appID])
				}
				if !dryRun {
					if err := p.saveMap(t, e); err != nil {
						log.Printf("  push stopped: %v", err)
						return false
					}
				}
				p.im.put(t, e)
			default:
				log.Printf("  push stopped: pending %s app id %d matches several MySQL rows %v — needs a person", t, e.appID, match)
				return false
			}
		}
	}
	return true
}

// diffIntended compares recorded insert values with a MySQL row, on text
// columns only (MySQL may round times and numbers on the way in).
func (p *pusher) diffIntended(m *tableMeta, intended, myRow row) []string {
	var out []string
	for _, c := range m.cols {
		if c.binary() || c.myTemporal() || c.myNumeric() {
			continue
		}
		iv, ok := intended[c.name]
		if !ok {
			continue
		}
		a, b := cmpVal(iv), cmpVal(myRow[c.name])
		if a != b {
			out = append(out, c.name)
		}
	}
	return out
}

func (p *pusher) buildExclusions() error {
	p.ex = &exclusions{personalIDs: map[string]bool{}, zips: map[string]bool{}, rows: map[string]map[int64]string{}}
	for z := range testClinicZips {
		p.ex.zips[z] = true
	}
	for t, ids := range extraExclusions() {
		for id := range ids {
			p.ex.mark(t, id, "SYNC_PUSH_EXCLUDE")
		}
	}
	m := p.meta["memberlogin_members"]
	members, err := readPG(p.pg, m, fmt.Sprintf("id >= %d", appIDBase))
	if err != nil {
		return err
	}
	for id, r := range members {
		if !isTestMember(r) {
			continue
		}
		p.ex.mark("memberlogin_members", id, "test account")
		if pid, _ := r["last_name"].(string); strings.TrimSpace(pid) != "" {
			p.ex.personalIDs[strings.TrimSpace(pid)] = true
		}
		if z, _ := r["zip"].(string); strings.TrimSpace(z) != "" && z != "8888888888" {
			p.ex.zips[strings.TrimSpace(z)] = true
		}
	}
	return nil
}

func (p *pusher) add(a pushAction) {
	p.plan = append(p.plan, a)
}

func (p *pusher) buildPlan() error {
	for _, t := range pushOrder {
		m := p.meta[t]
		appRows, err := readPG(p.pg, m, fmt.Sprintf("id >= %d", appIDBase))
		if err != nil {
			return fmt.Errorf("%s: %w", t, err)
		}
		ids := make([]int64, 0, len(appRows))
		for id := range appRows {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

		// Rows the app created.
		var mapped []int64
		for _, id := range ids {
			r := appRows[id]
			if e := p.im.byApp[t][id]; e != nil {
				if e.state == "done" {
					mapped = append(mapped, id)
				}
				continue // gone_upstream: PHP deleted the copy; leave both alone
			}
			if reason, ok := p.ex.excluded(t, id); ok {
				_ = reason
				p.st(t).Excluded++
				continue
			}
			if reason := p.ex.rowExclusion(t, r); reason != "" {
				p.ex.mark(t, id, reason)
				p.st(t).Excluded++
				continue
			}
			if why := p.unplannable(t, r); why != "" {
				p.st(t).Skipped++
				log.Printf("  skip %s %d this run: %s", t, id, why)
				continue
			}
			if t == "memberlogin_members" {
				switch g, _ := r["group_id"].(string); strings.TrimSpace(g) {
				case "5":
					// Reception employees exist only in the new app: the old
					// site has no such role (and they have no PHP password).
					p.ex.mark(t, id, "app-only employee")
					p.st(t).Excluded++
					continue
				case "2":
					// An approved clinic gets its PHP password on first login
					// (the password column is never pushed later): wait for it.
					var pw []byte
					if err := p.pg.QueryRow(`SELECT password FROM memberlogin_members WHERE id = $1`, id).Scan(&pw); err != nil {
						return fmt.Errorf("%s %d: %w", t, id, err)
					}
					if len(pw) == 0 {
						p.st(t).Skipped++
						log.Printf("  skip %s %d this run: clinic account has not signed in yet", t, id)
						continue
					}
				}
				if dup := p.existingAccount(r); dup != "" {
					p.conflict(t, id, 0, "not copied: PHP already has an account with this "+dup+" — merge them by hand")
					continue
				}
			}
			if p.planned[t] == nil {
				p.planned[t] = map[int64]bool{}
			}
			p.planned[t][id] = true
			p.add(pushAction{kind: "insert", table: t, appID: id})
		}

		// Rows already copied: who changed what since?
		if len(mapped) > 0 {
			myIDs := make([]int64, len(mapped))
			for i, id := range mapped {
				myIDs[i] = p.im.byApp[t][id].mysqlID
			}
			myRows, err := readMy(p.my, m, "id IN ("+idList(myIDs)+")")
			if err != nil {
				return fmt.Errorf("%s: %w", t, err)
			}
			for _, id := range mapped {
				e := p.im.byApp[t][id]
				myRow, ok := myRows[e.mysqlID]
				if !ok {
					p.add(pushAction{kind: "gone", table: t, appID: id, mysqlID: e.mysqlID, note: "deleted on the PHP side; the app keeps its row"})
					continue
				}
				appChanged := rowHash(m, appRows[id]) != e.pgHash
				phpChanged := rowHash(m, myRow) != e.myHash
				if appChanged && phpChanged {
					// Both moved — to the same values (a person settled a
					// conflict, or an undo)? Then just record the new state.
					if mr, _ := p.toMySQLSpace(t, appRows[id]); len(p.diffCols(m, mr, myRow)) == 0 {
						p.add(pushAction{kind: "rehash", table: t, appID: id, mysqlID: e.mysqlID, note: "same in both systems"})
						continue
					}
				}
				switch {
				case appChanged && phpChanged:
					p.conflict(t, id, e.mysqlID, "changed in both systems since the last sync — make the two rows equal by hand and the next run picks it up")
				case appChanged:
					p.add(pushAction{kind: "update", table: t, appID: id, mysqlID: e.mysqlID})
				case phpChanged:
					p.add(pushAction{kind: "pull", table: t, appID: id, mysqlID: e.mysqlID})
				}
			}
		}

		// Copies whose app row is gone: the app deleted it.
		for appID, e := range p.im.byApp[t] {
			if e.state != "done" {
				continue
			}
			if _, ok := appRows[appID]; ok {
				continue
			}
			p.add(pushAction{kind: "delete", table: t, appID: appID, mysqlID: e.mysqlID})
		}

		// Legacy (MySQL-origin) rows the app edited or deleted.
		if err := p.planLegacyChanges(t, m); err != nil {
			return fmt.Errorf("%s: %w", t, err)
		}
	}
	// Deletes run last, children first.
	sort.SliceStable(p.plan, func(i, j int) bool {
		di := p.plan[i].kind == "delete" || p.plan[i].kind == "delete_legacy"
		dj := p.plan[j].kind == "delete" || p.plan[j].kind == "delete_legacy"
		if di != dj {
			return !di
		}
		if di {
			return pushIndex(p.plan[i].table) > pushIndex(p.plan[j].table)
		}
		return false
	})
	return nil
}

// existingAccount says which identifier of a new app account PHP already
// has ("email" or "personal ID"), or "".
func (p *pusher) existingAccount(r row) string {
	for col, what := range map[string]string{"email": "email", "last_name": "personal ID"} {
		v, _ := r[col].(string)
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		var n int
		if p.my.QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM memberlogin_members WHERE `%s` = ?", col), v).Scan(&n) == nil && n > 0 {
			return what
		}
	}
	return ""
}

// countEarlyRows counts app rows created before migration 016 (ids above
// MySQL's highest, below the app range); see handleEarlyAppRows.
func countEarlyRows(my, pg *sql.DB) int {
	n := 0
	for _, t := range relocatable {
		var myMax int64
		if err := my.QueryRow(fmt.Sprintf("SELECT COALESCE(MAX(id), 0) FROM `%s`", t)).Scan(&myMax); err != nil {
			continue
		}
		var c int
		if pg.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM %q WHERE id > $1 AND id < $2`, t), myMax, appIDBase).Scan(&c) == nil {
			n += c
		}
	}
	return n
}

func pushIndex(t string) int {
	for i, x := range pushOrder {
		if x == t {
			return i
		}
	}
	return len(pushOrder)
}

// unplannable says why an app row can't be inserted yet (a referenced
// app row has no MySQL id and none is planned), or "".
func (p *pusher) unplannable(table string, r row) string {
	for col, parent := range refCols[table] {
		id, ok := asID(r[col])
		if !ok || id < appIDBase {
			continue
		}
		if e := p.im.byApp[parent][id]; e != nil && e.state == "done" {
			continue
		}
		if p.planned[parent][id] {
			continue
		}
		return fmt.Sprintf("%s → %s %d is not in MySQL", col, parent, id)
	}
	return ""
}

func (p *pusher) conflict(t string, appID, mysqlID int64, why string) {
	p.st(t).Conflicts++
	msg := fmt.Sprintf("%s app id %d / MySQL id %d: %s", t, appID, mysqlID, why)
	p.conflicts = append(p.conflicts, msg)
}

type legacyChange struct {
	id        int64
	op        string
	changedAt time.Time
	base      string
}

func (p *pusher) planLegacyChanges(t string, m *tableMeta) error {
	hasBase := false
	p.pg.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'app_changes' AND column_name = 'base_row')`).Scan(&hasBase)
	q := `SELECT row_id, op, changed_at, '' FROM app_changes WHERE table_name = $1 AND row_id < $2`
	if hasBase {
		q = `SELECT row_id, op, changed_at, COALESCE(base_row::text, '') FROM app_changes WHERE table_name = $1 AND row_id < $2`
	}
	rows, err := p.pg.Query(q, t, appIDBase)
	if err != nil {
		return err
	}
	var changes []legacyChange
	for rows.Next() {
		var c legacyChange
		if err := rows.Scan(&c.id, &c.op, &c.changedAt, &c.base); err != nil {
			rows.Close()
			return err
		}
		changes = append(changes, c)
	}
	rows.Close()
	if len(changes) == 0 {
		return nil
	}
	ids := make([]int64, len(changes))
	for i, c := range changes {
		ids[i] = c.id
	}
	pgRows, err := readPG(p.pg, m, "id IN ("+idList(ids)+")")
	if err != nil {
		return err
	}
	myRows, err := readMy(p.my, m, "id IN ("+idList(ids)+")")
	if err != nil {
		return err
	}
	for _, c := range changes {
		myRow, inMy := myRows[c.id]
		pgRow, inPG := pgRows[c.id]
		var base row
		if c.base != "" {
			base = baseFromJSON(m, c.base)
		}
		switch c.op {
		case "delete":
			switch {
			case !inMy:
				p.add(pushAction{kind: "clear", table: t, appID: c.id, changedAt: c.changedAt, note: "already gone in MySQL"})
			case base == nil:
				p.conflict(t, c.id, c.id, "deleted in the app before migration 029 (no base to check PHP edits against) — left for a person")
			default:
				bm, _ := p.toMySQLSpace(t, base)
				if len(p.diffCols(m, bm, myRow)) > 0 {
					p.conflict(t, c.id, c.id, "deleted in the app but edited in PHP since — left for a person")
					continue
				}
				p.add(pushAction{kind: "delete_legacy", table: t, appID: c.id, mysqlID: c.id, changedAt: c.changedAt})
			}
		default: // update (or a re-insert after a delete)
			if !inPG {
				continue // deleted again since; the delete entry will follow
			}
			if !inMy {
				p.conflict(t, c.id, c.id, "edited in the app but deleted in PHP — left for a person")
				continue
			}
			pm, unresolved := p.toMySQLSpace(t, pgRow)
			var bm row
			if base != nil {
				bm, _ = p.toMySQLSpace(t, base)
			}
			toMy, toPG, clashes := p.mergeCols(m, pm, myRow, bm, unresolved)
			switch {
			case len(clashes) > 0:
				p.conflict(t, c.id, c.id, "same field changed in both systems: "+strings.Join(clashes, ", "))
			case len(toMy) == 0 && len(toPG) == 0 && t == "memberlogin_members" && !p.samePassword(c.id):
				// equal apart from a password changed on one side: stays protected (see clearChange)
			case len(toMy) == 0 && len(toPG) == 0:
				p.add(pushAction{kind: "clear", table: t, appID: c.id, changedAt: c.changedAt, note: "already equal"})
			default:
				p.add(pushAction{kind: "merge", table: t, appID: c.id, mysqlID: c.id, changedAt: c.changedAt,
					note: fmt.Sprintf("to MySQL: %v; to app: %v", toMy, toPG)})
			}
		}
	}
	return nil
}

// mergeCols decides, per column, where a legacy row's value goes.
func (p *pusher) mergeCols(m *tableMeta, pm, myRow, bm row, unresolved []string) (toMy, toPG, clashes []string) {
	for _, c := range m.cols {
		a := cmpVal(pm[c.name])
		b := cmpVal(myRow[c.name])
		base := ""
		if bm != nil {
			base = cmpVal(bm[c.name])
		}
		switch decide(a, b, base, bm != nil) {
		case takeApp:
			toMy = append(toMy, c.name)
		case takePHP:
			toPG = append(toPG, c.name)
		case clash:
			clashes = append(clashes, c.name)
		}
	}
	for _, u := range unresolved {
		col, _, _ := strings.Cut(u, " ")
		for _, c := range toMy {
			if c == col {
				clashes = append(clashes, col+" (references an app row not in MySQL)")
			}
		}
	}
	return
}

func (p *pusher) printPlan() {
	counts := map[string]map[string]int{}
	for _, a := range p.plan {
		if counts[a.table] == nil {
			counts[a.table] = map[string]int{}
		}
		counts[a.table][a.kind]++
	}
	log.Printf("  run %s — plan:", p.runID)
	any := false
	for _, t := range pushOrder {
		c := counts[t]
		s := p.st(t)
		if len(c) == 0 && s.Excluded == 0 && s.Skipped == 0 && s.Conflicts == 0 {
			continue
		}
		any = true
		log.Printf("    %-20s insert %d, update %d, pull %d, merge %d, delete %d, clear %d | kept in app: %d test, %d waiting, %d conflict",
			t, c["insert"], c["update"], c["pull"], c["merge"], c["delete"]+c["delete_legacy"], c["clear"], s.Excluded, s.Skipped, s.Conflicts)
	}
	if !any {
		log.Println("    nothing to do")
	}
	for _, a := range p.plan {
		line := fmt.Sprintf("    %-13s %-20s app id %d", a.kind, a.table, a.appID)
		if a.mysqlID != 0 {
			line += fmt.Sprintf(" ↔ MySQL id %d", a.mysqlID)
		}
		if a.note != "" {
			line += " — " + a.note
		}
		log.Println(line)
	}
	for _, c := range p.conflicts {
		log.Printf("    CONFLICT %s", c)
	}
}

func (p *pusher) printSummary() {
	log.Println("  push done:")
	for _, t := range pushOrder {
		s := p.st(t)
		if *s == (pushStats{}) {
			continue
		}
		log.Printf("    %-20s inserted %d, updated %d, pulled %d, merged %d, deleted %d, cleared %d, conflicts %d",
			t, s.Inserted, s.Updated, s.Pulled, s.Merged, s.Deleted, s.Cleared, s.Conflicts)
	}
}

// --- Carrying out the plan ---

// logAction records one change before it is made (its before_row is the
// backup --undo-run restores) and returns the log entry's id.
func (p *pusher) logAction(table, side, action string, rowID, appID int64, before, after row, note string) error {
	_, err := p.logEntry(table, side, action, rowID, appID, before, after, note)
	return err
}

func (p *pusher) logEntry(table, side, action string, rowID, appID int64, before, after row, note string) (int64, error) {
	var id int64
	err := p.pg.QueryRow(`INSERT INTO vetapp_private.sync_push_log (run_id, table_name, side, action, row_id, app_id, before_row, after_row, note)
		VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb, $9) RETURNING id`,
		p.runID, table, side, action, rowID, appID, nullJSON(rowToJSON(before)), nullJSON(rowToJSON(after)), note).Scan(&id)
	return id, err
}

// dropLog removes the entry of a change that did not happen, so an undo
// can never "restore" a row the run never touched.
func (p *pusher) dropLog(logID int64) {
	p.pg.Exec(`DELETE FROM vetapp_private.sync_push_log WHERE id = $1`, logID)
}

// setAfter stores the row as the change left it, so an undo can tell
// whether anyone changed it since.
func (p *pusher) setAfter(logID int64, after row) error {
	_, err := p.pg.Exec(`UPDATE vetapp_private.sync_push_log SET after_row = $2::jsonb WHERE id = $1`, logID, nullJSON(rowToJSON(after)))
	return err
}

func nullJSON(b []byte) any {
	if b == nil {
		return nil
	}
	return string(b)
}

// mysqlValues converts a MySQL-space row for writing the given columns.
// On INSERT an empty NOT NULL column with a default is left to MySQL; on
// UPDATE it is written as the column type's empty value (the app cleared it).
func (p *pusher) mysqlValues(m *tableMeta, r row, cols []string, insert bool) (names []string, vals []any) {
	for _, name := range cols {
		c, _ := m.col(name)
		if !insert {
			c.hasDefault = false
		}
		if out, ok := toMySQL(c, r[name]); ok {
			names = append(names, name)
			vals = append(vals, out)
		}
	}
	return
}

func allCols(m *tableMeta) []string {
	out := make([]string, len(m.cols))
	for i, c := range m.cols {
		out[i] = c.name
	}
	return out
}

// errMoved: the row changed between our read and our write; nothing was written.
var errMoved = errors.New("changed while the sync ran")

// myGuard is a WHERE clause matching the MySQL row exactly as it was read
// (byte for byte, NULLs included), so a write lands only if nobody changed
// the row in between. One statement, so atomic even on MyISAM.
func myGuard(m *tableMeta, id int64, old row) (string, []any) {
	parts := []string{"id = ?"}
	args := []any{id}
	for _, c := range m.cols {
		parts = append(parts, "BINARY `"+c.name+"` <=> ?")
		args = append(args, old[c.name])
	}
	return strings.Join(parts, " AND "), args
}

// writeMySQL updates the given columns of a MySQL row, if the row is still
// `old`. It returns the row as written.
func (p *pusher) writeMySQL(m *tableMeta, id int64, old, mr row, cols []string) (row, error) {
	names, vals := p.mysqlValues(m, mr, cols, false)
	expected := row{}
	for k, v := range old {
		expected[k] = v
	}
	if len(names) == 0 {
		return expected, nil
	}
	sets := make([]string, len(names))
	for i, n := range names {
		sets[i] = "`" + n + "` = ?"
		if vals[i] == nil {
			expected[n] = nil
		} else {
			expected[n] = fmt.Sprint(vals[i])
		}
	}
	where, wargs := myGuard(m, id, old)
	res, err := p.myExec(fmt.Sprintf("UPDATE `%s` SET %s WHERE %s LIMIT 1", m.name, strings.Join(sets, ", "), where), append(vals, wargs...)...)
	if err != nil {
		return nil, asRejected(err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 { // clientFoundRows: matched rows
		return nil, errMoved
	}
	return expected, nil
}

// deleteMySQL deletes a MySQL row if it is still `old`.
func (p *pusher) deleteMySQL(m *tableMeta, id int64, old row) error {
	where, wargs := myGuard(m, id, old)
	res, err := p.myExec(fmt.Sprintf("DELETE FROM `%s` WHERE %s LIMIT 1", m.name, where), wargs...)
	if err != nil {
		return asRejected(err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errMoved
	}
	return nil
}

// writePG updates the given columns of an app row from a MySQL row
// (references already in app space), as the sync's own write — only if
// the row still hashes to expectHash. The check and the write share one
// transaction holding the table's sync lock (migration 017), which every
// app write waits for, so nothing can slip in between. Returns the row as
// written.
func (p *pusher) writePG(m *tableMeta, id int64, ar row, cols []string, expectHash string) (row, error) {
	tx, err := p.pg.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`SET LOCAL vetapp.sync = 'on'`); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('vetapp-sync|' || $1))`, m.name); err != nil {
		return nil, err
	}
	cur, err := readPG(tx, m, fmt.Sprintf("id = %d", id))
	if err != nil {
		return nil, err
	}
	if cur[id] == nil || rowHash(m, cur[id]) != expectHash {
		return nil, errMoved
	}
	if len(cols) > 0 {
		sets := make([]string, len(cols))
		vals := make([]any, len(cols))
		for i, n := range cols {
			c, _ := m.col(n)
			sets[i] = fmt.Sprintf("%q = $%d", n, i+1)
			vals[i] = toPG(c, ar[n])
		}
		q := fmt.Sprintf(`UPDATE %q SET %s WHERE id = $%d`, m.name, strings.Join(sets, ", "), len(cols)+1)
		if _, err := tx.Exec(q, append(vals, id)...); err != nil {
			return nil, err
		}
	}
	after, err := readPG(tx, m, fmt.Sprintf("id = %d", id))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return after[id], nil
}

func (p *pusher) myExec(q string, args ...any) (sql.Result, error) {
	return p.myConn.ExecContext(contextBackground(), q, args...)
}

func (p *pusher) myRead(m *tableMeta, id int64) (row, error) {
	rows, err := readMy(connQuerier{p.myConn}, m, fmt.Sprintf("id = %d", id))
	if err != nil {
		return nil, err
	}
	return rows[id], nil
}

func (p *pusher) pgRead(m *tableMeta, id int64) (row, error) {
	rows, err := readPG(p.pg, m, fmt.Sprintf("id = %d", id))
	if err != nil {
		return nil, err
	}
	return rows[id], nil
}

// savePending records an insert about to happen. It must create the
// entry: if one already exists, another run is (or was) inserting the
// same row.
func (p *pusher) savePending(t string, e *mapEntry) error {
	res, err := p.pg.Exec(`INSERT INTO vetapp_private.sync_id_map (table_name, app_id, state, mysql_max_before, intended, updated_at)
		VALUES ($1, $2, 'pending', $3, $4::jsonb, NOW()) ON CONFLICT DO NOTHING`,
		t, e.appID, e.mysqlMaxBefore, nullJSON(rowToJSON(e.intended)))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("%s app id %d is already in sync_id_map — another sync run?", t, e.appID)
	}
	return nil
}

func (p *pusher) saveMap(t string, e *mapEntry) error {
	var myID any
	if e.mysqlID != 0 {
		myID = e.mysqlID
	}
	_, err := p.pg.Exec(`INSERT INTO vetapp_private.sync_id_map (table_name, app_id, mysql_id, state, mysql_max_before, intended, pg_hash, my_hash, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8, NOW())
		ON CONFLICT (table_name, app_id) DO UPDATE SET mysql_id = EXCLUDED.mysql_id, state = EXCLUDED.state,
			mysql_max_before = EXCLUDED.mysql_max_before, intended = EXCLUDED.intended,
			pg_hash = EXCLUDED.pg_hash, my_hash = EXCLUDED.my_hash, updated_at = NOW()`,
		t, e.appID, myID, e.state, e.mysqlMaxBefore, nullJSON(rowToJSON(e.intended)), e.pgHash, e.myHash)
	return err
}

func (p *pusher) execute(a pushAction) error {
	m := p.meta[a.table]
	switch a.kind {
	case "insert":
		return p.doInsert(m, a)
	case "update":
		return p.doUpdate(m, a)
	case "pull":
		return p.doPull(m, a)
	case "merge":
		return p.doMerge(m, a)
	case "delete":
		return p.doDelete(m, a)
	case "delete_legacy":
		return p.doDeleteLegacy(m, a)
	case "clear":
		myRow, err := p.myRead(m, a.appID)
		if err != nil {
			return err
		}
		return p.clearChange(a, p.toAppSpace(a.table, myRow))
	case "rehash":
		e := p.im.byApp[a.table][a.appID]
		pgRow, err := p.pgRead(m, a.appID)
		if err != nil || pgRow == nil {
			return err
		}
		myRow, err := p.myRead(m, e.mysqlID)
		if err != nil || myRow == nil {
			return err
		}
		if mr, _ := p.toMySQLSpace(a.table, pgRow); len(p.diffCols(m, mr, myRow)) > 0 {
			return errMoved
		}
		e.pgHash, e.myHash = rowHash(m, pgRow), rowHash(m, myRow)
		return p.saveMap(a.table, e)
	case "gone":
		e := p.im.byApp[a.table][a.appID]
		e.state = "gone_upstream"
		p.st(a.table).Gone++
		if err := p.logAction(a.table, "mysql", "gone_upstream", a.mysqlID, a.appID, nil, nil, a.note); err != nil {
			return err
		}
		return p.saveMap(a.table, e)
	}
	return fmt.Errorf("unknown action %q", a.kind)
}

func (p *pusher) doInsert(m *tableMeta, a pushAction) error {
	pgRow, err := p.pgRead(m, a.appID)
	if err != nil {
		return err
	}
	if pgRow == nil {
		return nil // deleted while we ran
	}
	mr, unresolved := p.toMySQLSpace(a.table, pgRow)
	if len(unresolved) > 0 {
		p.st(a.table).Skipped++
		log.Printf("  skip %s %d: %v", a.table, a.appID, unresolved)
		return nil
	}
	names, vals := p.mysqlValues(m, mr, allCols(m), true)
	if a.table == "memberlogin_members" {
		var pw []byte
		if err := p.pg.QueryRow(`SELECT password FROM memberlogin_members WHERE id = $1`, a.appID).Scan(&pw); err != nil {
			return err
		}
		if len(pw) > 0 {
			names, vals = append(names, "password"), append(vals, pw)
		}
	}
	var maxBefore int64
	if err := p.myConn.QueryRowContext(contextBackground(), fmt.Sprintf("SELECT COALESCE(MAX(id), 0) FROM `%s`", a.table)).Scan(&maxBefore); err != nil {
		return err
	}
	intended := row{}
	for i, n := range names {
		switch v := vals[i].(type) {
		case nil:
			intended[n] = nil
		case []byte:
			intended[n] = v
		default:
			intended[n] = fmt.Sprint(v)
		}
	}
	e := &mapEntry{appID: a.appID, state: "pending", mysqlMaxBefore: maxBefore, intended: intended}
	if err := p.savePending(a.table, e); err != nil {
		return err
	}
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = "`" + n + "`"
	}
	res, err := p.myExec(fmt.Sprintf("INSERT INTO `%s` (%s) VALUES (%s)", a.table, strings.Join(quoted, ", "),
		strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ")), vals...)
	if err != nil {
		var me *mysql.MySQLError
		if errors.As(err, &me) {
			// MySQL refused the statement, so nothing was written.
			p.pg.Exec(`DELETE FROM vetapp_private.sync_id_map WHERE table_name = $1 AND app_id = $2 AND state = 'pending'`, a.table, a.appID)
			return rejected{err}
		}
		// A lost connection may come after MySQL ran the insert: keep the
		// pending entry for the next run to settle, and stop.
		return fmt.Errorf("insert of %s app id %d: outcome unknown (next run will check): %w", a.table, a.appID, err)
	}
	newID, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("insert done but id unknown (pending entry will be recovered next run): %w", err)
	}
	myRow, err := p.myRead(m, newID)
	if err != nil || myRow == nil {
		return fmt.Errorf("insert done as MySQL id %d but cannot read it back (pending entry will be recovered): %v", newID, err)
	}
	e.mysqlID, e.state = newID, "done"
	e.pgHash, e.myHash = rowHash(m, pgRow), rowHash(m, myRow)
	if err := p.saveMap(a.table, e); err != nil {
		return err
	}
	p.im.put(a.table, e)
	p.st(a.table).Inserted++
	log.Printf("  inserted %s app id %d as MySQL id %d", a.table, a.appID, newID)
	return p.logAction(a.table, "mysql", "insert", newID, a.appID, nil, myRow, "")
}

func (p *pusher) doUpdate(m *tableMeta, a pushAction) error {
	e := p.im.byApp[a.table][a.appID]
	pgRow, err := p.pgRead(m, a.appID)
	if err != nil || pgRow == nil {
		return err
	}
	myRow, err := p.myRead(m, e.mysqlID)
	if err != nil {
		return err
	}
	if myRow == nil || rowHash(m, myRow) != e.myHash {
		return errMoved
	}
	mr, unresolved := p.toMySQLSpace(a.table, pgRow)
	if len(unresolved) > 0 {
		p.st(a.table).Skipped++
		return nil
	}
	cols := p.diffCols(m, mr, myRow)
	logID, err := p.logEntry(a.table, "mysql", "update", e.mysqlID, a.appID, myRow, nil, strings.Join(cols, ","))
	if err != nil {
		return err
	}
	written, err := p.writeMySQL(m, e.mysqlID, myRow, mr, cols)
	if err != nil {
		p.dropLog(logID)
		return err
	}
	if err := p.setAfter(logID, written); err != nil {
		return err
	}
	// Hash what was pushed / written, not a re-read: an edit landing on
	// either side after this point must still show up as a change.
	e.pgHash, e.myHash = rowHash(m, pgRow), rowHash(m, written)
	p.st(a.table).Updated++
	return p.saveMap(a.table, e)
}

func (p *pusher) doPull(m *tableMeta, a pushAction) error {
	e := p.im.byApp[a.table][a.appID]
	pgRow, err := p.pgRead(m, a.appID)
	if err != nil || pgRow == nil {
		return err
	}
	if rowHash(m, pgRow) != e.pgHash {
		return errMoved
	}
	myRow, err := p.myRead(m, e.mysqlID)
	if err != nil || myRow == nil {
		return err
	}
	ar := p.toAppSpace(a.table, myRow)
	mr, _ := p.toMySQLSpace(a.table, pgRow)
	cols := p.diffCols(m, mr, myRow)
	logID, err := p.logEntry(a.table, "pg", "pull", a.appID, a.appID, pgRow, nil, strings.Join(cols, ","))
	if err != nil {
		return err
	}
	after, err := p.writePG(m, a.appID, ar, cols, e.pgHash)
	if err != nil {
		p.dropLog(logID)
		return err
	}
	if err := p.setAfter(logID, after); err != nil {
		return err
	}
	e.pgHash, e.myHash = rowHash(m, after), rowHash(m, myRow)
	p.st(a.table).Pulled++
	return p.saveMap(a.table, e)
}

func (p *pusher) doMerge(m *tableMeta, a pushAction) error {
	pgRow, err := p.pgRead(m, a.appID)
	if err != nil || pgRow == nil {
		return err
	}
	myRow, err := p.myRead(m, a.mysqlID)
	if err != nil || myRow == nil {
		return err
	}
	var base row
	var baseText string
	p.pg.QueryRow(`SELECT COALESCE(base_row::text, '') FROM app_changes WHERE table_name = $1 AND row_id = $2`, a.table, a.appID).Scan(&baseText)
	if baseText != "" {
		base = baseFromJSON(m, baseText)
	}
	pm, unresolved := p.toMySQLSpace(a.table, pgRow)
	var bm row
	if base != nil {
		bm, _ = p.toMySQLSpace(a.table, base)
	}
	toMy, toPG, clashes := p.mergeCols(m, pm, myRow, bm, unresolved)
	if len(clashes) > 0 {
		p.conflict(a.table, a.appID, a.mysqlID, "same field changed in both systems: "+strings.Join(clashes, ", "))
		return nil
	}
	agreed := myRow
	if len(toMy) > 0 {
		logID, err := p.logEntry(a.table, "mysql", "merge", a.mysqlID, a.appID, myRow, nil, strings.Join(toMy, ","))
		if err != nil {
			return err
		}
		written, err := p.writeMySQL(m, a.mysqlID, myRow, pm, toMy)
		if err != nil {
			p.dropLog(logID)
			return err
		}
		p.setAfter(logID, written)
		agreed = written
	}
	if len(toPG) > 0 {
		logID, err := p.logEntry(a.table, "pg", "merge", a.appID, a.appID, pgRow, nil, strings.Join(toPG, ","))
		if err != nil {
			return err
		}
		after, err := p.writePG(m, a.appID, p.toAppSpace(a.table, myRow), toPG, rowHash(m, pgRow))
		if err != nil {
			// MySQL may already have its half; the entry stays, so the
			// next run merges again from the same base.
			p.dropLog(logID)
			return err
		}
		p.setAfter(logID, after)
	}
	p.st(a.table).Merged++
	return p.clearChange(a, p.toAppSpace(a.table, agreed))
}

// clearChange removes the app_changes entry once both sides agree, so
// PHP's later edits of the row flow into the app again. If the entry has
// to stay (an app edit landed after we read the row, or a member's
// passwords differ), its base moves to `agreed`, the state both systems
// now share, so the next merge starts from there.
func (p *pusher) clearChange(a pushAction, agreed row) error {
	keepBase := func() error {
		if agreed == nil {
			return nil
		}
		_, err := p.pg.Exec(`UPDATE app_changes SET base_row = $3::jsonb WHERE table_name = $1 AND row_id = $2`,
			a.table, a.appID, nullJSON(rowToJSON(agreed)))
		return err
	}
	if a.table == "memberlogin_members" && !p.samePassword(a.appID) {
		// Keep the entry, so the forward sync keeps PHP's password out
		// of the app's copy (see skipPushCols).
		return keepBase()
	}
	// One statement: the entry (with its base_row) goes to the log in the
	// same transaction that removes it, so --undo-run can always put it back.
	res, err := p.pg.Exec(`WITH gone AS (
			DELETE FROM app_changes WHERE table_name = $1 AND row_id = $2 AND changed_at <= $3 RETURNING to_jsonb(app_changes.*) AS j)
		INSERT INTO vetapp_private.sync_push_log (run_id, table_name, side, action, row_id, app_id, before_row, note)
		SELECT $4, $1, 'app_changes', 'clear', $2, $2, j, $5 FROM gone`,
		a.table, a.appID, a.changedAt, p.runID, a.note)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		p.st(a.table).Cleared++
		return nil
	}
	return keepBase()
}

// samePassword reports whether the forward sync would leave the app's
// encrypted password as it is (it re-encrypts rows that decrypt under
// the MySQL salt and copies the rest unchanged).
func (p *pusher) samePassword(id int64) bool {
	var a, b []byte
	if p.pg.QueryRow(`SELECT password FROM memberlogin_members WHERE id = $1`, id).Scan(&a) != nil {
		return false
	}
	if p.my.QueryRow("SELECT password FROM memberlogin_members WHERE id = ?", id).Scan(&b) != nil {
		return false
	}
	if len(b) > 0 {
		if plain := aesDecrypt(b, mysqlSalt); plain != "" {
			return aesDecrypt(a, pgSalt) == plain
		}
	}
	return string(a) == string(b)
}

func (p *pusher) doDelete(m *tableMeta, a pushAction) error {
	e := p.im.byApp[a.table][a.appID]
	myRow, err := p.myRead(m, e.mysqlID)
	if err != nil {
		return err
	}
	if myRow != nil {
		if rowHash(m, myRow) != e.myHash {
			p.conflict(a.table, a.appID, e.mysqlID, "deleted in the app but edited in PHP since — left for a person")
			return nil
		}
		logID, err := p.logEntry(a.table, "mysql", "delete", e.mysqlID, a.appID, myRow, nil, "")
		if err != nil {
			return err
		}
		if err := p.deleteMySQL(m, e.mysqlID, myRow); err != nil {
			p.dropLog(logID)
			return err
		}
		p.st(a.table).Deleted++
	}
	if _, err := p.pg.Exec(`DELETE FROM vetapp_private.sync_id_map WHERE table_name = $1 AND app_id = $2`, a.table, a.appID); err != nil {
		return err
	}
	p.im.drop(a.table, e)
	return nil
}

func (p *pusher) doDeleteLegacy(m *tableMeta, a pushAction) error {
	myRow, err := p.myRead(m, a.mysqlID)
	if err != nil {
		return err
	}
	if myRow != nil {
		// Re-check against the base: PHP may have edited it since planning.
		var baseText string
		p.pg.QueryRow(`SELECT COALESCE(base_row::text, '') FROM app_changes WHERE table_name = $1 AND row_id = $2`, a.table, a.appID).Scan(&baseText)
		if baseText == "" {
			return errMoved
		}
		bm, _ := p.toMySQLSpace(a.table, baseFromJSON(m, baseText))
		if len(p.diffCols(m, bm, myRow)) > 0 {
			return errMoved
		}
		logID, err := p.logEntry(a.table, "mysql", "delete", a.mysqlID, 0, myRow, nil, "deleted in the app")
		if err != nil {
			return err
		}
		if err := p.deleteMySQL(m, a.mysqlID, myRow); err != nil {
			p.dropLog(logID)
			return err
		}
		p.st(a.table).Deleted++
	}
	return p.clearChange(a, nil)
}

func (p *pusher) recordRun(status string) {
	if dryRun {
		return
	}
	summary, _ := json.Marshal(map[string]any{"stats": p.stats, "conflicts": p.conflicts})
	p.pg.Exec(`INSERT INTO vetapp_private.sync_runs (run_id, mode, status, summary) VALUES ($1, 'push', $2, $3::jsonb)
		ON CONFLICT (run_id) DO UPDATE SET status = EXCLUDED.status, summary = EXCLUDED.summary,
			finished_at = CASE WHEN EXCLUDED.status <> 'running' THEN NOW() END`, p.runID, status, string(summary))
}

func contextBackground() context.Context { return context.Background() }

// connQuerier lets readMy run on a dedicated connection.
type connQuerier struct{ c *sql.Conn }

func (q connQuerier) Query(query string, args ...any) (*sql.Rows, error) {
	return q.c.QueryContext(context.Background(), query, args...)
}

// --- Undo ---

// undoRun reverses a push run from its log, newest action first. A row
// that someone changed after the run is left alone and reported. Rows
// the app created that the run touched are then held as conflicts (both
// sides "changed") until they are equal again, so the next night cannot
// quietly redo or reverse anything; a removed insert is pushed again by
// the next run unless the reason for the undo is fixed first.
func undoRun(my, pg *sql.DB, runID string) {
	log.Printf("=== Undo push run %s ===", runID)
	var status string
	if err := pg.QueryRow(`SELECT status FROM vetapp_private.sync_runs WHERE run_id = $1`, runID).Scan(&status); err != nil {
		log.Fatalf("no push run %q in vetapp_private.sync_runs", runID)
	}
	if status == "undone" {
		log.Fatalf("run %s was already undone", runID)
	}
	haveAppChanges = true
	rows, err := pg.Query(`SELECT id, table_name, side, action, COALESCE(row_id, 0), COALESCE(app_id, 0),
		COALESCE(before_row::text, ''), COALESCE(after_row::text, '') FROM vetapp_private.sync_push_log
		WHERE run_id = $1 ORDER BY id DESC`, runID)
	if err != nil {
		log.Fatalf("reading log: %v", err)
	}
	type entry struct {
		id                  int64
		table, side, action string
		rowID, appID        int64
		before, after       string
	}
	var entries []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.id, &e.table, &e.side, &e.action, &e.rowID, &e.appID, &e.before, &e.after); err != nil {
			log.Fatal(err)
		}
		entries = append(entries, e)
	}
	rows.Close()
	if len(entries) == 0 {
		log.Printf("run %s changed nothing", runID)
	}
	metas := map[string]*tableMeta{}
	meta := func(t string) *tableMeta {
		if metas[t] == nil {
			m, err := loadTableMeta(my, pg, t)
			if err != nil {
				log.Fatal(err)
			}
			metas[t] = m
		}
		return metas[t]
	}
	undoID := "undo-" + runID
	logUndo := func(e entry, note string) {
		pg.Exec(`INSERT INTO vetapp_private.sync_push_log (run_id, table_name, side, action, row_id, app_id, note)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, undoID, e.table, e.side, "undo_"+e.action, e.rowID, e.appID, note)
	}
	// changedSince: the row no longer looks the way the run left it.
	changedSince := func(m *tableMeta, cur row, after string) bool {
		if after == "" {
			return false
		}
		return cur == nil || rowHash(m, cur) != rowHash(m, jsonToRow(after))
	}
	hold := func(table string, appID int64) {
		if appID >= appIDBase && !dryRun {
			pg.Exec(`UPDATE vetapp_private.sync_id_map SET pg_hash = 'undone', my_hash = 'undone', updated_at = NOW()
				WHERE table_name = $1 AND app_id = $2`, table, appID)
		}
	}
	kept := 0
	for _, e := range entries {
		if e.side == "app_changes" {
			if !dryRun {
				// Back without its base: the push then holds the row as a
				// conflict until both sides are equal, instead of redoing the
				// undone change the next night.
				if _, err := pg.Exec(`INSERT INTO app_changes SELECT * FROM jsonb_populate_record(NULL::app_changes, $1::jsonb - 'base_row')
					ON CONFLICT (table_name, row_id) DO UPDATE SET base_row = NULL`, e.before); err != nil {
					log.Printf("  could not re-protect %s id %d: %v", e.table, e.rowID, err)
					continue
				}
				logUndo(e, "re-protected row")
			}
			log.Printf("  re-protected %s id %d", e.table, e.rowID)
			continue
		}
		m := meta(e.table)
		switch {
		case e.side == "mysql" && e.action == "insert":
			cur, err := readMy(my, m, fmt.Sprintf("id = %d", e.rowID))
			if err != nil {
				log.Fatal(err)
			}
			if changedSince(m, cur[e.rowID], e.after) {
				log.Printf("  KEEP %s MySQL id %d: changed after the run", e.table, e.rowID)
				kept++
				continue
			}
			if !dryRun {
				my.Exec(fmt.Sprintf("DELETE FROM `%s` WHERE id = ? LIMIT 1", e.table), e.rowID)
				pg.Exec(`DELETE FROM vetapp_private.sync_id_map WHERE table_name = $1 AND app_id = $2`, e.table, e.appID)
				logUndo(e, "removed inserted row")
			}
			log.Printf("  removed %s MySQL id %d (app id %d)", e.table, e.rowID, e.appID)
		case e.side == "mysql" && (e.action == "update" || e.action == "merge"):
			cur, err := readMy(my, m, fmt.Sprintf("id = %d", e.rowID))
			if err != nil {
				log.Fatal(err)
			}
			if changedSince(m, cur[e.rowID], e.after) {
				log.Printf("  KEEP %s MySQL id %d: changed after the run", e.table, e.rowID)
				kept++
				continue
			}
			before := jsonToRow(e.before)
			if !dryRun {
				names, vals := []string{}, []any{}
				for _, c := range m.cols {
					if v, ok := before[c.name]; ok {
						if out, ok := toMySQL(c, v); ok {
							names = append(names, "`"+c.name+"` = ?")
							vals = append(vals, out)
						}
					}
				}
				if _, err := my.Exec(fmt.Sprintf("UPDATE `%s` SET %s WHERE id = ? LIMIT 1", e.table, strings.Join(names, ", ")), append(vals, e.rowID)...); err != nil {
					log.Printf("  could not restore %s MySQL id %d: %v", e.table, e.rowID, err)
					continue
				}
				hold(e.table, e.appID)
				logUndo(e, "restored previous values")
			}
			log.Printf("  restored %s MySQL id %d", e.table, e.rowID)
		case e.side == "mysql" && e.action == "delete":
			before := jsonToRow(e.before)
			if !dryRun {
				names, marks, vals := []string{"`id`"}, []string{"?"}, []any{e.rowID}
				for _, c := range m.cols {
					if v, ok := before[c.name]; ok {
						if out, ok := toMySQL(c, v); ok {
							names = append(names, "`"+c.name+"`")
							marks = append(marks, "?")
							vals = append(vals, out)
						}
					}
				}
				if _, err := my.Exec(fmt.Sprintf("INSERT INTO `%s` (%s) VALUES (%s)", e.table, strings.Join(names, ", "), strings.Join(marks, ", ")), vals...); err != nil {
					log.Printf("  could not restore %s MySQL id %d: %v", e.table, e.rowID, err)
					continue
				}
				logUndo(e, "re-inserted deleted row")
			}
			log.Printf("  re-inserted %s MySQL id %d", e.table, e.rowID)
		case e.side == "pg":
			cur, err := readPG(pg, m, fmt.Sprintf("id = %d", e.rowID))
			if err != nil {
				log.Fatal(err)
			}
			if changedSince(m, cur[e.rowID], e.after) {
				log.Printf("  KEEP app %s id %d: changed after the run", e.table, e.rowID)
				kept++
				continue
			}
			before := jsonToRow(e.before)
			if !dryRun {
				var sets []string
				var vals []any
				for _, c := range m.cols {
					if v, ok := before[c.name]; ok {
						vals = append(vals, toPGFromPG(c, v))
						sets = append(sets, fmt.Sprintf("%q = $%d", c.name, len(vals)))
					}
				}
				q := fmt.Sprintf(`UPDATE %q SET %s WHERE id = $%d`, e.table, strings.Join(sets, ", "), len(vals)+1)
				if err := execAsSync(pg, e.table, q, append(vals, e.rowID)...); err != nil {
					log.Printf("  could not restore app %s id %d: %v", e.table, e.rowID, err)
					continue
				}
				hold(e.table, e.appID)
				logUndo(e, "restored previous values")
			}
			log.Printf("  restored app %s id %d", e.table, e.rowID)
		}
	}
	if !dryRun {
		pg.Exec(`UPDATE vetapp_private.sync_runs SET status = 'undone' WHERE run_id = $1`, runID)
	}
	if kept > 0 {
		log.Printf("=== Undo done; %d row(s) changed after the run were left as they are ===", kept)
		return
	}
	log.Println("=== Undo complete ===")
}

// toPGFromPG writes back a Postgres value saved by readPG.
func toPGFromPG(c colInfo, v any) any {
	if v == nil {
		return nil
	}
	if b, ok := v.([]byte); ok {
		return b
	}
	s, _ := v.(string)
	if !c.pgText() && s == "" {
		return nil
	}
	return s
}
