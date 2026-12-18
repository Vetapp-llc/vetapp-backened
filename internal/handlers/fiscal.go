package handlers

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"vetapp-backend/internal/fiscal"
	"vetapp-backend/internal/middleware"
	"vetapp-backend/internal/models"
)

const registers = "vetapp_private.registers"
const sales = "vetapp_private.fiscal_sales"

type register struct {
	Zip, Serial, Inn, Fn  string
	TaxSystem, Vat, Shift int
	LastSeen              time.Time
	RefundAgent           bool
}

func (reg register) online() bool { return time.Since(reg.LastSeen) < 20*time.Second }

type cashier struct {
	Name, Inn string
	CanRefund bool
}
type receiptSummary struct {
	RefundOf         string          `json:"refund_of,omitempty"`
	RefundState      string          `json:"refund_state,omitempty"`
	OriginalDocument string          `json:"original_document,omitempty"`
	Reserved         bool            `json:"reserved,omitempty"`
	Reservation      string          `json:"reservation,omitempty"`
	Lines            json.RawMessage `json:"lines"`

	ID           string          `json:"id"`
	State        string          `json:"state"`
	Cash         int64           `json:"cash"`
	Card         int64           `json:"card"`
	Discount     int             `json:"discount"`
	ProcedureIDs json.RawMessage `json:"procedure_ids" gorm:"column:procedure_ids"`
	CreatedAt    time.Time       `json:"created_at"`
	Document     string          `json:"document,omitempty"`
	Signature    string          `json:"signature,omitempty"`
	Fn           string          `json:"fn"`
}
type registerStatus struct {
	CanRefund    bool             `json:"can_refund"`
	ShiftPending bool             `json:"shift_pending"`
	Enabled      bool             `json:"enabled"`
	Online       bool             `json:"online"`
	Shift        int              `json:"shift"`
	Cashier      string           `json:"cashier"`
	Busy         bool             `json:"busy"`
	Services     map[int]string   `json:"services"`
	Receipts     []receiptSummary `json:"receipts"`
}

func fiscalProfile(db *gorm.DB, zip string, user uint) (cashier, map[int]string, error) {
	var c cashier
	if err := db.Table("vetapp_private.cashiers").Where("zip=? AND user_id=?", zip, user).Scan(&c).Error; err != nil {
		return c, nil, err
	}
	var services []struct {
		TP   int
		Name string
	}
	err := db.Table("vetapp_private.fiscal_services").Where("zip=?", zip).Find(&services).Error
	names := make(map[int]string, len(services))
	for _, s := range services {
		names[s.TP] = s.Name
	}
	return c, names, err
}

func (h *PaymentHandler) FiscalStatus(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	db := h.db.WithContext(r.Context())
	var reg register
	status := registerStatus{}
	w.Header().Set("Cache-Control", "no-store")
	err := db.Table(registers).Where("zip=?", claims.Zip).Scan(&reg).Error
	if err == nil && reg.Zip != "" {
		status.Enabled = true
		status.Online = reg.online()
		status.Shift = reg.Shift
		var c cashier
		c, status.Services, err = fiscalProfile(db, reg.Zip, claims.UserID)
		status.Cashier = c.Name
		status.CanRefund = c.CanRefund && reg.RefundAgent
		if err == nil {
			err = db.Raw("SELECT EXISTS (SELECT FROM "+sales+" WHERE zip=? AND (state <> 'issued' OR refund_owner IS NOT NULL))", reg.Zip).Scan(&status.Busy).Error
		}
		if err == nil {
			status.ShiftPending, err = shiftPending(db, reg.Zip)
		}
		if pet := r.URL.Query().Get("pet"); err == nil {
			scope := db.Table(sales+" AS s").
				Joins("LEFT JOIN "+sales+" AS r ON r.refund_of=s.id AND r.zip=s.zip").
				Joins("LEFT JOIN "+sales+" AS original ON original.id=s.refund_of AND original.zip=s.zip").
				Where("s.zip=?", reg.Zip)
			if branch := branchOf(r); branch != "" {
				scope = scope.Where("(s.branch='' OR s.branch=?)", branch)
			}
			if pet != "" {
				scope = scope.Where("s.pet=?", pet)
			}
			err = scope.Select(`s.id,s.state,s.cash,s.card,s.discount,s.procedure_ids,s.created_at,s.document,s.signature,s.fn,
       s.refund_of,r.state AS refund_state,original.document AS original_document,
       s.refund_owner IS NOT NULL AS reserved, CASE WHEN s.refund_owner=? THEN s.reservation END AS reservation,
       (SELECT jsonb_agg(jsonb_build_object('name',item->'Register'->>'Name','amount',item->'Register'->'Amount'))
          FROM jsonb_array_elements(s.payload->'CheckStrings') AS item) AS lines`, claims.UserID).
				Order("s.refund_owner IS NOT NULL DESC, s.created_at DESC").Limit(20).Find(&status.Receipts).Error
		}
	}
	if err != nil {
		writeJSON(w, 503, ErrorResponse{Error: "register unavailable"})
		return
	}
	writeJSON(w, 200, status)
}

// Prevent old clients from booking a RUB visit as GEL or bypassing the register.
func (h *PaymentHandler) LegacyOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var enabled bool
		if err := h.db.Raw("SELECT EXISTS (SELECT FROM "+registers+" WHERE zip=?)", middleware.GetClaims(r).Zip).Scan(&enabled).Error; err != nil {
			writeJSON(w, 503, ErrorResponse{Error: "register unavailable"})
			return
		}
		if enabled {
			writeJSON(w, 409, ErrorResponse{Error: "clinic requires fiscal checkout"})
			return
		}
		next(w, r)
	}
}

type fiscalRequest struct {
	Pet      string `json:"pet" validate:"required,max=20"`
	IDs      []uint `json:"procedure_ids" validate:"min=1,max=100,dive,gt=0"`
	Cash     int64  `json:"cash" validate:"min=0,max=99999999999"`
	Card     int64  `json:"card" validate:"min=0,max=99999999999"`
	Discount int    `json:"discount" validate:"min=0,max=99"`
	Received bool   `json:"received" validate:"required"`
}

var errRegister = errors.New("register unavailable or shift closed")
var errFiscalTotal = errors.New("check services, prices and payment total")

// The cashier confirms money already received. Never initiate a bank charge.
// Write an immutable RUB sale and its receipt job in the same transaction.
func (h *PaymentHandler) FiscalSale(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r)
	key := idempotencyKey(r)
	var req fiscalRequest
	if decodeAndValidate(r, &req) != nil || key == "" || req.Cash+req.Card <= 0 {
		writeJSON(w, 400, ErrorResponse{Error: "invalid fiscal payment"})
		return
	}
	slices.Sort(req.IDs)
	if len(slices.Compact(req.IDs)) != len(req.IDs) {
		writeJSON(w, 400, ErrorResponse{Error: "duplicate procedure"})
		return
	}
	ids, _ := json.Marshal(req.IDs)
	var id string
	err := h.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var reg register
		if err := tx.Table(registers).Clauses(clause.Locking{Strength: "UPDATE"}).Where("zip=?", claims.Zip).Take(&reg).Error; err != nil {
			return err
		}
		var prior struct {
			ID, Pet    string
			CashierID  uint
			Cash, Card int64
			Discount   int
			IDsMatch   bool `gorm:"column:ids_match"`
		}
		if err := tx.Table(sales).Select("id,pet,cashier_id,cash,card,discount,(refund_of IS NULL AND procedure_ids = ?::jsonb) AS ids_match", string(ids)).Where("zip=? AND request_key=? AND (?='' OR branch=?)", reg.Zip, key, branchOf(r), branchOf(r)).Scan(&prior).Error; err != nil {
			return err
		}
		if prior.ID != "" {
			if prior.Pet != req.Pet || prior.CashierID != claims.UserID || prior.Cash != req.Cash || prior.Card != req.Card || prior.Discount != req.Discount || !prior.IDsMatch {
				return errIdempotencyMismatch
			}
			id = prior.ID
			return nil
		}
		pending, err := shiftPending(tx, reg.Zip)
		if err != nil {
			return err
		}
		if pending || !reg.online() || reg.Shift != 2 || reg.Fn == "" {
			return errRegister
		}
		var count int64
		if err := tx.Table(sales).Where("zip=? AND (state <> 'issued' OR refund_owner IS NOT NULL)", reg.Zip).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return errRegister
		}
		c, names, err := fiscalProfile(tx, reg.Zip, claims.UserID)
		if err != nil {
			return err
		}
		if c.Name == "" {
			return errRegister
		}
		var rows []models.Procedure
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("sk=? AND uuid=? AND phone='0' AND id IN ? AND (?='' OR vetapp_branch='' OR vetapp_branch=?)", reg.Zip, req.Pet, req.IDs, branchOf(r), branchOf(r)).Order("id").Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) != len(req.IDs) {
			return errAlreadyPaid
		}
		nonce := make([]byte, 20)
		if _, err := rand.Read(nonce); err != nil {
			return err
		}
		id = hex.EncodeToString(nonce)
		receipt := fiscal.Receipt{Device: fiscal.Device{Serial: reg.Serial, INN: reg.Inn}, Command: "RegisterCheck", IdCommand: id, IsFiscalCheck: true,
			CashierName: c.Name, CashierVATIN: c.Inn, TaxVariant: strconv.Itoa(reg.TaxSystem), Cash: fiscal.Rubles(req.Cash), ElectronicPayment: fiscal.Rubles(req.Card)}
		var total int64
		for _, p := range rows {
			price, err := moneyMinorUnits(p.Price)
			if err != nil || !receipt.AddService(names[p.TP], price, total, req.Discount, reg.Vat) {
				return errFiscalTotal
			}
			total += price
		}
		if total-(total*int64(req.Discount)+50)/100 != req.Cash+req.Card {
			return errFiscalTotal
		}
		payload, err := json.Marshal(receipt)
		if err != nil {
			return err
		}
		if err := tx.Exec("INSERT INTO "+sales+" (id,zip,pet,cashier_id,request_key,cash,card,discount,procedure_ids,payload,fn,state,branch) VALUES (?,?,?,?,?,?,?,?,?::jsonb,?::jsonb,?,'queued',?)", id, reg.Zip, req.Pet, claims.UserID, key, req.Cash, req.Card, req.Discount, string(ids), string(payload), reg.Fn, branchOf(r)).Error; err != nil {
			return err
		}
		changed := tx.Model(&models.Procedure{}).Where("id IN ? AND sk=? AND phone='0'", req.IDs, reg.Zip).Updates(map[string]any{"phone": "1", "company": "RUB"})
		if changed.Error != nil {
			return changed.Error
		}
		if changed.RowsAffected != int64(len(req.IDs)) {
			return errAlreadyPaid
		}
		return nil
	})
	switch {
	case err == nil:
		writeJSON(w, 200, map[string]string{"id": id})
	case errors.Is(err, gorm.ErrRecordNotFound), errors.Is(err, errRegister), errors.Is(err, errAlreadyPaid), errors.Is(err, errFiscalTotal), errors.Is(err, errIdempotencyMismatch):
		writeJSON(w, 409, ErrorResponse{Error: "check register and payment status"})
	default:
		writeJSON(w, 503, ErrorResponse{Error: "fiscal payment unavailable"})
	}
}

// Polling is outbound from the clinic. The browser never gets the device token
// and cannot post a receipt result. A lost response can only trigger GetRezult.
func (h *PaymentHandler) FiscalPoll(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(token) < 32 || len(token) > 256 {
		writeJSON(w, 401, ErrorResponse{Error: "unauthorized"})
		return
	}
	var poll fiscal.Poll
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	if json.NewDecoder(r.Body).Decode(&poll) != nil {
		writeJSON(w, 400, ErrorResponse{Error: "invalid poll"})
		return
	}
	hash := sha256.Sum256([]byte(token))
	var task fiscal.Task
	err := h.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var reg register
		if err := tx.Table(registers).Clauses(clause.Locking{Strength: "UPDATE"}).Where("token_hash=?", hex.EncodeToString(hash[:])).Take(&reg).Error; err != nil {
			return err
		}
		task.Device = fiscal.Device{Serial: reg.Serial, INN: reg.Inn}
		health := poll.Health
		if health.Device != task.Device || health.FnNumber == "" {
			if err := tx.Table(registers).Where("zip=? AND last_seen IS NOT NULL", reg.Zip).Update("last_seen", nil).Error; err != nil {
				return err
			}
			task.Command = "GetDataKKT"
			return nil
		}
		if err := tx.Table(registers).Where("zip=?", reg.Zip).Updates(map[string]any{"last_seen": time.Now(), "shift": health.SessionState, "fn": health.FnNumber, "refund_agent": poll.Refunds}).Error; err != nil {
			return err
		}
		var job struct {
			ID, Fn, State, RefundOf string
			Payload                 []byte
			Cash, Card              int64
		}
		res := tx.Table(sales).Where("zip=? AND state <> 'issued'", reg.Zip).Scan(&job)
		if res.Error == nil && job.ID == "" {
			return dispatchShift(tx, reg.Zip, health, &task)
		}
		if res.Error != nil {
			return res.Error
		}
		update := func(values map[string]any) error { return tx.Table(sales).Where("id=?", job.ID).Updates(values).Error }
		if job.State == "queued" {
			if health.SessionState != 2 || job.Fn != health.FnNumber || (job.RefundOf != "" && !poll.Refunds) {
				return nil
			}
			if err := json.Unmarshal(job.Payload, &task.Sale); err != nil {
				return err
			}
			if task.Sale.Device != task.Device {
				return errRegister
			}
			task.Command = "RegisterCheck"
			task.IdCommand = job.ID
			return update(map[string]any{"state": "checking"})
		}
		if result := poll.Result; result != nil && result.IdCommand == job.ID {
			if doc, sign, valid := result.Proof(job.ID, job.Fn, job.Cash, job.Card, job.RefundOf != ""); valid {
				return update(map[string]any{"state": "issued", "document": doc, "signature": sign, "issued_at": time.Now()})
			}
			if result.Status == nil || (*result.Status != 1 && *result.Status != 4) {
				if job.State != "review" {
					return update(map[string]any{"state": "review"})
				}
			}
		}
		task.Command = "GetRezult"
		task.IdCommand = job.ID
		return nil
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		writeJSON(w, 401, ErrorResponse{Error: "unauthorized"})
		return
	}
	if err != nil {
		writeJSON(w, 503, ErrorResponse{Error: "register unavailable"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, task)
}
