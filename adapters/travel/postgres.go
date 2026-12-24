package travel

import (
	"context"
	"embed"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema/*.sql
var schemaFS embed.FS

// PostgresCatalog implements Catalog backed by PostgreSQL.
type PostgresCatalog struct {
	pool *pgxpool.Pool
}

// NewPostgresCatalog connects to Postgres and applies travel domain migrations.
func NewPostgresCatalog(ctx context.Context, dsn string) (*PostgresCatalog, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("travel catalog pgxpool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("travel catalog ping: %w", err)
	}
	p := &PostgresCatalog{pool: pool}
	if err := p.migrate(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("travel catalog migrate: %w", err)
	}
	return p, nil
}

func (p *PostgresCatalog) Close() { p.pool.Close() }

func (p *PostgresCatalog) migrate(ctx context.Context) error {
	entries, err := schemaFS.ReadDir("schema")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		raw, err := schemaFS.ReadFile("schema/" + e.Name())
		if err != nil {
			return err
		}
		if _, err := p.pool.Exec(ctx, string(raw)); err != nil {
			return fmt.Errorf("exec %s: %w", e.Name(), err)
		}
	}
	return nil
}

func (p *PostgresCatalog) CreateVendor(ctx context.Context, v Vendor) error {
	_, err := p.pool.Exec(ctx, `
		INSERT INTO vendors (vendor_id, name, vendor_currency)
		VALUES ($1, $2, $3) ON CONFLICT (vendor_id) DO NOTHING`,
		v.VendorID, v.Name, v.VendorCurrency)
	return err
}

func (p *PostgresCatalog) GetVendor(ctx context.Context, vendorID string) (*Vendor, error) {
	var v Vendor
	err := p.pool.QueryRow(ctx, `
		SELECT vendor_id, name, vendor_currency, created_at FROM vendors WHERE vendor_id=$1`, vendorID,
	).Scan(&v.VendorID, &v.Name, &v.VendorCurrency, &v.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &v, nil
}

func (p *PostgresCatalog) ListVendors(ctx context.Context) ([]Vendor, error) {
	rows, err := p.pool.Query(ctx, `SELECT vendor_id, name, vendor_currency, created_at FROM vendors ORDER BY vendor_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Vendor
	for rows.Next() {
		var v Vendor
		if err := rows.Scan(&v.VendorID, &v.Name, &v.VendorCurrency, &v.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (p *PostgresCatalog) CreateContract(ctx context.Context, c Contract) error {
	var effTo any
	if c.EffectiveTo != nil {
		effTo = c.EffectiveTo.Format("2006-01-02")
	}
	_, err := p.pool.Exec(ctx, `
		INSERT INTO contracts (contract_id, vendor_id, effective_from, effective_to, status)
		VALUES ($1, $2, $3, $4, 'active')`,
		c.ContractID, c.VendorID, c.EffectiveFrom.Format("2006-01-02"), effTo)
	return err
}

func (p *PostgresCatalog) GetContract(ctx context.Context, contractID string) (*Contract, error) {
	var c Contract
	err := p.pool.QueryRow(ctx, `
		SELECT contract_id, vendor_id, effective_from, effective_to, status, superseded_by, created_at
		FROM contracts WHERE contract_id=$1`, contractID,
	).Scan(&c.ContractID, &c.VendorID, &c.EffectiveFrom, &c.EffectiveTo, &c.Status, &c.SupersededBy, &c.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &c, nil
}

func (p *PostgresCatalog) CloseContract(ctx context.Context, contractID, _ string, supersededBy *string) error {
	status := "terminated"
	if supersededBy != nil {
		status = "superseded"
	}
	_, err := p.pool.Exec(ctx, `
		UPDATE contracts SET status=$1, superseded_by=$2, effective_to=CURRENT_DATE
		WHERE contract_id=$3`, status, supersededBy, contractID)
	return err
}

func (p *PostgresCatalog) CreateRatePlan(ctx context.Context, rp RatePlan) error {
	_, err := p.pool.Exec(ctx, `
		INSERT INTO rate_plans (
			rate_plan_id, contract_id, vendor_id, hotel_code, room_type_code,
			valid_from, valid_to, stay_window_start, stay_window_end,
			vendor_cost_per_room, markup_amount, tax_rate_bps, vendor_currency
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		rp.RatePlanID, rp.ContractID, rp.VendorID, rp.HotelCode, rp.RoomTypeCode,
		rp.ValidFrom.Format("2006-01-02"), rp.ValidTo.Format("2006-01-02"),
		rp.StayWindowStart.Format("2006-01-02"), rp.StayWindowEnd.Format("2006-01-02"),
		rp.VendorCostPerRoom, rp.MarkupAmount, rp.TaxRateBps, rp.VendorCurrency)
	return err
}

func (p *PostgresCatalog) LookupRatePlan(ctx context.Context, vendorID, hotelCode, roomType, bookingDate, stayDate string) (*RatePlan, error) {
	var rp RatePlan
	err := p.pool.QueryRow(ctx, `
		SELECT rate_plan_id, contract_id, vendor_id, hotel_code, room_type_code,
		       valid_from, valid_to, stay_window_start, stay_window_end,
		       vendor_cost_per_room, markup_amount, tax_rate_bps, vendor_currency, created_at
		FROM rate_plans
		WHERE vendor_id = $1 AND hotel_code = $2 AND room_type_code = $3
		  AND valid_from <= $4::date AND valid_to >= $4::date
		  AND stay_window_start <= $5::date AND stay_window_end >= $5::date
		LIMIT 1`,
		vendorID, hotelCode, roomType, bookingDate, stayDate,
	).Scan(
		&rp.RatePlanID, &rp.ContractID, &rp.VendorID, &rp.HotelCode, &rp.RoomTypeCode,
		&rp.ValidFrom, &rp.ValidTo, &rp.StayWindowStart, &rp.StayWindowEnd,
		&rp.VendorCostPerRoom, &rp.MarkupAmount, &rp.TaxRateBps, &rp.VendorCurrency, &rp.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &rp, nil
}
