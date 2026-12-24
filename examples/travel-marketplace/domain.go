package marketplace

import "time"

// Supplier represents a hotel chain / inventory provider on the exchange.
type Supplier struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Country    string  `json:"country"`
	Currency   string  `json:"currency"` // INR, EUR, USD, GBP
	ContractID string  `json:"contract_id"`
	Hotels     []Hotel `json:"hotels"`
}

// Hotel is a property supplied by a Supplier.
type Hotel struct {
	Code       string     `json:"code"`
	Name       string     `json:"name"`
	City       string     `json:"city"`
	Stars      int        `json:"stars"`
	SupplierID string     `json:"supplier_id"`
	RoomTypes  []RoomType `json:"room_types"`
}

// RoomType defines a bookable room category and net supplier rate (minor units).
type RoomType struct {
	Code            string `json:"code"`
	Name            string `json:"name"`
	SupplierNetRate int64  `json:"supplier_net_rate"` // minor units in supplier currency
	InitialRooms    int64  `json:"initial_rooms"`
}

// Agent represents a B2B travel agency / distribution channel booking rooms.
type Agent struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Channel        string `json:"channel"`      // OTA, TMC, Wholesaler, Retail
	LegalMarket    string `json:"legal_market"` // IN, GB, DE, US
	Currency       string `json:"currency"`     // INR, GBP, EUR, USD
	TaxRateBps     int64  `json:"tax_rate_bps"`
	CommissionBps  int64  `json:"commission_bps"`
	MarkupBps      int64  `json:"markup_bps"`
	DefaultPayMode string `json:"default_pay_mode"` // wallet | card
	InitialDeposit int64  `json:"initial_deposit"`  // minor units in agent currency
}

// Booking tracks the commercial order metadata in the marketplace app.
// Authoritative room counts and money balances ALWAYS live in TigerBeetle.
type Booking struct {
	BookingRef        string    `json:"booking_ref"`
	AgentID           string    `json:"agent_id"`
	AgentName         string    `json:"agent_name"`
	SupplierID        string    `json:"supplier_id"`
	SupplierName      string    `json:"supplier_name"`
	HotelCode         string    `json:"hotel_code"`
	HotelName         string    `json:"hotel_name"`
	RoomType          string    `json:"room_type"`
	BusinessDate      string    `json:"business_date"`
	BookingDate       string    `json:"booking_date"`
	Rooms             int64     `json:"rooms"`
	LegalMarket       string    `json:"legal_market"`
	SellCurrency      string    `json:"sell_currency"`
	SupplierCurrency  string    `json:"supplier_currency"`
	IsCrossFX         bool      `json:"is_cross_fx"`
	PaymentMode       string    `json:"payment_mode"` // wallet | card
	GrossCharged      int64     `json:"gross_charged"`
	SupplierCost      int64     `json:"supplier_cost"`      // in supplier_currency
	SupplierCostSell  int64     `json:"supplier_cost_sell"` // in sell_currency
	AgentCommission   int64     `json:"agent_commission"`
	PlatformMarkup    int64     `json:"platform_markup"`
	TaxAmount         int64     `json:"tax_amount"`
	TaxRateBps        int64     `json:"tax_rate_bps"`
	Status            string    `json:"status"` // HELD | CONFIRMED | VOIDED | CANCELLED
	HoldEventID       uint64    `json:"hold_event_id"`
	ConfirmEventID    uint64    `json:"confirm_event_id,omitempty"`
	PayEventID        uint64    `json:"pay_event_id,omitempty"`
	CancelEventID     uint64    `json:"cancel_event_id,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// ActivityEntry records live marketplace operations & TigerBeetle guard rejections.
type ActivityEntry struct {
	Timestamp string `json:"timestamp"`
	Kind      string `json:"kind"` // ok | rejected | settle | fx | recon | sim
	Actor     string `json:"actor"`
	Action    string `json:"action"`
	Detail    string `json:"detail"`
	EventID   uint64 `json:"event_id,omitempty"`
}

// FXQuote holds deterministic integer FX rates (units per 1 USD, scaled x10000)
// so any agent currency can cleanly price any supplier currency with zero floats.
var usdPerUnitBps = map[string]int64{
	"USD": 10000, // 1 USD = 1.0000 USD
	"EUR": 10800, // 1 EUR = 1.0800 USD
	"GBP": 12700, // 1 GBP = 1.2700 USD
	"INR": 119,   // 1 INR = 0.0119 USD (~84 INR/USD)
}

// ConvertMinor converts an amount in minor units (all 4 currencies have 100 minor
// units per major unit) from srcCurrency to dstCurrency using pure integer math.
func ConvertMinor(amount int64, srcCurrency, dstCurrency string) int64 {
	if srcCurrency == dstCurrency || amount == 0 {
		return amount
	}
	src := usdPerUnitBps[srcCurrency]
	dst := usdPerUnitBps[dstCurrency]
	if src == 0 || dst == 0 {
		return amount
	}
	// Round to nearest integer minor unit.
	return (amount*src + dst/2) / dst
}

// PricingQuote is the integer-exact I4-balanced price breakdown for a booking.
type PricingQuote struct {
	SupplierCost     int64 `json:"supplier_cost"`
	SupplierCostSell int64 `json:"supplier_cost_sell"`
	AgentCommission  int64 `json:"agent_commission"`
	PlatformMarkup   int64 `json:"platform_markup"`
	TaxAmount        int64 `json:"tax_amount"`
	GrossCharged     int64 `json:"gross_charged"`
	IsCrossFX        bool  `json:"is_cross_fx"`
}

// ComputeQuote computes an exact integer breakdown satisfying Invariant I4:
// supplier_cost_sell + agent_commission + platform_markup + tax_amount == gross_charged.
func ComputeQuote(supplierNetRate, rooms int64, supplierCurrency string, agent Agent) PricingQuote {
	supplierCost := supplierNetRate * rooms
	supplierCostSell := ConvertMinor(supplierCost, supplierCurrency, agent.Currency)
	commission := (supplierCostSell * agent.CommissionBps) / 10000
	markup := (supplierCostSell * agent.MarkupBps) / 10000
	tax := ((markup + commission) * agent.TaxRateBps) / 10000
	gross := supplierCostSell + commission + markup + tax
	return PricingQuote{
		SupplierCost:     supplierCost,
		SupplierCostSell: supplierCostSell,
		AgentCommission:  commission,
		PlatformMarkup:   markup,
		TaxAmount:        tax,
		GrossCharged:     gross,
		IsCrossFX:        supplierCurrency != agent.Currency,
	}
}

// DefaultCatalog returns the realistic seeded global B2B travel marketplace.
func DefaultCatalog() ([]Supplier, []Agent) {
	suppliers := []Supplier{
		{
			ID: "sup-taj", Name: "Taj Hotels & Palaces", Country: "India", Currency: "INR", ContractID: "CTR-TAJ-2026",
			Hotels: []Hotel{
				{
					Code: "TAJ-GOA", Name: "Taj Exotica Resort & Spa", City: "Goa, IN", Stars: 5, SupplierID: "sup-taj",
					RoomTypes: []RoomType{
						{Code: "DELUXE", Name: "Garden Deluxe", SupplierNetRate: 1200000, InitialRooms: 12}, // ₹12,000
						{Code: "VILLA", Name: "Pool Villa", SupplierNetRate: 2400000, InitialRooms: 5},      // ₹24,000
					},
				},
				{
					Code: "TAJ-BOM", Name: "The Taj Mahal Palace", City: "Mumbai, IN", Stars: 5, SupplierID: "sup-taj",
					RoomTypes: []RoomType{
						{Code: "SEAVIEW", Name: "Arabian Sea Suite", SupplierNetRate: 1850000, InitialRooms: 8}, // ₹18,500
					},
				},
			},
		},
		{
			ID: "sup-marriott", Name: "Marriott Europe", Country: "Germany / France", Currency: "EUR", ContractID: "CTR-MAR-2026",
			Hotels: []Hotel{
				{
					Code: "MAR-BER", Name: "Berlin Marriott Hotel", City: "Berlin, DE", Stars: 5, SupplierID: "sup-marriott",
					RoomTypes: []RoomType{
						{Code: "KING", Name: "Executive King", SupplierNetRate: 18000, InitialRooms: 10}, // €180
					},
				},
				{
					Code: "MAR-PAR", Name: "Paris Champs-Élysées", City: "Paris, FR", Stars: 5, SupplierID: "sup-marriott",
					RoomTypes: []RoomType{
						{Code: "DELUXE", Name: "Boulevard Deluxe", SupplierNetRate: 26000, InitialRooms: 6}, // €260
					},
				},
			},
		},
		{
			ID: "sup-hilton", Name: "Hilton Americas", Country: "United States", Currency: "USD", ContractID: "CTR-HIL-2026",
			Hotels: []Hotel{
				{
					Code: "HIL-NYC", Name: "Hilton Midtown Manhattan", City: "New York, US", Stars: 4, SupplierID: "sup-hilton",
					RoomTypes: []RoomType{
						{Code: "QUEEN", Name: "Skyline Queen", SupplierNetRate: 22000, InitialRooms: 10}, // $220
					},
				},
			},
		},
		{
			ID: "sup-accor", Name: "Accor UK Luxury", Country: "United Kingdom", Currency: "GBP", ContractID: "CTR-ACC-2026",
			Hotels: []Hotel{
				{
					Code: "ACC-LON", Name: "Sofitel London St James", City: "London, GB", Stars: 5, SupplierID: "sup-accor",
					RoomTypes: []RoomType{
						{Code: "LUXURY", Name: "Classic Mayfair", SupplierNetRate: 24000, InitialRooms: 8}, // £240
					},
				},
			},
		},
	}

	agents := []Agent{
		{
			ID: "agt-mmt", Name: "MakeMyTrip B2B", Channel: "OTA Wholesaler",
			LegalMarket: "IN", Currency: "INR", TaxRateBps: 1800,
			CommissionBps: 1000, MarkupBps: 600, DefaultPayMode: "wallet",
			InitialDeposit: 25000000, // ₹2,50,000.00
		},
		{
			ID: "agt-thomascook", Name: "Thomas Cook UK", Channel: "Tour Operator",
			LegalMarket: "GB", Currency: "GBP", TaxRateBps: 2000,
			CommissionBps: 1200, MarkupBps: 500, DefaultPayMode: "wallet",
			InitialDeposit: 500000, // £5,000.00
		},
		{
			ID: "agt-der", Name: "DER Touristik DE", Channel: "Corporate TMC",
			LegalMarket: "DE", Currency: "EUR", TaxRateBps: 1900,
			CommissionBps: 800, MarkupBps: 500, DefaultPayMode: "wallet",
			InitialDeposit: 600000, // €6,000.00
		},
		{
			ID: "agt-expedia", Name: "Expedia TAAP US", Channel: "Global Agency",
			LegalMarket: "US", Currency: "USD", TaxRateBps: 0,
			CommissionBps: 1000, MarkupBps: 700, DefaultPayMode: "card",
			InitialDeposit: 400000, // $4,000.00 (for optional wallet bookings)
		},
	}

	return suppliers, agents
}
