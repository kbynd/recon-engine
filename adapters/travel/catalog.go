// Package travel implements the Travel Marketplace domain adapter that lives
// strictly outside the Core Ledger Engine. It manages domain master data
// (vendors, contracts, rate plans), enriches bookings with pricing and FX
// splits, and submits standard EventEnvelopes to recon-engine over HTTP.
package travel

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Vendor is a hotel/travel supplier contracted in VendorCurrency.
type Vendor struct {
	VendorID       string    `json:"vendor_id"`
	Name           string    `json:"name"`
	VendorCurrency string    `json:"vendor_currency"`
	CreatedAt      time.Time `json:"created_at"`
}

// Contract is the commercial agreement between a vendor and the marketplace.
type Contract struct {
	ContractID    string     `json:"contract_id"`
	VendorID      string     `json:"vendor_id"`
	EffectiveFrom time.Time  `json:"effective_from"`
	EffectiveTo   *time.Time `json:"effective_to,omitempty"`
	Status        string     `json:"status"` // active | superseded | terminated
	SupersededBy  *string    `json:"superseded_by,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}

// RatePlan defines contracted pricing in VendorCurrency for a booking and stay window.
type RatePlan struct {
	RatePlanID        string    `json:"rate_plan_id"`
	ContractID        string    `json:"contract_id"`
	VendorID          string    `json:"vendor_id"`
	HotelCode         string    `json:"hotel_code"`
	RoomTypeCode      string    `json:"room_type_code"`
	ValidFrom         time.Time `json:"valid_from"`
	ValidTo           time.Time `json:"valid_to"`
	StayWindowStart   time.Time `json:"stay_window_start"`
	StayWindowEnd     time.Time `json:"stay_window_end"`
	VendorCostPerRoom int64     `json:"vendor_cost_per_room"`
	MarkupAmount      int64     `json:"markup_amount"`
	TaxRateBps        int       `json:"tax_rate_bps"`
	VendorCurrency    string    `json:"vendor_currency"`
	CreatedAt         time.Time `json:"created_at"`
}

// Catalog persists travel domain master data (PostgresCatalog or MemoryCatalog).
type Catalog interface {
	CreateVendor(ctx context.Context, v Vendor) error
	GetVendor(ctx context.Context, vendorID string) (*Vendor, error)
	ListVendors(ctx context.Context) ([]Vendor, error)

	CreateContract(ctx context.Context, c Contract) error
	GetContract(ctx context.Context, contractID string) (*Contract, error)
	CloseContract(ctx context.Context, contractID, reason string, supersededBy *string) error

	CreateRatePlan(ctx context.Context, rp RatePlan) error
	LookupRatePlan(ctx context.Context, vendorID, hotelCode, roomType, bookingDate, stayDate string) (*RatePlan, error)
}

// MemoryCatalog is an in-memory Catalog for local dev and unit tests.
type MemoryCatalog struct {
	mu        sync.RWMutex
	vendors   map[string]Vendor
	contracts map[string]Contract
	ratePlans []RatePlan
}

// NewMemoryCatalog returns an empty in-memory travel Catalog.
func NewMemoryCatalog() *MemoryCatalog {
	return &MemoryCatalog{
		vendors:   make(map[string]Vendor),
		contracts: make(map[string]Contract),
	}
}

func (m *MemoryCatalog) CreateVendor(_ context.Context, v Vendor) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.vendors[v.VendorID]; !exists {
		v.CreatedAt = time.Now().UTC()
		m.vendors[v.VendorID] = v
	}
	return nil
}

func (m *MemoryCatalog) GetVendor(_ context.Context, vendorID string) (*Vendor, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.vendors[vendorID]
	if !ok {
		return nil, nil
	}
	return &v, nil
}

func (m *MemoryCatalog) ListVendors(_ context.Context) ([]Vendor, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Vendor, 0, len(m.vendors))
	for _, v := range m.vendors {
		out = append(out, v)
	}
	return out, nil
}

func (m *MemoryCatalog) CreateContract(_ context.Context, c Contract) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.vendors[c.VendorID]; !ok {
		return fmt.Errorf("unknown vendor %q", c.VendorID)
	}
	c.Status = "active"
	c.CreatedAt = time.Now().UTC()
	m.contracts[c.ContractID] = c
	return nil
}

func (m *MemoryCatalog) GetContract(_ context.Context, contractID string) (*Contract, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.contracts[contractID]
	if !ok {
		return nil, nil
	}
	return &c, nil
}

func (m *MemoryCatalog) CloseContract(_ context.Context, contractID, reason string, supersededBy *string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.contracts[contractID]
	if !ok {
		return fmt.Errorf("contract %q not found", contractID)
	}
	c.Status = "terminated"
	if supersededBy != nil {
		c.Status = "superseded"
		c.SupersededBy = supersededBy
	}
	now := time.Now().UTC()
	c.EffectiveTo = &now
	m.contracts[contractID] = c
	return nil
}

func (m *MemoryCatalog) CreateRatePlan(_ context.Context, rp RatePlan) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rp.CreatedAt = time.Now().UTC()
	m.ratePlans = append(m.ratePlans, rp)
	return nil
}

func (m *MemoryCatalog) LookupRatePlan(_ context.Context, vendorID, hotelCode, roomType, bookingDate, stayDate string) (*RatePlan, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	bd, err := time.Parse("2006-01-02", bookingDate)
	if err != nil {
		return nil, err
	}
	sd, err := time.Parse("2006-01-02", stayDate)
	if err != nil {
		return nil, err
	}
	for _, rp := range m.ratePlans {
		if rp.VendorID == vendorID && rp.HotelCode == hotelCode && rp.RoomTypeCode == roomType &&
			!bd.Before(rp.ValidFrom) && !bd.After(rp.ValidTo) &&
			!sd.Before(rp.StayWindowStart) && !sd.After(rp.StayWindowEnd) {
			cp := rp
			return &cp, nil
		}
	}
	return nil, nil
}
