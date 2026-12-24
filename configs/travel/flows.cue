package travel

flows: {
	// T1 — Contractual allotment load + operational pool load (2-leg linked)
	AllotmentLoaded: {
		opcode:      10
		description: "Vendor grants room allotment under a contract"
		fields: {
			vendor_id:     { type: "string", required: true }
			hotel_code:    { type: "string", required: true }
			room_type:     { type: "string", required: true }
			business_date: { type: "date",   required: true }
			rooms:         { type: "uint",   required: true, min: 1 }
			contract_id:   { type: "string", required: true }
		}
		linked: true
		transfers: [
			{
				leg:    "allotment_load"
				code:   10
				debit:  "InventorySource"
				credit: "VendorAllotment"
				amount: "rooms"
			},
			{
				leg:    "allotment_load_avail"
				code:   12
				debit:  "InventoryPool"
				credit: "VendorInventory"
				amount: "rooms"
			},
		]
	}

	// T2 — Contractual allotment revocation + pool reduction (2-leg linked)
	AllotmentRevoked: {
		opcode:      11
		description: "Vendor amends contract to reduce allotment (cannot revoke booked/held rooms)"
		fields: {
			vendor_id:           { type: "string", required: true }
			hotel_code:          { type: "string", required: true }
			room_type:           { type: "string", required: true }
			business_date:       { type: "date",   required: true }
			rooms:               { type: "uint",   required: true, min: 1 }
			amendment_id:        { type: "string", required: true }
			correlated_event_id: { type: "uint",   required: true, min: 1 }
		}
		correlated_event_id: "correlated_event_id"
		linked:              true
		transfers: [
			{
				leg:    "allotment_revoke"
				code:   11
				debit:  "VendorAllotment"
				credit: "InventorySource"
				amount: "rooms"
			},
			{
				leg:    "allotment_revoke_avail"
				code:   13
				debit:  "VendorInventory"
				credit: "InventoryPool"
				amount: "rooms"
			},
		]
	}

	// T3 — Pending inventory hold + mandatory 15-minute auto-void schedule (I5)
	InventoryHeld: {
		opcode:      20
		description: "Reserves rooms pending payment capture; schedules automatic void after 15m"
		fields: {
			booking_ref:   { type: "string", required: true }
			vendor_id:     { type: "string", required: true }
			hotel_code:    { type: "string", required: true }
			room_type:     { type: "string", required: true }
			business_date: { type: "date",   required: true }
			room_count:    { type: "uint",   required: true, min: 1 }
		}
		transfers: [
			{
				leg:    "inventory_hold"
				code:   20
				mode:   "pending"
				debit:  "VendorInventory"
				credit: "InventoryTransit"
				amount: "room_count"
			},
		]
		on_commit: {
			schedule: {
				after: "15m"
				emit:  "InventoryVoided"
				payload: {
					rows: "[{'correlated_event_id': event.id}]"
				}
			}
		}
	}

	// T4 — Post one or more pending holds (fan-out)
	InventoryConfirmed: {
		opcode:      21
		description: "Posts pending inventory holds after payment capture (supports partial room post)"
		fields: {
			rows: {
				type:     "rows"
				required: true
				row_fields: {
					correlated_event_id: { type: "uint", required: true, min: 1 }
					room_count:          { type: "uint", required: false }
				}
			}
		}
		for_each:            "rows"
		correlated_event_id: "row.correlated_event_id"
		transfers: [
			{
				leg:              "inventory_confirm"
				code:             20 // must match pending transfer code
				mode:             "post_pending"
				ledger:           "inventory"
				pending_leg:      "inventory_hold"
				pending_event_id: "row.correlated_event_id"
				amount:           "row.room_count"
			},
		]
	}

	// T5 — Void one or more pending holds (fan-out)
	InventoryVoided: {
		opcode:      22
		description: "Voids pending inventory holds on expiry or guest abandonment"
		fields: {
			rows: {
				type:     "rows"
				required: true
				row_fields: {
					correlated_event_id: { type: "uint", required: true, min: 1 }
				}
			}
		}
		for_each:            "rows"
		correlated_event_id: "row.correlated_event_id"
		transfers: [
			{
				leg:              "inventory_void"
				code:             20 // must match pending transfer code
				mode:             "void_pending"
				ledger:           "inventory"
				pending_leg:      "inventory_hold"
				pending_event_id: "row.correlated_event_id"
			},
		]
	}

	// T3-M — Atomic Multi-Night Pending Hold (all nights hold or all roll back)
	MultiNightHeld: {
		opcode:      23
		description: "Atomically holds all nights of a multi-night stay; fails cleanly if any night is sold out"
		fields: {
			booking_ref: { type: "string", required: true }
			vendor_id:   { type: "string", required: true }
			hotel_code:  { type: "string", required: true }
			room_type:   { type: "string", required: true }
			nights: {
				type:     "rows"
				required: true
				row_fields: {
					night_index:   { type: "uint", required: true, min: 1 }
					business_date: { type: "date", required: true }
					room_count:    { type: "uint", required: true, min: 1 }
				}
			}
		}
		for_each: "nights"
		row_bindings: [
			{ name: "business_date", expr: "string(row.business_date)" },
		]
		correlated_event_id: "row.night_index"
		linked_all:          true
		transfers: [
			{
				leg:    "multi_night_hold"
				code:   23
				mode:   "pending"
				debit:  "VendorInventory"
				credit: "InventoryTransit"
				amount: "row.room_count"
			},
		]
	}

	// T4-M — Atomically confirms all nights of a MultiNightHeld event
	MultiNightConfirmed: {
		opcode:      24
		description: "Atomically posts all pending night holds for a multi-night stay"
		fields: {
			hold_event_id: { type: "uint", required: true, min: 1 }
			nights: {
				type:     "rows"
				required: true
				row_fields: {
					night_index: { type: "uint", required: true, min: 1 }
					room_count:  { type: "uint", required: false }
				}
			}
		}
		for_each:   "nights"
		linked_all: true
		transfers: [
			{
				leg:                   "multi_night_confirm"
				code:                  23 // must match multi_night_hold code
				mode:                  "post_pending"
				ledger:                "inventory"
				pending_leg:           "multi_night_hold"
				pending_event_id:      "hold_event_id"
				pending_correlated_id: "row.night_index"
				amount:                "row.room_count"
			},
		]
	}

	// T5-M — Atomically voids all nights of a MultiNightHeld event
	MultiNightVoided: {
		opcode:      25
		description: "Atomically voids all pending night holds for a multi-night stay"
		fields: {
			hold_event_id: { type: "uint", required: true, min: 1 }
			nights: {
				type:     "rows"
				required: true
				row_fields: {
					night_index: { type: "uint", required: true, min: 1 }
				}
			}
		}
		for_each:   "nights"
		linked_all: true
		transfers: [
			{
				leg:                   "multi_night_void"
				code:                  23 // must match multi_night_hold code
				mode:                  "void_pending"
				ledger:                "inventory"
				pending_leg:           "multi_night_hold"
				pending_event_id:      "hold_event_id"
				pending_correlated_id: "row.night_index"
			},
		]
	}

	// T6 — Confirmed booking cancellation
	InventoryCancel: {
		opcode:      30
		description: "Returns confirmed rooms to VendorInventory operational pool"
		fields: {
			booking_ref:         { type: "string", required: true }
			vendor_id:           { type: "string", required: true }
			hotel_code:          { type: "string", required: true }
			room_type:           { type: "string", required: true }
			business_date:       { type: "date",   required: true }
			room_count:          { type: "uint",   required: true, min: 1 }
			correlated_event_id: { type: "uint",   required: true, min: 1 }
		}
		correlated_event_id: "correlated_event_id"
		transfers: [
			{
				leg:    "inventory_cancel"
				code:   30
				debit:  "InventoryTransit"
				credit: "VendorInventory"
				amount: "room_count"
			},
		]
	}

	// T7 — Forward additive inventory correction from reconciliation exception (I6)
	InventoryCorrection: {
		opcode:      40
		description: "Additive forward correction resolving a reconciliation exception"
		fields: {
			correction_type: { type: "string", required: true, enum: ["over_counted_bookings", "under_counted_allotment"] }
			vendor_id:       { type: "string", required: true }
			hotel_code:      { type: "string", required: true }
			room_type:       { type: "string", required: true }
			business_date:   { type: "date",   required: true }
			delta:           { type: "uint",   required: true, min: 1 }
			session_id:      { type: "uint",   required: true, min: 1 }
		}
		correlated_event_id: "session_id"
		linked:              true
		transfers: [
			{
				leg:    "inventory_correction_booking"
				code:   40
				when:   "correction_type == 'over_counted_bookings'"
				debit:  "InventoryTransit"
				credit: "VendorInventory"
				amount: "delta"
			},
			{
				leg:    "inventory_correction_allotment"
				code:   41
				when:   "correction_type == 'under_counted_allotment'"
				debit:  "InventorySource"
				credit: "VendorAllotment"
				amount: "delta"
			},
			{
				leg:    "inventory_correction_pool"
				code:   42
				when:   "correction_type == 'under_counted_allotment'"
				debit:  "InventoryPool"
				credit: "VendorInventory"
				amount: "delta"
			},
		]
	}

	// T8 — Booking financial capture (same-currency 4-leg OR cross-currency 5-leg atomic chain)
	BookingPaid: {
		opcode:      110
		description: "Records gross collection in legal_market currency; routes same-currency or cross-currency FX atomically"
		fields: {
			booking_ref:         { type: "string", required: true }
			legal_market:        { type: "string", required: true, in_table: "markets" }
			vendor_id:           { type: "string", required: true }
			vendor_currency:     { type: "string", required: false, enum: ["INR", "USD", "EUR", "GBP"] }
			correlated_event_id: { type: "uint",   required: true, min: 1 }
			gross_collected:     { type: "uint",   required: true, min: 1 }
			vendor_cost:         { type: "uint",   required: true }
			vendor_cost_sell:    { type: "uint",   required: false }
			markup_amount:       { type: "uint",   required: true }
			tax_amount:          { type: "uint",   required: true }
			booking_date:        { type: "date",   required: false }
			tax_rate_bps:        { type: "uint",   required: false }
		}
		bindings: [
			{ name: "sell_currency",    expr: "lookup('markets', legal_market, 'currency')" },
			{ name: "vendor_currency",  expr: "coalesce(vendor_currency, sell_currency)" },
			{ name: "is_cross_fx",      expr: "sell_currency != vendor_currency" },
			{ name: "vendor_cost_sell", expr: "coalesce_int(vendor_cost_sell, is_cross_fx ? 0 : vendor_cost)" },
			{ name: "booking_date",     expr: "coalesce(booking_date, event.date)" },
			{ name: "tax_tier",         expr: "string(coalesce_int(tax_rate_bps, int(lookup('markets', legal_market, 'tax_tier'))))" },
		]
		pre_checks: [
			{
				name:    "P3_amounts_balance"
				expr:    "vendor_cost_sell + markup_amount + tax_amount == gross_collected"
				message: "vendor_cost_sell + markup_amount + tax_amount must equal gross_collected in sell currency"
			},
			{
				name:    "FX_cross_currency_requires_both_costs"
				expr:    "!is_cross_fx || (vendor_cost_sell > 0 && vendor_cost > 0)"
				message: "cross-currency bookings must provide positive vendor_cost_sell and vendor_cost"
			},
			{
				name:    "FX_same_currency_costs_match"
				expr:    "is_cross_fx || vendor_cost_sell == vendor_cost"
				message: "same-currency bookings must have vendor_cost_sell == vendor_cost"
			},
		]
		correlated_event_id: "correlated_event_id"
		linked:              true
		transfers: [
			{
				leg:    "payment_collect"
				code:   110
				debit:  "CustomerCollected"
				credit: "PaymentGatewayMirror"
				amount: "gross_collected"
			},
			{
				leg:    "vendor_cost"
				code:   120
				when:   "!is_cross_fx"
				debit:  "PaymentGatewayMirror"
				credit: "VendorPayable"
				amount: "vendor_cost"
			},
			{
				leg:    "vendor_cost_fx_sell"
				code:   121
				when:   "is_cross_fx"
				debit:  "PaymentGatewayMirror"
				credit: "FXTransitSell"
				amount: "vendor_cost_sell"
			},
			{
				leg:    "vendor_cost_fx_buy"
				code:   122
				when:   "is_cross_fx"
				debit:  "FXTransitBuy"
				credit: "VendorPayable"
				amount: "vendor_cost"
			},
			{
				leg:    "platform_markup"
				code:   130
				debit:  "PaymentGatewayMirror"
				credit: "PlatformRevenue"
				amount: "markup_amount + tax_amount"
			},
			{
				leg:    "tax_capture"
				code:   140
				debit:  "PlatformRevenue"
				credit: "TaxPayable"
				amount: "tax_amount"
			},
		]
		post_checks: [
			{
				name:    "gateway_clears_to_zero"
				expr:    "sum_view(accounts, 'PaymentGatewayMirror', 'net_balance') == 0"
				message: "PaymentGatewayMirror must net to 0 after BookingPaid"
			},
		]
	}

	// T9 — Booking financial cancellation: supports partial penalties, goodwill
	// subsidies (PlatformSubsidy), post-payout vendor clawbacks (VendorReceivable),
	// and pre- or post-FX-settlement cross-currency refunds!
	BookingCancelled: {
		opcode:      120
		description: "Reverses financial legs on cancellation (partial/full, goodwill subsidy, vendor clawback, pre/post FX)"
		fields: {
			booking_ref:          { type: "string", required: true }
			legal_market:         { type: "string", required: true, in_table: "markets" }
			vendor_id:            { type: "string", required: true }
			vendor_currency:      { type: "string", required: false, enum: ["INR", "USD", "EUR", "GBP"] }
			correlated_event_id:  { type: "uint",   required: true, min: 1 }
			refund_amount:        { type: "uint",   required: true, min: 1 }
			vendor_refund_amount: { type: "uint",   required: true } // vendor_currency
			vendor_refund_sell:   { type: "uint",   required: false } // sell_currency
			subsidy_amount:       { type: "uint",   required: false } // platform goodwill absorption in sell_currency
			markup_refund_amount: { type: "uint",   required: true }
			tax_refund_amount:    { type: "uint",   required: true }
			clawback_vendor:      { type: "bool",   required: false } // true if vendor was already settled -> debit VendorReceivable
			post_fx_settlement:   { type: "bool",   required: false } // true if original FXTransit was already settled -> use FXRefundTransit
			booking_date:         { type: "date",   required: false }
			fx_date:              { type: "date",   required: false }
			tax_rate_bps:         { type: "uint",   required: false }
		}
		bindings: [
			{ name: "sell_currency",      expr: "lookup('markets', legal_market, 'currency')" },
			{ name: "vendor_currency",    expr: "coalesce(vendor_currency, sell_currency)" },
			{ name: "is_cross_fx",        expr: "sell_currency != vendor_currency" },
			{ name: "vendor_refund_sell", expr: "coalesce_int(vendor_refund_sell, is_cross_fx ? 0 : vendor_refund_amount)" },
			{ name: "booking_date",       expr: "coalesce(booking_date, event.date)" },
			{ name: "fx_date",            expr: "coalesce(fx_date, booking_date)" },
			{ name: "tax_tier",           expr: "string(coalesce_int(tax_rate_bps, int(lookup('markets', legal_market, 'tax_tier'))))" },
		]
		pre_checks: [
			{
				name:    "P3_reverse_amounts_balance"
				expr:    "vendor_refund_sell + subsidy_amount + markup_refund_amount + tax_refund_amount == refund_amount"
				message: "vendor_refund_sell + subsidy_amount + markup_refund_amount + tax_refund_amount must equal refund_amount"
			},
			{
				name:    "FX_same_currency_refunds_match"
				expr:    "is_cross_fx || vendor_refund_sell == vendor_refund_amount"
				message: "same-currency cancellations must have vendor_refund_sell == vendor_refund_amount"
			},
		]
		correlated_event_id: "correlated_event_id"
		linked:              true
		transfers: [
			// Same-currency, vendor not yet settled: VendorPayable -> Gateway
			{
				leg:    "vendor_cost_reverse"
				code:   160
				when:   "!is_cross_fx && !clawback_vendor && vendor_refund_amount > 0"
				debit:  "VendorPayable"
				credit: "PaymentGatewayMirror"
				amount: "vendor_refund_amount"
			},
			// Same-currency, vendor already settled: VendorReceivable (clawback) -> Gateway
			{
				leg:    "vendor_clawback_same_ccy"
				code:   163
				when:   "!is_cross_fx && clawback_vendor && vendor_refund_amount > 0"
				debit:  "VendorReceivable"
				credit: "PaymentGatewayMirror"
				amount: "vendor_refund_amount"
			},
			// Cross-currency, pre-FX-settlement, vendor not settled: VendorPayable -> FXTransitBuy
			{
				leg:    "vendor_cost_fx_buy_reverse"
				code:   161
				when:   "is_cross_fx && !post_fx_settlement && !clawback_vendor && vendor_refund_amount > 0"
				debit:  "VendorPayable"
				credit: "FXTransitBuy"
				amount: "vendor_refund_amount"
			},
			// Cross-currency, pre-FX-settlement, vendor already settled: VendorReceivable -> FXTransitBuy
			{
				leg:    "vendor_clawback_fx_buy"
				code:   164
				when:   "is_cross_fx && !post_fx_settlement && clawback_vendor && vendor_refund_amount > 0"
				debit:  "VendorReceivable"
				credit: "FXTransitBuy"
				amount: "vendor_refund_amount"
			},
			// Cross-currency, pre-FX-settlement sell side: FXTransitSell -> Gateway
			{
				leg:    "vendor_cost_fx_sell_reverse"
				code:   162
				when:   "is_cross_fx && !post_fx_settlement && vendor_refund_sell > 0"
				debit:  "FXTransitSell"
				credit: "PaymentGatewayMirror"
				amount: "vendor_refund_sell"
			},
			// Cross-currency, post-FX-settlement, vendor not settled: VendorPayable -> FXRefundTransitBuy
			{
				leg:    "vendor_cost_post_fx_buy_reverse"
				code:   165
				when:   "is_cross_fx && post_fx_settlement && !clawback_vendor && vendor_refund_amount > 0"
				debit:  "VendorPayable"
				credit: "FXRefundTransitBuy"
				amount: "vendor_refund_amount"
			},
			// Cross-currency, post-FX-settlement, vendor already settled: VendorReceivable -> FXRefundTransitBuy
			{
				leg:    "vendor_clawback_post_fx_buy"
				code:   166
				when:   "is_cross_fx && post_fx_settlement && clawback_vendor && vendor_refund_amount > 0"
				debit:  "VendorReceivable"
				credit: "FXRefundTransitBuy"
				amount: "vendor_refund_amount"
			},
			// Cross-currency, post-FX-settlement sell side: FXRefundTransitSell -> Gateway
			{
				leg:    "vendor_cost_post_fx_sell_reverse"
				code:   167
				when:   "is_cross_fx && post_fx_settlement && vendor_refund_sell > 0"
				debit:  "FXRefundTransitSell"
				credit: "PaymentGatewayMirror"
				amount: "vendor_refund_sell"
			},
			// Platform goodwill subsidy (non-refundable rate absorbed by platform)
			{
				leg:    "platform_subsidy_absorb"
				code:   168
				when:   "subsidy_amount > 0"
				debit:  "PlatformSubsidy"
				credit: "PaymentGatewayMirror"
				amount: "subsidy_amount"
			},
			{
				leg:    "tax_reverse"
				code:   180
				when:   "tax_refund_amount > 0"
				debit:  "TaxPayable"
				credit: "PlatformRevenue"
				amount: "tax_refund_amount"
			},
			{
				leg:    "markup_reverse"
				code:   170
				when:   "markup_refund_amount + tax_refund_amount > 0"
				debit:  "PlatformRevenue"
				credit: "PaymentGatewayMirror"
				amount: "markup_refund_amount + tax_refund_amount"
			},
			{
				leg:    "refund_guest"
				code:   150
				debit:  "PaymentGatewayMirror"
				credit: "CustomerCollected"
				amount: "refund_amount"
			},
		]
		post_checks: [
			{
				name:    "gateway_clears_to_zero"
				expr:    "sum_view(accounts, 'PaymentGatewayMirror', 'net_balance') == 0"
				message: "PaymentGatewayMirror must net to 0 after BookingCancelled"
			},
		]
	}

	// Chargeback / Dispute Lifecycle (Pending -> Won/Void OR Lost/Post + Fee)
	DisputeOpened: {
		opcode:      130
		description: "Opens a pending card chargeback dispute against a booking without booking final loss yet"
		fields: {
			booking_ref:     { type: "string", required: true }
			legal_market:    { type: "string", required: true, in_table: "markets" }
			disputed_amount: { type: "uint",   required: true, min: 1 }
			booking_date:    { type: "date",   required: false }
		}
		bindings: [
			{ name: "sell_currency", expr: "lookup('markets', legal_market, 'currency')" },
			{ name: "booking_date",  expr: "coalesce(booking_date, event.date)" },
		]
		transfers: [
			{
				leg:    "dispute_open"
				code:   130
				mode:   "pending"
				debit:  "ChargebackLoss"
				credit: "DisputeReserve"
				amount: "disputed_amount"
			},
		]
	}

	DisputeWon: {
		opcode:      131
		description: "Merchant wins chargeback dispute; voids pending DisputeReserve with zero P&L loss"
		fields: {
			legal_market:     { type: "string", required: true, in_table: "markets" }
			dispute_event_id: { type: "uint",   required: true, min: 1 }
		}
		bindings: [
			{ name: "sell_currency", expr: "lookup('markets', legal_market, 'currency')" },
		]
		correlated_event_id: "dispute_event_id"
		transfers: [
			{
				leg:              "dispute_won_void"
				code:             130 // matches dispute_open
				mode:             "void_pending"
				ledger_from:      "sell_currency"
				pending_leg:      "dispute_open"
				pending_event_id: "dispute_event_id"
			},
		]
	}

	DisputeLost: {
		opcode:      132
		description: "Merchant loses chargeback; posts ChargebackLoss, credits CustomerCollected, and records PSP dispute fee"
		fields: {
			booking_ref:      { type: "string", required: true }
			legal_market:     { type: "string", required: true, in_table: "markets" }
			dispute_event_id: { type: "uint",   required: true, min: 1 }
			disputed_amount:  { type: "uint",   required: true, min: 1 }
			fee_amount:       { type: "uint",   required: false }
			booking_date:     { type: "date",   required: false }
		}
		bindings: [
			{ name: "sell_currency", expr: "lookup('markets', legal_market, 'currency')" },
			{ name: "booking_date",  expr: "coalesce(booking_date, event.date)" },
		]
		correlated_event_id: "dispute_event_id"
		linked_all:          true
		transfers: [
			{
				leg:              "dispute_lost_post"
				code:             130 // matches dispute_open
				mode:             "post_pending"
				ledger_from:      "sell_currency"
				pending_leg:      "dispute_open"
				pending_event_id: "dispute_event_id"
				amount:           "disputed_amount"
			},
			{
				leg:    "dispute_lost_credit_guest"
				code:   131
				debit:  "DisputeReserve"
				credit: "CustomerCollected"
				amount: "disputed_amount"
			},
			{
				leg:    "dispute_lost_fee"
				code:   132
				when:   "fee_amount > 0"
				debit:  "ChargebackLoss"
				credit: "ChargebackFeeMirror"
				amount: "fee_amount"
			},
		]
		post_checks: [
			{
				name:    "dispute_reserve_zero"
				expr:    "sum_view(accounts, 'DisputeReserve', 'net_balance') == 0"
				message: "DisputeReserve must net to 0 after DisputeLost"
			},
		]
	}

	// T10 — Vendor settlement wire run in vendor_currency (fan-in, 2-leg linked per row, I7 post-check)
	SettlementRun: {
		opcode:      200
		description: "Settles daily VendorPayable balances in vendor's contracted currency through SettlementClearing"
		fields: {
			vendor_id:       { type: "string", required: true }
			contract_id:     { type: "string", required: false }
			period_ref:      { type: "string", required: true }
			vendor_currency: { type: "string", required: true, enum: ["INR", "USD", "EUR", "GBP"] }
			rows: {
				type:     "rows"
				required: true
				row_fields: {
					correlated_event_id: { type: "uint", required: true, min: 1 }
					amount:              { type: "uint", required: true, min: 1 }
					booking_date:        { type: "date", required: true }
				}
			}
		}
		bindings: [
			{ name: "clearing_key", expr: "coalesce(contract_id, vendor_id)" },
		]
		for_each: "rows"
		row_bindings: [
			{ name: "booking_date", expr: "string(row.booking_date)" },
		]
		correlated_event_id: "row.correlated_event_id"
		linked:              true
		transfers: [
			{
				leg:    "settlement_wire_pay"
				code:   200
				debit:  "VendorPayable"
				credit: "SettlementClearing"
				amount: "row.amount"
			},
			{
				leg:    "settlement_wire_out"
				code:   201
				debit:  "SettlementClearing"
				credit: "BankMirror"
				amount: "row.amount"
			},
		]
		post_checks: [
			{
				name:    "I7_settlement_clearing_zero"
				expr:    "sum_view(accounts, 'SettlementClearing', 'net_balance') == 0"
				message: "SettlementClearing must net to 0 after SettlementRun (Invariant I7)"
			},
		]
	}

	// Netting a prior VendorReceivable clawback against a new VendorPayable before wire payout
	VendorClawbackOffset: {
		opcode:      205
		description: "Offsets an outstanding VendorReceivable clawback against a VendorPayable balance prior to settlement"
		fields: {
			vendor_id:       { type: "string", required: true }
			booking_date:    { type: "date",   required: true }
			vendor_currency: { type: "string", required: true, enum: ["INR", "USD", "EUR", "GBP"] }
			amount:          { type: "uint",   required: true, min: 1 }
		}
		transfers: [
			{
				leg:    "vendor_clawback_offset"
				code:   205
				debit:  "VendorPayable"
				credit: "VendorReceivable"
				amount: "amount"
			},
		]
	}

	// ContractClosed — Rolls up daily VendorPayable balances into ContractSettlementBalance
	ContractClosed: {
		opcode:      210
		description: "Rolls up outstanding daily VendorPayable balances when a contract is closed or superseded"
		fields: {
			vendor_id:       { type: "string", required: true }
			contract_id:     { type: "string", required: true }
			vendor_currency: { type: "string", required: true, enum: ["INR", "USD", "EUR", "GBP"] }
			reason:          { type: "string", required: true, enum: ["offboarded", "superseded"] }
			rows: {
				type:     "rows"
				required: true
				row_fields: {
					booking_date: { type: "date", required: true }
					amount:       { type: "uint", required: true, min: 1 }
				}
			}
		}
		for_each: "rows"
		row_bindings: [
			{ name: "booking_date", expr: "string(row.booking_date)" },
		]
		transfers: [
			{
				leg:             "contract_rollup"
				leg_suffix_expr: "string(row.booking_date)"
				code:            210
				debit:           "VendorPayable"
				credit:          "ContractSettlementBalance"
				amount:          "row.amount"
			},
		]
	}

	// ContractBalanceSettled — Wires out ContractSettlementBalance through SettlementClearing to BankMirror
	ContractBalanceSettled: {
		opcode:      211
		description: "Final payout clearing ContractSettlementBalance to 0 after ContractClosed rollup"
		fields: {
			vendor_id:       { type: "string", required: true }
			contract_id:     { type: "string", required: true }
			period_ref:      { type: "string", required: true }
			vendor_currency: { type: "string", required: true, enum: ["INR", "USD", "EUR", "GBP"] }
			amount:          { type: "uint",   required: true, min: 1 }
		}
		bindings: [
			{ name: "clearing_key", expr: "contract_id" },
		]
		linked: true
		transfers: [
			{
				leg:    "contract_settle_pay"
				code:   211
				debit:  "ContractSettlementBalance"
				credit: "SettlementClearing"
				amount: "amount"
			},
			{
				leg:    "contract_settle_out"
				code:   212
				debit:  "SettlementClearing"
				credit: "BankMirror"
				amount: "amount"
			},
		]
		post_checks: [
			{
				name:    "I7_contract_clearing_zero"
				expr:    "sum_view(accounts, 'SettlementClearing', 'net_balance') == 0"
				message: "SettlementClearing must net to 0 after ContractBalanceSettled"
			},
			{
				name:    "contract_balance_zero"
				expr:    "sum_view(accounts, 'ContractSettlementBalance', 'net_balance') == 0"
				message: "ContractSettlementBalance must net to 0 after ContractBalanceSettled"
			},
		]
	}

	// T11 — Treasury FX conversion settling FXTransitSell (sell_currency) and FXTransitBuy (vendor_currency)
	FXSettled: {
		opcode:      220
		description: "Treasury executes spot FX conversion, zeroing FXTransitSell & FXTransitBuy and booking FXGainLoss"
		fields: {
			sell_currency:      { type: "string", required: true, enum: ["INR", "USD", "EUR", "GBP"] }
			vendor_currency:    { type: "string", required: true, enum: ["INR", "USD", "EUR", "GBP"] }
			booking_date:       { type: "date",   required: true }
			booked_sell_amount: { type: "uint",   required: true, min: 1 }
			actual_sell_amount: { type: "uint",   required: true, min: 1 }
			buy_amount:         { type: "uint",   required: true, min: 1 }
			fx_gain_amount:     { type: "uint",   required: false }
			fx_loss_amount:     { type: "uint",   required: false }
		}
		pre_checks: [
			{
				name:    "FX_distinct_currencies"
				expr:    "sell_currency != vendor_currency"
				message: "FXSettled requires distinct sell_currency and vendor_currency"
			},
			{
				name:    "FX_gain_or_loss_exclusive"
				expr:    "fx_gain_amount == 0 || fx_loss_amount == 0"
				message: "fx_gain_amount and fx_loss_amount are mutually exclusive"
			},
			{
				name:    "FX_sell_conservation"
				expr:    "booked_sell_amount + fx_loss_amount == actual_sell_amount + fx_gain_amount"
				message: "booked_sell_amount + fx_loss_amount must equal actual_sell_amount + fx_gain_amount"
			},
		]
		linked: true
		transfers: [
			{
				leg:    "fx_settle_sell_wire"
				code:   220
				debit:  "FXTransitSell"
				credit: "FXTreasurySellMirror"
				amount: "booked_sell_amount - fx_gain_amount"
			},
			{
				leg:    "fx_settle_gain"
				code:   221
				when:   "fx_gain_amount > 0"
				debit:  "FXTransitSell"
				credit: "FXGainLoss"
				amount: "fx_gain_amount"
			},
			{
				leg:    "fx_settle_loss"
				code:   222
				when:   "fx_loss_amount > 0"
				debit:  "FXGainLoss"
				credit: "FXTreasurySellMirror"
				amount: "fx_loss_amount"
			},
			{
				leg:    "fx_settle_buy_wire"
				code:   223
				debit:  "FXTreasuryBuyMirror"
				credit: "FXTransitBuy"
				amount: "buy_amount"
			},
		]
		post_checks: [
			{
				name:    "FX_transit_sell_zero"
				expr:    "sum_view(accounts, 'FXTransitSell', 'net_balance') == 0"
				message: "FXTransitSell must net to 0 after FXSettled"
			},
			{
				name:    "FX_transit_buy_zero"
				expr:    "sum_view(accounts, 'FXTransitBuy', 'net_exposure') == 0"
				message: "FXTransitBuy must net to 0 after FXSettled"
			},
		]
	}

	// T11-R — Reverse Treasury FX conversion settling post-FX-settlement refund pools
	FXRefundSettled: {
		opcode:      225
		description: "Treasury sells returned vendor_currency back into sell_currency, zeroing FXRefundTransit accounts and booking FX slippage"
		fields: {
			sell_currency:      { type: "string", required: true, enum: ["INR", "USD", "EUR", "GBP"] }
			vendor_currency:    { type: "string", required: true, enum: ["INR", "USD", "EUR", "GBP"] }
			fx_date:            { type: "date",   required: true }
			booked_sell_amount: { type: "uint",   required: true, min: 1 } // deficit in FXRefundTransitSell
			actual_sell_amount: { type: "uint",   required: true, min: 1 } // sell_currency received from selling vendor_currency
			buy_amount:         { type: "uint",   required: true, min: 1 } // vendor_currency sold back from FXRefundTransitBuy
			fx_gain_amount:     { type: "uint",   required: false }        // >0 if actual > booked
			fx_loss_amount:     { type: "uint",   required: false }        // >0 if actual < booked
		}
		bindings: [
			{ name: "booking_date", expr: "fx_date" },
		]
		pre_checks: [
			{
				name:    "FX_refund_distinct_currencies"
				expr:    "sell_currency != vendor_currency"
				message: "FXRefundSettled requires distinct currencies"
			},
			{
				name:    "FX_refund_gain_or_loss_exclusive"
				expr:    "fx_gain_amount == 0 || fx_loss_amount == 0"
				message: "fx_gain_amount and fx_loss_amount are mutually exclusive"
			},
			{
				name:    "FX_refund_sell_conservation"
				expr:    "actual_sell_amount + fx_loss_amount == booked_sell_amount + fx_gain_amount"
				message: "actual_sell_amount + fx_loss_amount must equal booked_sell_amount + fx_gain_amount"
			},
		]
		linked: true
		transfers: [
			{
				leg:    "fx_refund_sell_vendor_ccy"
				code:   225
				debit:  "FXRefundTransitBuy"
				credit: "FXTreasuryBuyMirror"
				amount: "buy_amount"
			},
			{
				leg:    "fx_refund_replenish_sell_ccy"
				code:   226
				debit:  "FXTreasurySellMirror"
				credit: "FXRefundTransitSell"
				amount: "booked_sell_amount - fx_loss_amount"
			},
			{
				leg:    "fx_refund_loss"
				code:   227
				when:   "fx_loss_amount > 0"
				debit:  "FXGainLoss"
				credit: "FXRefundTransitSell"
				amount: "fx_loss_amount"
			},
			{
				leg:    "fx_refund_gain"
				code:   228
				when:   "fx_gain_amount > 0"
				debit:  "FXTreasurySellMirror"
				credit: "FXGainLoss"
				amount: "fx_gain_amount"
			},
		]
		post_checks: [
			{
				name:    "FX_refund_transit_sell_zero"
				expr:    "sum_view(accounts, 'FXRefundTransitSell', 'net_deficit') == 0"
				message: "FXRefundTransitSell must net to 0 after FXRefundSettled"
			},
			{
				name:    "FX_refund_transit_buy_zero"
				expr:    "sum_view(accounts, 'FXRefundTransitBuy', 'net_pool') == 0"
				message: "FXRefundTransitBuy must net to 0 after FXRefundSettled"
			},
		]
	}
}
