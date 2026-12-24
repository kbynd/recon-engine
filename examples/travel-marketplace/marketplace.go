package marketplace

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Marketplace orchestrates the B2B Travel Exchange (Suppliers, Hotels, Agents,
// Bookings, FX, Reconciliation, and Live Traffic Simulator) backed exclusively
// by recon-engine's TigerBeetle double-entry ledger.
type Marketplace struct {
	engine      *EngineClient
	suppliers   []Supplier
	agents      []Agent
	supplierMap map[string]Supplier
	agentMap    map[string]Agent
	stayDates   []string
	bookingDate string

	seq        atomic.Uint64
	bookingSeq atomic.Uint64

	mu       sync.RWMutex
	bookings map[string]*Booking
	order    []string // booking refs newest-last
	activity []ActivityEntry
	lastRec  map[string]any
	seeded   bool

	simMu      sync.Mutex
	simRunning bool
	simCancel  context.CancelFunc
	simStats   SimStats
}

// SimStats tracks live traffic simulator counters.
type SimStats struct {
	Running           bool   `json:"running"`
	BookingsAttempted int64  `json:"bookings_attempted"`
	BookingsConfirmed int64  `json:"bookings_confirmed"`
	BookingsCancelled int64  `json:"bookings_cancelled"`
	OverbookBlocked   int64  `json:"overbook_blocked"`
	WalletBlocked     int64  `json:"wallet_blocked"`
	StartedAt         string `json:"started_at,omitempty"`
}

// New creates a Marketplace wired to the given EngineClient.
func New(engine *EngineClient) *Marketplace {
	if tr, ok := http.DefaultTransport.(*http.Transport); ok {
		clone := tr.Clone()
		clone.MaxIdleConns = 64
		clone.MaxIdleConnsPerHost = 64
		engine.HTTP = &http.Client{Transport: clone, Timeout: 15 * time.Second}
	}
	suppliers, agents := DefaultCatalog()
	sm := make(map[string]Supplier, len(suppliers))
	for _, s := range suppliers {
		sm[s.ID] = s
	}
	am := make(map[string]Agent, len(agents))
	for _, a := range agents {
		am[a.ID] = a
	}

	now := time.Now().UTC()
	dates := []string{
		now.AddDate(0, 0, 1).Format("2006-01-02"),
		now.AddDate(0, 0, 2).Format("2006-01-02"),
		now.AddDate(0, 0, 3).Format("2006-01-02"),
	}

	m := &Marketplace{
		engine:      engine,
		suppliers:   suppliers,
		agents:      agents,
		supplierMap: sm,
		agentMap:    am,
		stayDates:   dates,
		bookingDate: now.Format("2006-01-02"),
		bookings:    make(map[string]*Booking),
	}
	// Start live event IDs well above deterministic seed IDs (1000..9999).
	m.seq.Store(uint64(now.UnixMilli()) * 100)
	return m
}

func (m *Marketplace) nextEventID() uint64 { return m.seq.Add(1) }

func (m *Marketplace) addActivity(kind, actor, action, detail string, eventID uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.activity = append(m.activity, ActivityEntry{
		Timestamp: time.Now().UTC().Format("15:04:05"),
		Kind:      kind,
		Actor:     actor,
		Action:    action,
		Detail:    detail,
		EventID:   eventID,
	})
	if len(m.activity) > 120 {
		m.activity = m.activity[len(m.activity)-120:]
	}
}

// Seed loads initial supplier allotments across the 3 upcoming stay dates, funds
// initial agent wallets, and creates a few realistic cross-currency & domestic
// starter bookings so the dashboard immediately shows live activity.
// Uses deterministic event IDs so restarting the app against the same engine is idempotent.
func (m *Marketplace) Seed(ctx context.Context) error {
	var eid uint64 = 1000

	// 1. Load supplier allotments for each hotel, room type, and date.
	for _, s := range m.suppliers {
		for _, h := range s.Hotels {
			for _, rt := range h.RoomTypes {
				for _, d := range m.stayDates {
					eid++
					_, err := m.engine.ExecuteCommand(ctx, "AllotmentLoaded", eid, eid, map[string]any{
						"supplier_id":   s.ID,
						"hotel_code":    h.Code,
						"room_type":     rt.Code,
						"business_date": d,
						"rooms":         rt.InitialRooms,
						"contract_id":   s.ContractID,
					})
					if err != nil {
						return fmt.Errorf("seed allotment %s/%s/%s: %w", h.Code, rt.Code, d, err)
					}
				}
			}
		}
	}

	// 2. Fund agent prepaid wallets in their legal markets.
	var weid uint64 = 2000
	for _, a := range m.agents {
		if a.InitialDeposit <= 0 {
			continue
		}
		weid++
		_, err := m.engine.ExecuteCommand(ctx, "AgentWalletFunded", weid, weid, map[string]any{
			"agent_id":     a.ID,
			"legal_market": a.LegalMarket,
			"amount":       a.InitialDeposit,
			"funding_ref":  "SEED-DEPOSIT-" + strings.ToUpper(a.ID),
		})
		if err != nil {
			return fmt.Errorf("seed wallet %s: %w", a.ID, err)
		}
	}

	m.addActivity("ok", "Exchange", "Bootstrap", fmt.Sprintf("Seeded %d suppliers (%d stay dates) & %d travel agents", len(m.suppliers), len(m.stayDates), len(m.agents)), 0)

	// 3. Create 4 realistic starter bookings (domestic + cross-currency + 1 live pending hold).
	starters := []struct {
		ref      string
		agentID  string
		supID    string
		hotel    string
		room     string
		dateIdx  int
		rooms    int64
		mode     string
		confirm  bool
		seedBase uint64
	}{
		{"BKG-SEED-001", "agt-mmt", "sup-taj", "TAJ-GOA", "DELUXE", 0, 2, "wallet", true, 3001},         // Domestic INR -> INR
		{"BKG-SEED-002", "agt-thomascook", "sup-marriott", "MAR-PAR", "DELUXE", 0, 2, "wallet", true, 3011}, // Cross-FX GBP -> EUR
		{"BKG-SEED-003", "agt-der", "sup-taj", "TAJ-BOM", "SEAVIEW", 1, 1, "wallet", true, 3021},       // Cross-FX EUR -> INR
		{"BKG-SEED-004", "agt-expedia", "sup-accor", "ACC-LON", "LUXURY", 0, 2, "card", true, 3031},    // Cross-FX USD -> GBP (card)
		{"BKG-SEED-005", "agt-mmt", "sup-hilton", "HIL-NYC", "QUEEN", 1, 2, "wallet", false, 3041},     // Live 15m pending hold!
	}
	for _, st := range starters {
		_, err := m.seedBooking(ctx, st.ref, st.agentID, st.supID, st.hotel, st.room, m.stayDates[st.dateIdx], st.rooms, st.mode, st.confirm, st.seedBase)
		if err != nil {
			m.addActivity("rejected", st.agentID, "SeedBooking", err.Error(), st.seedBase)
		}
	}

	m.mu.Lock()
	m.seeded = true
	m.mu.Unlock()
	return nil
}

func (m *Marketplace) findRoom(supplierID, hotelCode, roomType string) (Supplier, Hotel, RoomType, error) {
	s, ok := m.supplierMap[supplierID]
	if !ok {
		return Supplier{}, Hotel{}, RoomType{}, fmt.Errorf("unknown supplier %q", supplierID)
	}
	for _, h := range s.Hotels {
		if h.Code == hotelCode {
			for _, rt := range h.RoomTypes {
				if rt.Code == roomType {
					return s, h, rt, nil
				}
			}
		}
	}
	return Supplier{}, Hotel{}, RoomType{}, fmt.Errorf("unknown room %s/%s for supplier %s", hotelCode, roomType, supplierID)
}

func (m *Marketplace) seedBooking(ctx context.Context, ref, agentID, supplierID, hotelCode, roomType, date string, rooms int64, payMode string, confirm bool, baseID uint64) (*Booking, error) {
	a, ok := m.agentMap[agentID]
	if !ok {
		return nil, fmt.Errorf("unknown agent %q", agentID)
	}
	s, h, rt, err := m.findRoom(supplierID, hotelCode, roomType)
	if err != nil {
		return nil, err
	}
	quote := ComputeQuote(rt.SupplierNetRate, rooms, s.Currency, a)

	holdID := baseID
	res, err := m.engine.ExecuteCommand(ctx, "InventoryHeld", holdID, holdID, map[string]any{
		"booking_ref":   ref,
		"agent_id":      a.ID,
		"supplier_id":   s.ID,
		"hotel_code":    h.Code,
		"room_type":     rt.Code,
		"business_date": date,
		"room_count":    rooms,
	})
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	b := &Booking{
		BookingRef:       ref,
		AgentID:          a.ID,
		AgentName:        a.Name,
		SupplierID:       s.ID,
		SupplierName:     s.Name,
		HotelCode:        h.Code,
		HotelName:        h.Name,
		RoomType:         rt.Code,
		BusinessDate:     date,
		BookingDate:      m.bookingDate,
		Rooms:            rooms,
		LegalMarket:      a.LegalMarket,
		SellCurrency:     a.Currency,
		SupplierCurrency: s.Currency,
		IsCrossFX:        quote.IsCrossFX,
		PaymentMode:      payMode,
		GrossCharged:     quote.GrossCharged,
		SupplierCost:     quote.SupplierCost,
		SupplierCostSell: quote.SupplierCostSell,
		AgentCommission:  quote.AgentCommission,
		PlatformMarkup:   quote.PlatformMarkup,
		TaxAmount:        quote.TaxAmount,
		TaxRateBps:       a.TaxRateBps,
		Status:           "HELD",
		HoldEventID:      holdID,
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	if confirm {
		confirmID := baseID + 1
		payID := baseID + 2
		if _, err := m.engine.ExecuteCommand(ctx, "InventoryConfirmed", confirmID, holdID, map[string]any{
			"rows": []map[string]any{{"correlated_event_id": holdID}},
		}); err != nil {
			return nil, err
		}
		if _, err := m.engine.ExecuteCommand(ctx, "BookingPaid", payID, holdID, map[string]any{
			"booking_ref":         b.BookingRef,
			"agent_id":            b.AgentID,
			"supplier_id":         b.SupplierID,
			"legal_market":        b.LegalMarket,
			"supplier_currency":   b.SupplierCurrency,
			"payment_mode":        b.PaymentMode,
			"correlated_event_id": holdID,
			"gross_charged":       b.GrossCharged,
			"supplier_cost":       b.SupplierCost,
			"supplier_cost_sell":  b.SupplierCostSell,
			"agent_commission":    b.AgentCommission,
			"platform_markup":     b.PlatformMarkup,
			"tax_amount":          b.TaxAmount,
			"booking_date":        b.BookingDate,
			"tax_rate_bps":        b.TaxRateBps,
		}); err != nil {
			return nil, err
		}
		b.Status = "CONFIRMED"
		b.ConfirmEventID = confirmID
		b.PayEventID = payID
	}

	m.mu.Lock()
	m.bookings[b.BookingRef] = b
	m.order = append(m.order, b.BookingRef)
	m.mu.Unlock()
	if !res.Idempotent {
		fx := ""
		if b.IsCrossFX {
			fx = fmt.Sprintf(" [FX %s→%s]", b.SellCurrency, b.SupplierCurrency)
		}
		m.addActivity("ok", a.Name, "Seeded "+b.Status, fmt.Sprintf("%s: %d× %s (%s) on %s%s", b.BookingRef, b.Rooms, h.Code, rt.Code, date, fx), holdID)
	}
	return b, nil
}

// HoldRequest holds rooms for an agent against a supplier.
type HoldRequest struct {
	AgentID      string `json:"agent_id"`
	SupplierID   string `json:"supplier_id"`
	HotelCode    string `json:"hotel_code"`
	RoomType     string `json:"room_type"`
	BusinessDate string `json:"business_date"`
	Rooms        int64  `json:"rooms"`
	PaymentMode  string `json:"payment_mode,omitempty"`
}

// HoldInventory places a 15-minute pending room hold in TigerBeetle.
func (m *Marketplace) HoldInventory(ctx context.Context, req HoldRequest) (*Booking, error) {
	if req.Rooms <= 0 {
		req.Rooms = 1
	}
	a, ok := m.agentMap[req.AgentID]
	if !ok {
		return nil, fmt.Errorf("unknown agent %q", req.AgentID)
	}
	s, h, rt, err := m.findRoom(req.SupplierID, req.HotelCode, req.RoomType)
	if err != nil {
		return nil, err
	}
	payMode := req.PaymentMode
	if payMode == "" {
		payMode = a.DefaultPayMode
	}
	quote := ComputeQuote(rt.SupplierNetRate, req.Rooms, s.Currency, a)

	ref := fmt.Sprintf("BKG-%s-%04d", strings.ToUpper(strings.TrimPrefix(a.ID, "agt-")), m.bookingSeq.Add(1))
	holdID := m.nextEventID()
	_, err = m.engine.ExecuteCommand(ctx, "InventoryHeld", holdID, holdID, map[string]any{
		"booking_ref":   ref,
		"agent_id":      a.ID,
		"supplier_id":   s.ID,
		"hotel_code":    h.Code,
		"room_type":     rt.Code,
		"business_date": req.BusinessDate,
		"room_count":    req.Rooms,
	})
	if err != nil {
		m.addActivity("rejected", a.Name, "Hold Rejected (TB)", fmt.Sprintf("%d× %s/%s on %s: %s", req.Rooms, h.Code, rt.Code, req.BusinessDate, err.Error()), holdID)
		return nil, err
	}

	now := time.Now().UTC()
	b := &Booking{
		BookingRef:       ref,
		AgentID:          a.ID,
		AgentName:        a.Name,
		SupplierID:       s.ID,
		SupplierName:     s.Name,
		HotelCode:        h.Code,
		HotelName:        h.Name,
		RoomType:         rt.Code,
		BusinessDate:     req.BusinessDate,
		BookingDate:      m.bookingDate,
		Rooms:            req.Rooms,
		LegalMarket:      a.LegalMarket,
		SellCurrency:     a.Currency,
		SupplierCurrency: s.Currency,
		IsCrossFX:        quote.IsCrossFX,
		PaymentMode:      payMode,
		GrossCharged:     quote.GrossCharged,
		SupplierCost:     quote.SupplierCost,
		SupplierCostSell: quote.SupplierCostSell,
		AgentCommission:  quote.AgentCommission,
		PlatformMarkup:   quote.PlatformMarkup,
		TaxAmount:        quote.TaxAmount,
		TaxRateBps:       a.TaxRateBps,
		Status:           "HELD",
		HoldEventID:      holdID,
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	m.mu.Lock()
	m.bookings[b.BookingRef] = b
	m.order = append(m.order, b.BookingRef)
	m.mu.Unlock()

	m.addActivity("ok", a.Name, "InventoryHeld (15m TTL)", fmt.Sprintf("%s held %d× %s (%s) on %s", b.BookingRef, b.Rooms, h.Code, rt.Code, req.BusinessDate), holdID)
	return b, nil
}

// ConfirmAndPay executes BookingPaid (enforcing AgentWallet credit limit first!)
// and posts the pending hold (InventoryConfirmed) so a wallet failure never
// converts a hold into a confirmed unpaid room.
func (m *Marketplace) ConfirmAndPay(ctx context.Context, bookingRef string) (*Booking, error) {
	m.mu.RLock()
	b, ok := m.bookings[bookingRef]
	if !ok {
		m.mu.RUnlock()
		return nil, fmt.Errorf("booking %q not found", bookingRef)
	}
	cp := *b
	m.mu.RUnlock()

	if cp.Status != "HELD" {
		return nil, fmt.Errorf("booking %s is %s (must be HELD)", bookingRef, cp.Status)
	}

	// Step 1: Charge AgentWallet / Card first! If AgentWallet lacks funds, TB rejects
	// here with TransferExceedsCredits while the hold remains safely pending (can be topped up or voided).
	payID := m.nextEventID()
	if _, err := m.engine.ExecuteCommand(ctx, "BookingPaid", payID, cp.HoldEventID, map[string]any{
		"booking_ref":         cp.BookingRef,
		"agent_id":            cp.AgentID,
		"supplier_id":         cp.SupplierID,
		"legal_market":        cp.LegalMarket,
		"supplier_currency":   cp.SupplierCurrency,
		"payment_mode":        cp.PaymentMode,
		"correlated_event_id": cp.HoldEventID,
		"gross_charged":       cp.GrossCharged,
		"supplier_cost":       cp.SupplierCost,
		"supplier_cost_sell":  cp.SupplierCostSell,
		"agent_commission":    cp.AgentCommission,
		"platform_markup":     cp.PlatformMarkup,
		"tax_amount":          cp.TaxAmount,
		"booking_date":        cp.BookingDate,
		"tax_rate_bps":        cp.TaxRateBps,
	}); err != nil {
		m.addActivity("rejected", cp.AgentName, "Payment Rejected (TB)", fmt.Sprintf("%s (%s): %s", cp.BookingRef, cp.PaymentMode, err.Error()), payID)
		return nil, err
	}

	// Step 2: Confirm the pending inventory hold.
	confirmID := m.nextEventID()
	if _, err := m.engine.ExecuteCommand(ctx, "InventoryConfirmed", confirmID, cp.HoldEventID, map[string]any{
		"rows": []map[string]any{{"correlated_event_id": cp.HoldEventID}},
	}); err != nil {
		m.addActivity("rejected", cp.AgentName, "Confirm Failed", fmt.Sprintf("%s: %s", cp.BookingRef, err.Error()), confirmID)
		return nil, err
	}

	m.mu.Lock()
	b = m.bookings[bookingRef]
	b.Status = "CONFIRMED"
	b.PayEventID = payID
	b.ConfirmEventID = confirmID
	b.UpdatedAt = time.Now().UTC()
	out := *b
	m.mu.Unlock()

	fxTag := ""
	if out.IsCrossFX {
		fxTag = fmt.Sprintf(" [FX %s→%s]", out.SellCurrency, out.SupplierCurrency)
	}
	m.addActivity("ok", out.AgentName, "Confirmed & Paid", fmt.Sprintf("%s: %d× %s/%s via %s%s", out.BookingRef, out.Rooms, out.HotelCode, out.RoomType, out.PaymentMode, fxTag), payID)
	return &out, nil
}

// InstantBook runs HoldInventory followed immediately by ConfirmAndPay.
// If payment fails (e.g. insufficient wallet balance), it automatically voids
// the temporary hold so rooms return to the supplier immediately.
func (m *Marketplace) InstantBook(ctx context.Context, req HoldRequest) (*Booking, error) {
	b, err := m.HoldInventory(ctx, req)
	if err != nil {
		return nil, err
	}
	confirmed, err := m.ConfirmAndPay(ctx, b.BookingRef)
	if err != nil {
		_, _ = m.VoidHold(ctx, b.BookingRef)
		return nil, err
	}
	return confirmed, nil
}

// VoidHold voids a pending hold and returns rooms to SupplierInventory.
func (m *Marketplace) VoidHold(ctx context.Context, bookingRef string) (*Booking, error) {
	m.mu.RLock()
	b, ok := m.bookings[bookingRef]
	if !ok {
		m.mu.RUnlock()
		return nil, fmt.Errorf("booking %q not found", bookingRef)
	}
	cp := *b
	m.mu.RUnlock()
	if cp.Status != "HELD" {
		return nil, fmt.Errorf("booking %s is %s (cannot void)", bookingRef, cp.Status)
	}
	voidID := m.nextEventID()
	if _, err := m.engine.ExecuteCommand(ctx, "InventoryVoided", voidID, cp.HoldEventID, map[string]any{
		"rows": []map[string]any{{"correlated_event_id": cp.HoldEventID}},
	}); err != nil {
		return nil, err
	}
	m.mu.Lock()
	b = m.bookings[bookingRef]
	b.Status = "VOIDED"
	b.UpdatedAt = time.Now().UTC()
	out := *b
	m.mu.Unlock()
	m.addActivity("ok", out.AgentName, "Hold Voided", fmt.Sprintf("%s released %d× %s/%s", out.BookingRef, out.Rooms, out.HotelCode, out.RoomType), voidID)
	return &out, nil
}

// CancelBooking executes atomic BookingCancelled (releases rooms + reverses
// SupplierPayable/FX/Commission/Margin/Tax + refunds AgentWallet/Card).
func (m *Marketplace) CancelBooking(ctx context.Context, bookingRef string) (*Booking, error) {
	m.mu.RLock()
	b, ok := m.bookings[bookingRef]
	if !ok {
		m.mu.RUnlock()
		return nil, fmt.Errorf("booking %q not found", bookingRef)
	}
	cp := *b
	m.mu.RUnlock()
	if cp.Status != "CONFIRMED" {
		return nil, fmt.Errorf("booking %s is %s (only CONFIRMED bookings can be cancelled)", bookingRef, cp.Status)
	}

	// Inspect live TigerBeetle balances to determine whether supplier, FX, or
	// agent commission were already settled/paid out, and route to clawback /
	// FX refund transit accounts automatically without violating TB guards.
	postSupplierSettle := false
	if av, err := m.engine.QueryAccount(ctx, "SupplierPayable", map[string]string{
		"supplier_id":       cp.SupplierID,
		"booking_date":      cp.BookingDate,
		"supplier_currency": cp.SupplierCurrency,
	}); err == nil && av.Views["net_balance"] < cp.SupplierCost {
		postSupplierSettle = true
	}

	postCommPayout := false
	if cp.AgentCommission > 0 {
		if av, err := m.engine.QueryAccount(ctx, "AgentCommissionPayable", map[string]string{
			"agent_id":      cp.AgentID,
			"legal_market":  cp.LegalMarket,
			"sell_currency": cp.SellCurrency,
		}); err == nil && av.Views["payable"] < cp.AgentCommission {
			postCommPayout = true
		}
	}

	postFXSettle := false
	if cp.IsCrossFX {
		sellAV, err1 := m.engine.QueryAccount(ctx, "FXTransitSell", map[string]string{
			"sell_currency":     cp.SellCurrency,
			"supplier_currency": cp.SupplierCurrency,
			"booking_date":      cp.BookingDate,
		})
		buyAV, err2 := m.engine.QueryAccount(ctx, "FXTransitBuy", map[string]string{
			"supplier_currency": cp.SupplierCurrency,
			"sell_currency":     cp.SellCurrency,
			"booking_date":      cp.BookingDate,
		})
		if (err1 == nil && sellAV.Views["net_balance"] < cp.SupplierCostSell) ||
			(err2 == nil && buyAV.Views["net_exposure"] < cp.SupplierCost) {
			postFXSettle = true
		}
	}

	cancelID := m.nextEventID()
	if _, err := m.engine.ExecuteCommand(ctx, "BookingCancelled", cancelID, cp.HoldEventID, map[string]any{
		"booking_ref":              cp.BookingRef,
		"agent_id":                 cp.AgentID,
		"supplier_id":              cp.SupplierID,
		"hotel_code":               cp.HotelCode,
		"room_type":                cp.RoomType,
		"business_date":            cp.BusinessDate,
		"rooms":                    cp.Rooms,
		"legal_market":             cp.LegalMarket,
		"supplier_currency":        cp.SupplierCurrency,
		"payment_mode":             cp.PaymentMode,
		"correlated_event_id":      cp.HoldEventID,
		"gross_refunded":           cp.GrossCharged,
		"supplier_refund":          cp.SupplierCost,
		"supplier_refund_sell":     cp.SupplierCostSell,
		"commission_reversal":      cp.AgentCommission,
		"markup_reversal":          cp.PlatformMarkup,
		"tax_reversal":             cp.TaxAmount,
		"post_supplier_settlement": postSupplierSettle,
		"post_fx_settlement":       postFXSettle,
		"post_commission_payout":   postCommPayout,
		"booking_date":             cp.BookingDate,
		"tax_rate_bps":             cp.TaxRateBps,
	}); err != nil {
		m.addActivity("rejected", cp.AgentName, "Cancel Rejected (TB)", fmt.Sprintf("%s: %s", cp.BookingRef, err.Error()), cancelID)
		return nil, err
	}

	m.mu.Lock()
	b = m.bookings[bookingRef]
	b.Status = "CANCELLED"
	b.CancelEventID = cancelID
	b.UpdatedAt = time.Now().UTC()
	out := *b
	m.mu.Unlock()
	var notes []string
	if postSupplierSettle {
		notes = append(notes, "SupplierReceivable clawback")
	}
	if postCommPayout {
		notes = append(notes, "AgentCommissionClawback")
	}
	if postFXSettle {
		notes = append(notes, "FXRefundTransit")
	}
	extra := ""
	if len(notes) > 0 {
		extra = " [" + strings.Join(notes, ", ") + "]"
	}
	m.addActivity("ok", out.AgentName, "Cancelled & Refunded", fmt.Sprintf("%s returned %d× %s/%s & refunded %s%s", out.BookingRef, out.Rooms, out.HotelCode, out.RoomType, out.PaymentMode, extra), cancelID)
	return &out, nil
}

// FundAgentWallet credits an agent's prepaid wallet / credit line.
func (m *Marketplace) FundAgentWallet(ctx context.Context, agentID string, amount int64) error {
	a, ok := m.agentMap[agentID]
	if !ok {
		return fmt.Errorf("unknown agent %q", agentID)
	}
	if amount <= 0 {
		return fmt.Errorf("amount must be > 0")
	}
	eid := m.nextEventID()
	_, err := m.engine.ExecuteCommand(ctx, "AgentWalletFunded", eid, eid, map[string]any{
		"agent_id":     a.ID,
		"legal_market": a.LegalMarket,
		"amount":       amount,
		"funding_ref":  fmt.Sprintf("TOPUP-%d", eid),
	})
	if err != nil {
		return err
	}
	m.addActivity("settle", a.Name, "Wallet Funded", fmt.Sprintf("Credited %s %.2f to %s wallet", a.Currency, float64(amount)/100.0, a.LegalMarket), eid)
	return nil
}

// PayAgentCommission disburses the full accrued AgentCommissionPayable to the agent.
func (m *Marketplace) PayAgentCommission(ctx context.Context, agentID string) (int64, error) {
	a, ok := m.agentMap[agentID]
	if !ok {
		return 0, fmt.Errorf("unknown agent %q", agentID)
	}
	av, err := m.engine.QueryAccount(ctx, "AgentCommissionPayable", map[string]string{
		"agent_id":      a.ID,
		"legal_market":  a.LegalMarket,
		"sell_currency": a.Currency,
	})
	if err != nil {
		return 0, err
	}
	payable := av.Views["payable"]
	if payable <= 0 {
		return 0, fmt.Errorf("no accrued commission payable for %s", a.Name)
	}
	eid := m.nextEventID()
	if _, err := m.engine.ExecuteCommand(ctx, "AgentCommissionPaid", eid, eid, map[string]any{
		"agent_id":     a.ID,
		"legal_market": a.LegalMarket,
		"amount":       payable,
		"payout_ref":   fmt.Sprintf("COMM-%s-%d", a.ID, eid),
	}); err != nil {
		return 0, err
	}
	m.addActivity("settle", a.Name, "Commission Paid", fmt.Sprintf("Wired %s %.2f earned commission", a.Currency, float64(payable)/100.0), eid)
	return payable, nil
}

// AdjustAllotment loads or revokes rooms for a supplier/hotel/room/date.
func (m *Marketplace) AdjustAllotment(ctx context.Context, supplierID, hotelCode, roomType, date string, rooms int64, revoke bool) error {
	s, h, rt, err := m.findRoom(supplierID, hotelCode, roomType)
	if err != nil {
		return err
	}
	if rooms <= 0 {
		return fmt.Errorf("rooms must be > 0")
	}
	eid := m.nextEventID()
	if revoke {
		_, err = m.engine.ExecuteCommand(ctx, "AllotmentRevoked", eid, eid, map[string]any{
			"supplier_id":         s.ID,
			"hotel_code":          h.Code,
			"room_type":           rt.Code,
			"business_date":       date,
			"rooms":               rooms,
			"amendment_id":        fmt.Sprintf("AMD-%d", eid),
			"correlated_event_id": eid,
		})
		if err != nil {
			m.addActivity("rejected", s.Name, "Revoke Blocked (TB)", fmt.Sprintf("-%d× %s/%s on %s: %s", rooms, h.Code, rt.Code, date, err.Error()), eid)
			return err
		}
		m.addActivity("ok", s.Name, "Allotment Revoked", fmt.Sprintf("-%d× %s (%s) on %s", rooms, h.Code, rt.Code, date), eid)
		return nil
	}
	_, err = m.engine.ExecuteCommand(ctx, "AllotmentLoaded", eid, eid, map[string]any{
		"supplier_id":   s.ID,
		"hotel_code":    h.Code,
		"room_type":     rt.Code,
		"business_date": date,
		"rooms":         rooms,
		"contract_id":   s.ContractID,
	})
	if err != nil {
		return err
	}
	m.addActivity("ok", s.Name, "Allotment Loaded", fmt.Sprintf("+%d× %s (%s) on %s", rooms, h.Code, rt.Code, date), eid)
	return nil
}

// SettleSupplier runs SupplierSettlementRun (verifying I7 SettlementClearing == 0).
func (m *Marketplace) SettleSupplier(ctx context.Context, supplierID string) (int64, error) {
	s, ok := m.supplierMap[supplierID]
	if !ok {
		return 0, fmt.Errorf("unknown supplier %q", supplierID)
	}
	av, err := m.engine.QueryAccount(ctx, "SupplierPayable", map[string]string{
		"supplier_id":       s.ID,
		"booking_date":      m.bookingDate,
		"supplier_currency": s.Currency,
	})
	if err != nil {
		return 0, err
	}
	bal := av.Views["net_balance"]
	if bal <= 0 {
		return 0, fmt.Errorf("no open payable balance for %s on %s", s.Name, m.bookingDate)
	}
	eid := m.nextEventID()
	_, err = m.engine.ExecuteCommand(ctx, "SupplierSettlementRun", eid, eid, map[string]any{
		"supplier_id":       s.ID,
		"contract_id":       s.ContractID,
		"period_ref":        fmt.Sprintf("%s-%d", m.bookingDate, eid%10000),
		"supplier_currency": s.Currency,
		"rows": []map[string]any{{
			"correlated_event_id": eid,
			"amount":              bal,
			"booking_date":        m.bookingDate,
		}},
	})
	if err != nil {
		m.addActivity("rejected", s.Name, "Settlement Failed", err.Error(), eid)
		return 0, err
	}
	m.addActivity("settle", s.Name, "Supplier Settled (I7)", fmt.Sprintf("Wired %s %.2f via SettlementClearing (net 0 verified)", s.Currency, float64(bal)/100.0), eid)
	return bal, nil
}

// SettleFX settles an open cross-currency FXTransitSell/FXTransitBuy pair with a realistic 0.5% treasury spread.
func (m *Marketplace) SettleFX(ctx context.Context, sellCcy, supCcy string) (map[string]any, error) {
	sellAV, err := m.engine.QueryAccount(ctx, "FXTransitSell", map[string]string{
		"sell_currency":     sellCcy,
		"supplier_currency": supCcy,
		"booking_date":      m.bookingDate,
	})
	if err != nil {
		return nil, err
	}
	buyAV, err := m.engine.QueryAccount(ctx, "FXTransitBuy", map[string]string{
		"supplier_currency": supCcy,
		"sell_currency":     sellCcy,
		"booking_date":      m.bookingDate,
	})
	if err != nil {
		return nil, err
	}
	bookedSell := sellAV.Views["net_balance"]
	buyAmt := buyAV.Views["net_exposure"]
	if bookedSell <= 0 || buyAmt <= 0 {
		return nil, fmt.Errorf("no open FX transit exposure for %s→%s", sellCcy, supCcy)
	}
	// Simulate a 0.4% treasury execution gain (actual_sell < booked_sell).
	gain := bookedSell * 40 / 10000
	if gain < 1 && bookedSell > 1 {
		gain = 1
	}
	actualSell := bookedSell - gain
	eid := m.nextEventID()
	_, err = m.engine.ExecuteCommand(ctx, "FXSettled", eid, eid, map[string]any{
		"sell_currency":      sellCcy,
		"supplier_currency":  supCcy,
		"fx_date":            m.bookingDate,
		"booked_sell_amount": bookedSell,
		"actual_sell_amount": actualSell,
		"buy_amount":         buyAmt,
		"fx_gain_amount":     gain,
		"fx_loss_amount":     0,
	})
	if err != nil {
		return nil, err
	}
	m.addActivity("fx", "Treasury", "FX Settled", fmt.Sprintf("%s %.2f → %s %.2f (FX Gain: %s %.2f)", sellCcy, float64(bookedSell)/100.0, supCcy, float64(buyAmt)/100.0, sellCcy, float64(gain)/100.0), eid)
	return map[string]any{
		"sell_currency": sellCcy, "supplier_currency": supCcy,
		"booked_sell": bookedSell, "buy_amount": buyAmt, "fx_gain": gain,
	}, nil
}

// RunReconcile executes P1 external comparison + P2/P4/P5 blocking proofs on recon-engine.
// When simulateDrift is true, it injects a realistic supplier extranet mismatch (-2 rooms on TAJ-GOA DELUXE)
// so operators can see P1 flag the drift and resolve it with T7 InventoryCorrection.
func (m *Marketplace) RunReconcile(ctx context.Context, simulateDrift bool) (map[string]any, error) {
	var ext []map[string]any
	if simulateDrift {
		// Query current ledger availability for TAJ-GOA DELUXE on stayDates[0], then report 2 fewer rooms from supplier extranet.
		av, err := m.engine.QueryAccount(ctx, "SupplierInventory", map[string]string{
			"supplier_id":   "sup-taj",
			"business_date": m.stayDates[0],
			"hotel_code":    "TAJ-GOA",
			"room_type":     "DELUXE",
		})
		if err == nil {
			expected := av.Views["available"] - 2
			if expected < 0 {
				expected = av.Views["available"] + 2
			}
			ext = append(ext, map[string]any{
				"account": "SupplierInventory",
				"params": map[string]string{
					"supplier_id":   "sup-taj",
					"business_date": m.stayDates[0],
					"hotel_code":    "TAJ-GOA",
					"room_type":     "DELUXE",
				},
				"expected": map[string]int64{
					"available": expected,
				},
			})
		}
	}
	ref := fmt.Sprintf("RECON-%d", time.Now().UTC().UnixMilli())
	res, err := m.engine.Reconcile(ctx, ref, ext)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.lastRec = res
	m.mu.Unlock()
	status := "COMPLETED"
	if sess, ok := res["session"].(map[string]any); ok {
		if st, ok := sess["status"].(string); ok && st != "" {
			status = st
		}
	}
	detail := fmt.Sprintf("Session %s -> %s (P2/P4/P5 proofs checked)", ref, status)
	if simulateDrift {
		detail += " + P1 Taj Goa extranet drift injected"
	}
	m.addActivity("recon", "Recon Engine", "Reconciliation Run", detail, 0)
	return res, nil
}

// ResolveDrift resolves a P1 reconciliation exception with a T7 InventoryCorrection event.
func (m *Marketplace) ResolveDrift(ctx context.Context, exID, resolution, supplierID, hotelCode, roomType, date string, delta int64, corrType string) (map[string]any, error) {
	var corr map[string]any
	if resolution == "CORRECTED" && delta > 0 {
		eid := m.nextEventID()
		if corrType == "" {
			corrType = "supplier_writedown"
		}
		corr = map[string]any{
			"flow":           "InventoryCorrection",
			"event_id":       eid,
			"correlation_id": eid,
			"timestamp":      time.Now().UTC().Format(time.RFC3339Nano),
			"payload": map[string]any{
				"correction_type": corrType,
				"supplier_id":     supplierID,
				"hotel_code":      hotelCode,
				"room_type":       roomType,
				"business_date":   date,
				"delta":           delta,
				"session_id":      eid,
			},
		}
	}
	res, err := m.engine.ResolveException(ctx, exID, resolution, fmt.Sprintf("Resolved via marketplace ops (%s %d rooms)", corrType, delta), corr)
	if err != nil {
		return nil, err
	}
	m.addActivity("recon", "Ops Desk", "Exception Resolved (T7)", fmt.Sprintf("Exception %s -> %s (%s %d× %s/%s)", exID, resolution, corrType, delta, hotelCode, roomType), 0)
	return res, nil
}

// ToggleSimulator starts or stops the concurrent multi-agent live traffic simulator.
func (m *Marketplace) ToggleSimulator() SimStats {
	m.simMu.Lock()
	defer m.simMu.Unlock()
	if m.simRunning {
		if m.simCancel != nil {
			m.simCancel()
		}
		m.simRunning = false
		m.simStats.Running = false
		m.addActivity("sim", "Traffic Sim", "Stopped", fmt.Sprintf("Confirmed=%d Cancelled=%d OverbookBlocked=%d WalletBlocked=%d",
			m.simStats.BookingsConfirmed, m.simStats.BookingsCancelled, m.simStats.OverbookBlocked, m.simStats.WalletBlocked), 0)
		return m.simStats
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.simCancel = cancel
	m.simRunning = true
	m.simStats = SimStats{Running: true, StartedAt: time.Now().UTC().Format("15:04:05")}
	m.addActivity("sim", "Traffic Sim", "Started", "4 agents concurrently booking, cancelling & racing across 4 suppliers", 0)
	go m.runSimLoop(ctx)
	return m.simStats
}

func (m *Marketplace) runSimLoop(ctx context.Context) {
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	ticker := time.NewTicker(1400 * time.Millisecond)
	defer ticker.Stop()

	type roomOption struct {
		supID string
		hotel string
		room  string
	}
	var options []roomOption
	for _, s := range m.suppliers {
		for _, h := range s.Hotels {
			for _, rt := range h.RoomTypes {
				options = append(options, roomOption{s.ID, h.Code, rt.Code})
			}
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// 20% chance to cancel an existing confirmed booking so inventory churns organically.
			if rng.Intn(100) < 20 {
				var targetRef string
				m.mu.RLock()
				for i := len(m.order) - 1; i >= 0; i-- {
					b := m.bookings[m.order[i]]
					if b != nil && b.Status == "CONFIRMED" && !strings.HasPrefix(b.BookingRef, "BKG-SEED-") {
						targetRef = b.BookingRef
						break
					}
				}
				m.mu.RUnlock()
				if targetRef != "" {
					if _, err := m.CancelBooking(ctx, targetRef); err == nil {
						m.simMu.Lock()
						m.simStats.BookingsCancelled++
						m.simMu.Unlock()
						continue
					}
				}
			}

			// Otherwise pick a random agent + random supplier room + random stay date and book 1-2 rooms.
			agent := m.agents[rng.Intn(len(m.agents))]
			opt := options[rng.Intn(len(options))]
			date := m.stayDates[rng.Intn(len(m.stayDates))]
			rooms := int64(1 + rng.Intn(2))

			m.simMu.Lock()
			m.simStats.BookingsAttempted++
			m.simMu.Unlock()

			_, err := m.InstantBook(ctx, HoldRequest{
				AgentID:      agent.ID,
				SupplierID:   opt.supID,
				HotelCode:    opt.hotel,
				RoomType:     opt.room,
				BusinessDate: date,
				Rooms:        rooms,
				PaymentMode:  agent.DefaultPayMode,
			})
			m.simMu.Lock()
			if err == nil {
				m.simStats.BookingsConfirmed++
			} else if strings.Contains(err.Error(), "TransferExceedsCredits") {
				// Distinguish overbooking vs wallet limit based on recent activity text or simple check.
				if strings.Contains(err.Error(), "InventoryHeld") {
					m.simStats.OverbookBlocked++
				} else {
					m.simStats.WalletBlocked++
				}
			}
			m.simMu.Unlock()
		}
	}
}

// --- Live State Snapshot (Read directly from TigerBeetle account views) ---

type RoomSlotState struct {
	SupplierID      string `json:"supplier_id"`
	SupplierName    string `json:"supplier_name"`
	SupplierCcy     string `json:"supplier_currency"`
	HotelCode       string `json:"hotel_code"`
	HotelName       string `json:"hotel_name"`
	City            string `json:"city"`
	RoomType        string `json:"room_type"`
	RoomName        string `json:"room_name"`
	BusinessDate    string `json:"business_date"`
	SupplierNetRate int64  `json:"supplier_net_rate"`
	Allotted        int64  `json:"allotted"`
	Available       int64  `json:"available"`
	OnHold          int64  `json:"on_hold"`
	Confirmed       int64  `json:"confirmed"`
}

type SupplierLedgerState struct {
	Supplier
	PayableNet     int64 `json:"payable_net"`
	PayableAccrued int64 `json:"payable_accrued"`
	PayableSettled int64 `json:"payable_settled"`
	ClawbackOwed   int64 `json:"clawback_owed"`
	BankWired      int64 `json:"bank_wired"`
	TotalAllotted  int64 `json:"total_allotted"`
	TotalAvailable int64 `json:"total_available"`
	TotalOnHold    int64 `json:"total_on_hold"`
	TotalConfirmed int64 `json:"total_confirmed"`
}

type AgentLedgerState struct {
	Agent
	WalletAvailable    int64 `json:"wallet_available"`
	WalletFunded       int64 `json:"wallet_funded"`
	WalletSpent        int64 `json:"wallet_spent"`
	CommissionPayable  int64 `json:"commission_payable"`
	CommissionEarned   int64 `json:"commission_earned"`
	CommissionPaid     int64 `json:"commission_paid"`
	CommissionClawback int64 `json:"commission_clawback"`
	RoomsConfirmed     int64 `json:"rooms_confirmed"`
	RoomsHeld          int64 `json:"rooms_held"`
}

type MatrixCell struct {
	AgentID        string `json:"agent_id"`
	SupplierID     string `json:"supplier_id"`
	ConfirmedRooms int64  `json:"confirmed_rooms"`
	HeldRooms      int64  `json:"held_rooms"`
	CancelledRooms int64  `json:"cancelled_rooms"`
}

type FXPairState struct {
	SellCurrency     string `json:"sell_currency"`
	SupplierCurrency string `json:"supplier_currency"`
	TransitSell      int64  `json:"transit_sell"`
	TransitBuy       int64  `json:"transit_buy"`
	RefundSell       int64  `json:"refund_sell"`
	RefundBuy        int64  `json:"refund_buy"`
	RealizedGain     int64  `json:"realized_gain"`
}

type MarketBookState struct {
	LegalMarket    string `json:"legal_market"`
	Currency       string `json:"currency"`
	PlatformMargin int64  `json:"platform_margin"`
	TaxLiability   int64  `json:"tax_liability"`
	GatewayNet     int64  `json:"gateway_net"`
}

type MarketplaceState struct {
	BookingDate string                `json:"booking_date"`
	StayDates   []string              `json:"stay_dates"`
	Suppliers   []SupplierLedgerState `json:"suppliers"`
	Agents      []AgentLedgerState    `json:"agents"`
	Inventory   []RoomSlotState       `json:"inventory"`
	Matrix      []MatrixCell          `json:"matrix"`
	FXPairs     []FXPairState         `json:"fx_pairs"`
	Markets     []MarketBookState     `json:"markets"`
	Bookings    []Booking             `json:"bookings"`
	Activity    []ActivityEntry       `json:"activity"`
	Exceptions  []map[string]any      `json:"exceptions"`
	Schedules   []map[string]any      `json:"schedules"`
	LastRecon   map[string]any        `json:"last_recon,omitempty"`
	Simulator   SimStats              `json:"simulator"`
	EngineURL   string                `json:"engine_url"`
	Tenant      string                `json:"tenant"`
}

// Snapshot reads live balances directly from recon-engine's TigerBeetle account
// views using a bounded worker pool so the UI always reflects ground-truth TB state.
func (m *Marketplace) Snapshot(ctx context.Context) (*MarketplaceState, error) {
	sem := make(chan struct{}, 24)
	var wg sync.WaitGroup
	var mu sync.Mutex

	run := func(fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			fn()
		}()
	}

	// 1. Build room slot list & query SupplierInventory + SupplierAllotment.
	var slots []RoomSlotState
	for _, s := range m.suppliers {
		for _, h := range s.Hotels {
			for _, rt := range h.RoomTypes {
				for _, d := range m.stayDates {
					slots = append(slots, RoomSlotState{
						SupplierID: s.ID, SupplierName: s.Name, SupplierCcy: s.Currency,
						HotelCode: h.Code, HotelName: h.Name, City: h.City,
						RoomType: rt.Code, RoomName: rt.Name, BusinessDate: d,
						SupplierNetRate: rt.SupplierNetRate,
					})
				}
			}
		}
	}
	for i := range slots {
		idx := i
		sl := slots[idx]
		run(func() {
			av, err := m.engine.QueryAccount(ctx, "SupplierInventory", map[string]string{
				"supplier_id": sl.SupplierID, "business_date": sl.BusinessDate,
				"hotel_code": sl.HotelCode, "room_type": sl.RoomType,
			})
			if err == nil {
				mu.Lock()
				slots[idx].Available = av.Views["available"]
				slots[idx].OnHold = av.Views["on_hold"]
				mu.Unlock()
			}
		})
		run(func() {
			av, err := m.engine.QueryAccount(ctx, "SupplierAllotment", map[string]string{
				"supplier_id": sl.SupplierID, "business_date": sl.BusinessDate,
				"hotel_code": sl.HotelCode, "room_type": sl.RoomType,
			})
			if err == nil {
				mu.Lock()
				slots[idx].Allotted = av.Views["net_allotment"]
				mu.Unlock()
			}
		})
	}

	// 2. Query Agent × Supplier bookings directly from AgentSupplierBookings TB accounts!
	type cellKey struct{ agentID, supplierID string }
	matrixMap := make(map[cellKey]*MatrixCell)
	for _, a := range m.agents {
		for _, s := range m.suppliers {
			matrixMap[cellKey{a.ID, s.ID}] = &MatrixCell{AgentID: a.ID, SupplierID: s.ID}
		}
	}
	for _, a := range m.agents {
		ag := a
		for i := range slots {
			slotIdx := i
			slot := slots[slotIdx]
			run(func() {
				av, err := m.engine.QueryAccount(ctx, "AgentSupplierBookings", map[string]string{
					"agent_id": ag.ID, "supplier_id": slot.SupplierID,
					"business_date": slot.BusinessDate, "hotel_code": slot.HotelCode, "room_type": slot.RoomType,
				})
				if err == nil {
					mu.Lock()
					cell := matrixMap[cellKey{ag.ID, slot.SupplierID}]
					conf := av.Views["confirmed_rooms"]
					cell.ConfirmedRooms += conf
					cell.HeldRooms += av.Views["held_rooms"]
					cell.CancelledRooms += av.Views["cancelled_rooms"]
					// Net active confirmed rooms for this slot across all agents (excludes cancelled rooms).
					slots[slotIdx].Confirmed += conf
					mu.Unlock()
				}
			})
		}
	}

	// 3. Query Supplier financial accounts.
	supStates := make([]SupplierLedgerState, len(m.suppliers))
	for i, s := range m.suppliers {
		supStates[i] = SupplierLedgerState{Supplier: s}
		idx := i
		sup := s
		run(func() {
			av, err := m.engine.QueryAccount(ctx, "SupplierPayable", map[string]string{
				"supplier_id": sup.ID, "booking_date": m.bookingDate, "supplier_currency": sup.Currency,
			})
			if err == nil {
				mu.Lock()
				supStates[idx].PayableNet = av.Views["net_balance"]
				supStates[idx].PayableAccrued = av.Views["total_accrued"]
				supStates[idx].PayableSettled = av.Views["total_settled"]
				mu.Unlock()
			}
		})
		run(func() {
			av, err := m.engine.QueryAccount(ctx, "SupplierBankMirror", map[string]string{
				"supplier_id": sup.ID, "supplier_currency": sup.Currency,
			})
			if err == nil {
				mu.Lock()
				supStates[idx].BankWired = av.Views["total_wired"]
				mu.Unlock()
			}
		})
		run(func() {
			av, err := m.engine.QueryAccount(ctx, "SupplierReceivable", map[string]string{
				"supplier_id": sup.ID, "supplier_currency": sup.Currency,
			})
			if err == nil {
				mu.Lock()
				supStates[idx].ClawbackOwed = av.Views["owed_by_supplier"]
				mu.Unlock()
			}
		})
	}

	// 4. Query Agent financial accounts.
	agentStates := make([]AgentLedgerState, len(m.agents))
	for i, a := range m.agents {
		agentStates[i] = AgentLedgerState{Agent: a}
		idx := i
		ag := a
		run(func() {
			av, err := m.engine.QueryAccount(ctx, "AgentWallet", map[string]string{
				"agent_id": ag.ID, "legal_market": ag.LegalMarket, "sell_currency": ag.Currency,
			})
			if err == nil {
				mu.Lock()
				agentStates[idx].WalletAvailable = av.Views["available_balance"]
				agentStates[idx].WalletFunded = av.Views["total_funded"]
				agentStates[idx].WalletSpent = av.Views["total_spent"]
				mu.Unlock()
			}
		})
		run(func() {
			av, err := m.engine.QueryAccount(ctx, "AgentCommissionPayable", map[string]string{
				"agent_id": ag.ID, "legal_market": ag.LegalMarket, "sell_currency": ag.Currency,
			})
			if err == nil {
				mu.Lock()
				agentStates[idx].CommissionPayable = av.Views["payable"]
				agentStates[idx].CommissionEarned = av.Views["total_earned"]
				agentStates[idx].CommissionPaid = av.Views["total_paid"]
				mu.Unlock()
			}
		})
		run(func() {
			av, err := m.engine.QueryAccount(ctx, "AgentCommissionClawback", map[string]string{
				"agent_id": ag.ID, "legal_market": ag.LegalMarket, "sell_currency": ag.Currency,
			})
			if err == nil {
				mu.Lock()
				agentStates[idx].CommissionClawback = av.Views["owed_by_agent"]
				mu.Unlock()
			}
		})
	}

	// 5. Query Market books (PlatformRevenue, TaxPayable, PaymentGatewayMirror).
	marketSpecs := []struct{ market, ccy, tier string }{
		{"IN", "INR", "1800"},
		{"GB", "GBP", "2000"},
		{"DE", "EUR", "1900"},
		{"US", "USD", "0"},
	}
	markets := make([]MarketBookState, len(marketSpecs))
	for i, ms := range marketSpecs {
		markets[i] = MarketBookState{LegalMarket: ms.market, Currency: ms.ccy}
		idx, spec := i, ms
		run(func() {
			if av, err := m.engine.QueryAccount(ctx, "PlatformRevenue", map[string]string{
				"legal_market": spec.market, "booking_date": m.bookingDate, "sell_currency": spec.ccy,
			}); err == nil {
				mu.Lock()
				markets[idx].PlatformMargin = av.Views["net_margin"]
				mu.Unlock()
			}
		})
		run(func() {
			if av, err := m.engine.QueryAccount(ctx, "TaxPayable", map[string]string{
				"legal_market": spec.market, "booking_date": m.bookingDate, "tax_tier": spec.tier, "sell_currency": spec.ccy,
			}); err == nil {
				mu.Lock()
				markets[idx].TaxLiability = av.Views["net_liability"]
				mu.Unlock()
			}
		})
		run(func() {
			if av, err := m.engine.QueryAccount(ctx, "PaymentGatewayMirror", map[string]string{
				"legal_market": spec.market, "sell_currency": spec.ccy,
			}); err == nil {
				mu.Lock()
				markets[idx].GatewayNet = av.Views["net_balance"]
				mu.Unlock()
			}
		})
	}

	// 6. Query cross-currency FX pairs.
	ccys := []string{"INR", "GBP", "EUR", "USD"}
	var fxPairs []FXPairState
	for _, sc := range ccys {
		for _, vc := range ccys {
			if sc != vc {
				fxPairs = append(fxPairs, FXPairState{SellCurrency: sc, SupplierCurrency: vc})
			}
		}
	}
	for i := range fxPairs {
		idx := i
		sc, vc := fxPairs[idx].SellCurrency, fxPairs[idx].SupplierCurrency
		run(func() {
			if av, err := m.engine.QueryAccount(ctx, "FXTransitSell", map[string]string{
				"sell_currency": sc, "supplier_currency": vc, "booking_date": m.bookingDate,
			}); err == nil {
				mu.Lock()
				fxPairs[idx].TransitSell = av.Views["net_balance"]
				mu.Unlock()
			}
		})
		run(func() {
			if av, err := m.engine.QueryAccount(ctx, "FXTransitBuy", map[string]string{
				"supplier_currency": vc, "sell_currency": sc, "booking_date": m.bookingDate,
			}); err == nil {
				mu.Lock()
				fxPairs[idx].TransitBuy = av.Views["net_exposure"]
				mu.Unlock()
			}
		})
		run(func() {
			if av, err := m.engine.QueryAccount(ctx, "FXGainLoss", map[string]string{
				"sell_currency": sc, "supplier_currency": vc, "booking_date": m.bookingDate,
			}); err == nil {
				mu.Lock()
				fxPairs[idx].RealizedGain = av.Views["net_gain"]
				mu.Unlock()
			}
		})
		run(func() {
			if av, err := m.engine.QueryAccount(ctx, "FXRefundTransitSell", map[string]string{
				"sell_currency": sc, "supplier_currency": vc, "booking_date": m.bookingDate,
			}); err == nil {
				mu.Lock()
				fxPairs[idx].RefundSell = av.Views["net_deficit"]
				mu.Unlock()
			}
		})
		run(func() {
			if av, err := m.engine.QueryAccount(ctx, "FXRefundTransitBuy", map[string]string{
				"supplier_currency": vc, "sell_currency": sc, "booking_date": m.bookingDate,
			}); err == nil {
				mu.Lock()
				fxPairs[idx].RefundBuy = av.Views["net_pool"]
				mu.Unlock()
			}
		})
	}

	// 7. Query exceptions & durable schedules.
	var exceptions, schedules []map[string]any
	run(func() {
		if ex, err := m.engine.ListExceptions(ctx); err == nil {
			mu.Lock()
			exceptions = ex
			mu.Unlock()
		}
	})
	run(func() {
		if sc, err := m.engine.ListSchedules(ctx); err == nil {
			mu.Lock()
			schedules = sc
			mu.Unlock()
		}
	})

	wg.Wait()

	// Aggregate slot totals onto Suppliers and matrix totals onto Agents.
	supIdx := make(map[string]int, len(supStates))
	for i, s := range supStates {
		supIdx[s.ID] = i
	}
	for _, sl := range slots {
		if i, ok := supIdx[sl.SupplierID]; ok {
			supStates[i].TotalAllotted += sl.Allotted
			supStates[i].TotalAvailable += sl.Available
			supStates[i].TotalOnHold += sl.OnHold
			supStates[i].TotalConfirmed += sl.Confirmed
		}
	}

	var matrix []MatrixCell
	agIdx := make(map[string]int, len(agentStates))
	for i, a := range agentStates {
		agIdx[a.ID] = i
	}
	for _, a := range m.agents {
		for _, s := range m.suppliers {
			cell := matrixMap[cellKey{a.ID, s.ID}]
			matrix = append(matrix, *cell)
			if i, ok := agIdx[a.ID]; ok {
				agentStates[i].RoomsConfirmed += cell.ConfirmedRooms
				agentStates[i].RoomsHeld += cell.HeldRooms
			}
		}
	}

	// Filter FX pairs to only active or settled ones (keeps UI crisp).
	var activeFX []FXPairState
	for _, fp := range fxPairs {
		if fp.TransitSell != 0 || fp.TransitBuy != 0 || fp.RefundSell != 0 || fp.RefundBuy != 0 || fp.RealizedGain != 0 {
			activeFX = append(activeFX, fp)
		}
	}
	sort.Slice(activeFX, func(i, j int) bool {
		return activeFX[i].SellCurrency+activeFX[i].SupplierCurrency < activeFX[j].SellCurrency+activeFX[j].SupplierCurrency
	})

	m.mu.RLock()
	bookings := make([]Booking, 0, len(m.order))
	for i := len(m.order) - 1; i >= 0; i-- {
		if b := m.bookings[m.order[i]]; b != nil {
			bookings = append(bookings, *b)
		}
	}
	activity := make([]ActivityEntry, len(m.activity))
	for i := range m.activity {
		activity[i] = m.activity[len(m.activity)-1-i]
	}
	lastRec := m.lastRec
	m.mu.RUnlock()

	m.simMu.Lock()
	sim := m.simStats
	m.simMu.Unlock()

	return &MarketplaceState{
		BookingDate: m.bookingDate,
		StayDates:   m.stayDates,
		Suppliers:   supStates,
		Agents:      agentStates,
		Inventory:   slots,
		Matrix:      matrix,
		FXPairs:     activeFX,
		Markets:     markets,
		Bookings:    bookings,
		Activity:    activity,
		Exceptions:  exceptions,
		Schedules:   schedules,
		LastRecon:   lastRec,
		Simulator:   sim,
		EngineURL:   m.engine.BaseURL,
		Tenant:      m.engine.Tenant,
	}, nil
}
