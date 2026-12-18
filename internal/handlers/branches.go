package handlers

import (
	"context"
	"encoding/json"
	"gorm.io/gorm"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"
)

type branchGrant struct {
	Role       string          `json:"role"`
	Exceptions map[string]bool `json:"exceptions,omitempty"`
}
type branchScope struct {
	Employee    bool
	GlobalAdmin bool
	Name        string
	Grant       branchGrant
}
type branchKey struct{}

func branchOf(r *http.Request) string {
	s, _ := r.Context().Value(branchKey{}).(branchScope)
	return s.Name
}
func (g branchGrant) allows(action string) bool {
	if v, ok := g.Exceptions[action]; ok {
		return v
	}
	if g.Role == "employee" {
		return action == "bookings"
	}
	return g.Role == "owner" || g.Role == "admin" || action != "expenses" && action != "stock"
}
func (p teamProfile) validAccess() bool {
	for name, g := range p.Access {
		if !slices.ContainsFunc(p.Shifts, func(s shift) bool { return s.Branch == name }) || g.Role != "admin" && !(p.Employee && g.Role == "employee") && !(!p.Employee && g.Role == "vet") {
			return false
		}
		for k := range g.Exceptions {
			switch k {
			case "bookings", "procedures", "payments", "sales", "stock", "expenses":
			default:
				return false
			}
		}
	}
	return true
}

// Branch selection never changes the signed hospital identity.
func knownBranch(db *gorm.DB, zip, name string) bool {
	if name == "" {
		return true
	}
	var found bool
	return db.Raw("SELECT EXISTS(SELECT 1 FROM vetapp_private.team WHERE zip=? AND profile->'shifts' @> jsonb_build_array(jsonb_build_object('branch',?::text)))", zip, name).Scan(&found).Error == nil && found
}
func resolveBranch(db *gorm.DB, zip string, id uint, selected, peer string, o operations) (branchScope, bool) {
	role, err := clinicRole(db, id, zip)
	if err != nil {
		return branchScope{}, false
	}
	if role == "" {
		role = "vet"
	}
	s := branchScope{GlobalAdmin: role == "admin", Name: selected, Grant: branchGrant{Role: role}}
	if role == "owner" {
		return s, knownBranch(db, zip, selected)
	}
	rows, err := loadTeam(db, zip, id)
	if err != nil {
		return s, false
	}
	if len(rows) == 0 || len(rows[0].Shifts) == 0 {
		// Legacy accounts keep existing shop permissions.
		s.Grant.Exceptions = map[string]bool{"stock": true}
		return s, (len(rows) == 0 || !rows[0].Inactive) && knownBranch(db, zip, selected) && o.allowsAt(peer, role, selected)
	}
	p := rows[0]
	if p.Employee {
		s.Grant.Role = "employee"
	}
	var assignments []struct{ Code, Permissions string }
	if db.Raw(`SELECT b.code,g.permissions FROM vetapp_private.branch_grants g
 JOIN vetapp_private.branches b ON b.id=g.branch_id AND b.zip=g.zip
 WHERE g.zip=? AND g.user_id=? AND g.team_id=?`, zip, id, p.ID).Scan(&assignments).Error != nil {
		return s, false
	}
	grants := map[string]branchGrant{}
	for _, a := range assignments {
		var grant branchGrant
		if json.Unmarshal([]byte(a.Permissions), &grant) != nil {
			return s, false
		}
		if grant.Role == "" {
			grant = s.Grant
		}
		grants[a.Code] = grant
	}
	for _, v := range p.Shifts {
		if selected != "" && selected != v.Branch {
			continue
		}
		grant, ok := grants[v.Branch]
		if !ok {
			continue
		}
		if !p.Inactive && o.allowsAt(peer, grant.Role, v.Branch) {
			return branchScope{Employee: p.Employee, GlobalAdmin: s.GlobalAdmin, Name: v.Branch, Grant: grant}, true
		}
	}
	return s, false
}
func scopeRequest(db *gorm.DB, r *http.Request, zip string, id uint) (*http.Request, bool) {
	discover := r.Method == "GET" && r.URL.Path == "/api/staff"
	name, err := url.PathUnescape(r.Header.Get("X-Vetapp-Branch"))
	if err != nil || len(name) > 256 || strings.ContainsRune(name, 0) {
		return r, false
	}
	if raw := r.Header.Get("X-Vetapp-Branch-Id"); raw != "" {
		bid, err := strconv.ParseUint(raw, 10, 63)
		var code string
		if err != nil || bid == 0 || db.Raw("SELECT code FROM vetapp_private.branches WHERE zip=? AND id=?", zip, bid).Scan(&code).Error != nil || code == "" || name != "" && code != name {
			// The staff menu alone may rediscover a permitted location after
			// a stale browser selection. Never retry a write in another branch.
			if !discover {
				return r, false
			}
			code = ""
		}
		name = code
	}
	o, err := getOperations(db, zip)
	if err != nil {
		return r, false
	}
	s, ok := resolveBranch(db, zip, id, name, r.RemoteAddr, o)
	if !ok && discover {
		s, ok = resolveBranch(db, zip, id, "", r.RemoteAddr, o)
	}
	if !ok {
		return r, false
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/")
	if middleware.GetClaims(r).GroupID == models.RoleEmployee {
		if !s.Employee || s.Name == "" {
			return r, false
		}
		// Reception accounts cannot be clinicians or alter medical records.
		if r.Method != "GET" && (strings.HasPrefix(path, "procedures") || strings.HasPrefix(path, "pets") || strings.HasPrefix(path, "owners") || strings.HasPrefix(path, "templates") || strings.HasPrefix(path, "allergies") || path == "auth/me" || path == "photos/clinic") {
			return r, false
		}
	}
	if strings.HasPrefix(path, "appointments") && s.Name != "" {
		q := r.URL.Query()
		if b := q.Get("branch"); b != "" && b != s.Name {
			return r, false
		}
		q.Set("branch", s.Name)
		r.URL.RawQuery = q.Encode()
	}
	action := ""
	if strings.HasPrefix(path, "expenses") {
		action = "expenses"
	}
	// The sales list carries the shop's card / cash takings.
	if path == "shop" || path == "shop/" {
		action = "sales"
	}
	if r.Method != "GET" && r.Method != "HEAD" {
		switch {
		case strings.HasPrefix(path, "appointments/") && strings.HasSuffix(path, "/start"):
			action = "procedures"
		case strings.HasPrefix(path, "appointments"):
			action = "bookings"
		case strings.HasPrefix(path, "allergies"), strings.HasPrefix(path, "procedures"), strings.Contains(path, "/procedures/"):
			action = "procedures"
		case strings.HasPrefix(path, "payments"):
			action = "payments"
		case strings.HasPrefix(path, "shop/products"):
			action = "stock"
		case strings.HasPrefix(path, "shop"):
			action = "sales"
		}
	}
	if action != "" && !s.Grant.allows(action) {
		return r, false
	}

	return r.WithContext(context.WithValue(r.Context(), branchKey{}, s)), true
}

// Hospital-wide administration stays separate from a branch appointment.
func localAdmin(r *http.Request) bool {
	s, _ := r.Context().Value(branchKey{}).(branchScope)
	return !s.GlobalAdmin && s.Name != "" && s.Grant.Role == "admin"
}
func requestRole(db *gorm.DB, r *http.Request) (string, error) {
	if s, ok := r.Context().Value(branchKey{}).(branchScope); ok {
		if s.Grant.Role == "vet" || s.Grant.Role == "employee" {
			return "", nil
		}
		return s.Grant.Role, nil
	}
	c := middleware.GetClaims(r)
	return clinicRole(db, c.UserID, c.Zip)
}
func localPrice(tx *gorm.DB, r *http.Request, id uint) bool {
	if !localAdmin(r) {
		return true
	}
	zip := middleware.GetClaims(r).Zip
	var locked uint
	lock := tx.Raw("SELECT id FROM prices WHERE id=? AND zip=? FOR UPDATE", id, zip).Scan(&locked)
	if lock.Error != nil || lock.RowsAffected != 1 {
		return false
	}
	check := tx.Raw("SELECT price_id FROM vetapp_private.catalog WHERE price_id=? AND zip=? AND metadata->'branches'=jsonb_build_array(?::text) FOR UPDATE", id, zip, branchOf(r)).Scan(&locked)
	return check.Error == nil && check.RowsAffected == 1
}
func setLocalPrice(r *http.Request, c **Catalog) bool {
	if !localAdmin(r) {
		return true
	}
	if *c == nil {
		*c = &Catalog{Category: "other"}
	}
	if len((*c).Branches) > 0 && !slices.Equal((*c).Branches, []string{branchOf(r)}) {
		return false
	}
	(*c).Branches = []string{branchOf(r)}
	return true
}

// Medical history is shared by the hospital. Writes stay in the active branch.
func clinicalAccess(query *gorm.DB, r *http.Request) *gorm.DB {
	if b := branchOf(r); b != "" && r.Method != "GET" && r.Method != "HEAD" {
		return query.Where("(vetapp_branch='' OR vetapp_branch=?)", b)
	}
	return query
}

// Portal choices are computed only after password verification. Re-evaluate
// membership and network rules on submission, even for an auto-selected branch.
type loginBranch struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

func loginBranches(db *gorm.DB, u models.User, peer string) ([]loginBranch, error) {
	o, err := getOperations(db, u.Zip)
	if err != nil {
		return nil, err
	}
	var locations []loginBranch
	if err := db.Raw(`SELECT b.id,b.code AS name FROM vetapp_private.branches b
 WHERE b.zip=? AND EXISTS (SELECT 1 FROM vetapp_private.team t WHERE t.zip=b.zip
 AND t.profile->'shifts' @> jsonb_build_array(jsonb_build_object('branch',b.code))) ORDER BY b.code`, u.Zip).Scan(&locations).Error; err != nil {
		return nil, err
	}
	allowed := []loginBranch{}
	for _, b := range locations {
		if scope, ok := resolveBranch(db, u.Zip, u.ID, b.Name, peer, o); ok && scope.Name == b.Name {
			allowed = append(allowed, b)
		}
	}
	return allowed, nil
}
