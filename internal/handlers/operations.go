package handlers

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"gorm.io/gorm"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"
	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"
	"vetapp-backend/internal/services"
)

type ipRule struct {
	Branch  string `json:"branch,omitempty"`
	Network string `json:"network"`
	Role    string `json:"role"`
	Allow   bool   `json:"allow"`
}
type alertConfig struct {
	Text       string `json:"text"`
	Recipients []uint `json:"recipients"`
}
type operations struct {
	Warehouse uint                   `json:"warehouse"`
	Rules     []ipRule               `json:"rules"`
	Alerts    map[string]alertConfig `json:"alerts"`
}

func getOperations(db *gorm.DB, zip string) (operations, error) {
	var o operations
	var rows []struct{ Settings string }
	if err := db.Table("vetapp_private.operations").Where("zip=?", zip).Find(&rows).Error; err != nil {
		return o, err
	}
	if len(rows) > 0 {
		if err := json.Unmarshal([]byte(rows[0].Settings), &o); err != nil {
			return o, err
		}
	}
	if o.Rules == nil {
		o.Rules = []ipRule{}
	}
	if o.Alerts == nil {
		o.Alerts = map[string]alertConfig{}
	}
	return o, nil
}
func network(s string) (netip.Prefix, error) {
	if strings.HasSuffix(s, ".*") {
		s = strings.TrimSuffix(s, "*") + "0/24"
	}
	if ip, err := netip.ParseAddr(s); err == nil {
		return netip.PrefixFrom(ip, ip.BitLen()), nil
	}
	return netip.ParsePrefix(s)
}
func (o operations) allows(peer, role string) bool {
	return o.allowsAt(peer, role, "")
}
func (o operations) allowsAt(peer, role, branch string) bool {
	if role == "owner" {
		return true
	}
	if branch != "" && !o.allowsAt(peer, role, "") {
		return false
	}
	allowed, restricted := false, false
	ip, _ := netip.ParseAddr(peer)
	for _, r := range o.Rules {
		if r.Role != role || r.Branch != branch {
			continue
		}
		if r.Allow {
			restricted = true
		}
		prefix, e := network(r.Network)
		if e != nil {
			return false
		}
		if prefix.Contains(ip.Unmap()) {
			if !r.Allow {
				return false
			}
			allowed = true
		}
	}
	return !restricted || allowed
}
func checkPeer(db *gorm.DB, zip string, id uint, peer string) bool {
	o, err := getOperations(db, zip)
	if err != nil {
		return false
	}
	if len(o.Rules) == 0 {
		return true
	}
	scope, ok := resolveBranch(db, zip, id, "", peer, o)
	return ok && o.allowsAt(peer, scope.Grant.Role, scope.Name)
}
func sessionHash(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
func recordLogin(db *gorm.DB, auth *services.AuthService, tokens *services.TokenPair, peer string, selected *loginBranch) error {
	claims, err := auth.ValidateAccessToken(tokens.AccessToken)
	if err != nil {
		return err
	}
	o, err := getOperations(db, claims.Zip)
	if err != nil {
		_ = services.RevokeSession(db, claims)
		return err
	}
	name := ""
	if selected != nil {
		name = selected.Name
	}
	scope, ok := resolveBranch(db, claims.Zip, claims.UserID, name, peer, o)
	if !ok {
		_ = services.RevokeSession(db, claims)
		return fmt.Errorf("branch unavailable")
	}
	err = db.Exec("INSERT INTO vetapp_private.login_log(session_hash,zip,member,peer,branch) VALUES(?,?,?,?,?)", sessionHash(claims.SessionID), claims.Zip, claims.UserID, peer, scope.Name).Error
	if err != nil {
		_ = services.RevokeSession(db, claims)
	}
	return err
}
func ClinicAccess(db *gorm.DB) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			claims := middleware.GetClaims(r)
			if claims != nil && (claims.GroupID == models.RoleVet || claims.GroupID == models.RoleEmployee) && r.URL.Path != "/api/auth/logout" {
				var ok bool
				r, ok = scopeRequest(db, r, claims.Zip, claims.UserID)
				if !ok {
					writeJSON(w, 403, ErrorResponse{Error: "access restricted"})
					return
				}
				db.Exec("UPDATE vetapp_private.login_log SET last_seen=now() WHERE session_hash=? AND last_seen<now()-interval '30 seconds'", sessionHash(claims.SessionID))
			}
			next.ServeHTTP(w, r)
		})
	}
}
func (h *StaffHandler) Operations(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	zip := claims.Zip
	role, err := clinicRole(h.db, claims.UserID, zip)
	if err != nil || role != clinicRoleOwner {
		writeJSON(w, 403, ErrorResponse{Error: "owner only"})
		return
	}
	fail := func() { writeJSON(w, 500, ErrorResponse{Error: "settings unavailable"}) }
	if r.Method == "PUT" {
		var o operations
		invalid := func() { writeJSON(w, 400, ErrorResponse{Error: "invalid settings"}) }
		if json.NewDecoder(r.Body).Decode(&o) != nil || len(o.Rules) > 100 {
			invalid()
			return
		}
		previous, err := getOperations(h.db, zip)
		if err != nil {
			fail()
			return
		}
		for _, v := range o.Rules {
			if _, err := network(v.Network); err != nil || !knownBranch(h.db, zip, v.Branch) && !slices.Contains(previous.Rules, v) || v.Role != "vet" && v.Role != "admin" && v.Role != "employee" {
				invalid()
				return
			}
		}
		for k, a := range o.Alerts {
			if a.Recipients == nil {
				a.Recipients = []uint{}
				o.Alerts[k] = a
			}
			if !slices.Contains([]string{"waiting", "booked", "late", "checkout"}, k) || len(a.Text) > 1000 {
				invalid()
				return
			}
		}
		b, _ := json.Marshal(o)
		err = h.db.Transaction(func(tx *gorm.DB) error {
			if o.Warehouse > 0 {
				var id uint
				if err := tx.Raw("SELECT id FROM vetapp_private.team WHERE zip=? AND id=? AND profile->>'inactive' IS DISTINCT FROM 'true' FOR UPDATE", zip, o.Warehouse).Scan(&id).Error; err != nil {
					return err
				}
				if id == 0 {
					return gorm.ErrRecordNotFound
				}
			}
			return tx.Exec("INSERT INTO vetapp_private.operations(zip,settings) VALUES(?,?::jsonb) ON CONFLICT(zip) DO UPDATE SET settings=EXCLUDED.settings", zip, string(b)).Error
		})
		if err == gorm.ErrRecordNotFound {
			invalid()
			return
		}
		if err != nil {
			fail()
			return
		}
		writeJSON(w, 200, MessageResponse{Message: "ok"})
		return
	}
	o, err := getOperations(h.db, zip)
	if err != nil {
		fail()
		return
	}
	var logs []struct {
		Branch  string    `json:"branch"`
		Member  uint      `json:"member"`
		Peer    string    `json:"peer"`
		Started time.Time `json:"started"`
		Minutes int       `json:"minutes"`
	}
	if h.db.Raw("SELECT member,branch,peer,started,floor(extract(epoch FROM last_seen-started)/60)::int AS minutes FROM vetapp_private.login_log WHERE zip=? ORDER BY started DESC LIMIT 200", zip).Scan(&logs).Error != nil {
		fail()
		return
	}
	writeJSON(w, 200, map[string]any{"settings": o, "logs": logs})
}
func bookingAlert(tx *gorm.DB, a models.Appointment) error {
	if a.UUID == "" {
		return nil
	}
	return tx.Exec("INSERT INTO vetapp_private.alerts(zip,kind,pet,vet,appointment,branch) VALUES(?,'booked',?,?,?,?)", a.SK, a.UUID, a.VetName, a.ID, a.Branch).Error
}
func (h *StaffHandler) Alerts(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	zip := claims.Zip
	if zip == "" {
		writeJSON(w, 403, ErrorResponse{Error: "clinic required"})
		return
	}
	if r.Method == "POST" {
		var v struct {
			Pet  string
			Kind string
			Vet  string
		}
		if json.NewDecoder(r.Body).Decode(&v) != nil || v.Kind != "waiting" && v.Kind != "checkout" || (!canAccessPetWithProof(h.db, r, v.Pet, "") && !(v.Kind == "waiting" && activeBooking(h.db, r, v.Pet))) {
			writeJSON(w, 400, ErrorResponse{Error: "invalid patient or event"})
			return
		}
		scope, _ := r.Context().Value(branchKey{}).(branchScope)
		if v.Kind == "waiting" && !scope.Grant.allows("bookings") || v.Kind == "checkout" && !scope.Grant.allows("payments") && (scope.Employee || !scope.Grant.allows("procedures")) {
			writeJSON(w, 403, ErrorResponse{Error: "permission denied"})
			return
		}
		vet, ok := "", true
		if v.Kind == "waiting" || v.Vet != "" {
			vet, ok = clinicVet(h.db, zip, claims.UserID, v.Vet)
		}
		if !ok {
			writeJSON(w, 400, ErrorResponse{Error: "invalid vet"})
			return
		}
		if h.db.Exec("INSERT INTO vetapp_private.alerts(zip,kind,pet,vet,branch) VALUES(?,?,?,?,?)", zip, v.Kind, v.Pet, vet, branchOf(r)).Error != nil {
			writeJSON(w, 500, ErrorResponse{Error: "could not send alert"})
			return
		}
		writeJSON(w, 200, MessageResponse{Message: "ok"})
		return
	}
	type event struct {
		ProcedureID uint   `json:"procedureId,omitempty"`
		Key         string `json:"key"`
		Kind        string `json:"kind"`
		Pet         string `json:"pet"`
		Vet         string `json:"-"`
		Text        string `json:"text"`
		Name        string `json:"name"`
	}
	var rows []event
	o, err := getOperations(h.db, zip)
	if err != nil {
		writeJSON(w, 500, ErrorResponse{Error: "settings unavailable"})
		return
	}
	now := time.Now().In(georgia)
	err = h.db.Raw(`SELECT 'e'||id AS key,kind,pet,vet,procedure_id FROM vetapp_private.alerts e WHERE (procedure_id IS NULL OR EXISTS(SELECT 1 FROM vaccination v WHERE v.id=e.procedure_id AND v.sk=e.zip AND v.phone='0')) AND zip=? AND (?='' OR branch='' OR branch=?) AND due>=? AND due<=now()
 AND NOT EXISTS (SELECT 1 FROM vetapp_private.visit_start vs JOIN operationdate ap ON ap.id=vs.appointment
 WHERE ap.sk=e.zip AND vs.pet=e.pet AND vs.vet=e.vet AND vs.started_at>=e.due AND
 ((e.kind='booked' AND e.appointment=vs.appointment) OR (e.kind='waiting' AND (e.branch='' OR EXISTS(SELECT 1 FROM vetapp_private.booking_branch bb WHERE bb.zip=e.zip AND bb.appointment=vs.appointment AND bb.branch=e.branch)))))
 UNION ALL SELECT 'a'||a.id||a.date2||a.time AS key,'late',a.uuid,a.vetname,NULL FROM operationdate a WHERE a.sk=? AND NOT EXISTS (SELECT 1 FROM vetapp_private.booking_branch bb WHERE bb.appointment=a.id AND bb.zip=a.sk AND ?<>'' AND bb.branch<>?) AND a.date2=? AND a.time BETWEEN ? AND ? AND a.uuid<>'' AND NOT EXISTS(SELECT 1 FROM vetapp_private.visit_start p WHERE p.appointment=a.id AND p.pet=a.uuid AND p.day=a.date2 AND p.slot=a.time AND p.vet=a.vetname)`, zip, branchOf(r), branchOf(r), time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, georgia), zip, branchOf(r), branchOf(r), now.Format("2006-01-02"), "00:00", now.Format("15:04")).Scan(&rows).Error
	if err != nil {
		writeJSON(w, 500, ErrorResponse{Error: "alerts unavailable"})
		return
	}
	out := []event{}
	for _, e := range rows {
		a := o.Alerts[e.Kind]
		configured := len(a.Recipients) > 0
		if configured && !slices.Contains(a.Recipients, claims.UserID) {
			continue
		}
		if !configured && e.Kind != "checkout" && e.Vet != formatUint(claims.UserID) {
			continue
		}
		if !configured && e.Kind == "checkout" {
			scope, _ := r.Context().Value(branchKey{}).(branchScope)
			if scope.Grant.Role != "owner" && scope.Grant.Role != "admin" {
				continue
			}
		}
		e.Text = a.Text
		out = append(out, e)
	}
	// The patient's name for the pop-up.
	if len(out) > 0 {
		ids := make([]string, 0, len(out))
		for _, e := range out {
			ids = append(ids, strings.TrimSpace(e.Pet))
		}
		var names []struct{ ID, Name string }
		if err := h.db.Raw(`SELECT id::text AS id, name FROM pets WHERE id::text IN ?`, ids).Scan(&names).Error; err == nil {
			byID := map[string]string{}
			for _, n := range names {
				byID[n.ID] = n.Name
			}
			for i := range out {
				out[i].Name = byID[strings.TrimSpace(out[i].Pet)]
			}
		}
	}
	writeJSON(w, 200, out)
}
