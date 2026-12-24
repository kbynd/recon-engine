package b2btravel

flows: {
	// T1 — Supplier loads contractual allotment + operational room pool (2-leg linked)
	AllotmentLoaded: {
		opcode:      10
		description: "Supplier loads room allotment into contractual and sellable inventory pools"
		fields: {
			supplier_id:   { type: "string", required: true }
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
				credit: "SupplierAllotment"
				amount: "rooms"
			},
			{
				leg:    "allotment_load_pool"
				code:   12
				debit:  "InventoryPool"
				credit: "SupplierInventory"
				amount: "rooms"
			},
		]
	}

	// T2 — Supplier revokes unbooked rooms from allotment & pool (TB blocks revoking booked/held rooms)
	AllotmentRevoked: {
		opcode:      11
		description: "Supplier reduces allotment; TigerBeetle rejects if rooms are already held or booked by agents"
		fields: {
			supplier_id:         { type: "string", required: true }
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
				debit:  "SupplierAllotment"
				credit: "InventorySource"
				amount: "rooms"
			},
			{
				leg:    "allotment_revoke_pool"
				code:   13
				debit:  "SupplierInventory"
				credit: "InventoryPool"
				amount: "rooms"
			},
		]
	}

	// T3 — Travel Agent places pending hold against a specific Supplier's room pool (auto-voids after 15m)
	InventoryHeld: {
		opcode:      20
		description: "Travel agent holds rooms from a supplier; tracks per-agent exposure and auto-voids after 15m"
		fields: {
			booking_ref:   { type: "string", required: true }
			agent_id:      { type: "string", required: true }
			supplier_id:   { type: "string", required: true }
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
				debit:  "SupplierInventory"
				credit: "AgentSupplierBookings"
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

	// T4 — Confirm pending agent room holds
	InventoryConfirmed: {
		opcode:      21
		description: "Posts pending agent room holds after payment authorization"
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
				code:             20
				mode:             "post_pending"
				ledger:           "inventory"
				pending_leg:      "inventory_hold"
				pending_event_id: "row.correlated_event_id"
				amount:           "row.room_count"
			},
		]
	}

	// T5 — Void expired or abandoned pending agent room holds
	InventoryVoided: {
		opcode:      22
		description: "Voids pending agent room holds on 15m TTL expiry or checkout abandonment"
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
				code:             20
				mode:             "void_pending"
				ledger:           "inventory"
				pending_leg:      "inventory_hold"
				pending_event_id: "row.correlated_event_id"
			},
		]
	}

	// T7 — Forward operational inventory correction resolving P1 supplier extranet drift (Invariant I6)
	InventoryCorrection: {
		opcode:      24
		description: "Forward additive inventory adjustment resolving P1 supplier extranet drift"
		fields: {
			correction_type: { type: "string", required: true, enum: ["under_counted_allotment", "supplier_writedown"] }
			supplier_id:     { type: "string", required: true }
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
				leg:    "inv_corr_allotment"
				code:   24
				when:   "correction_type == 'under_counted_allotment'"
				debit:  "InventorySource"
				credit: "SupplierAllotment"
				amount: "delta"
			},
			{
				leg:    "inv_corr_pool_up"
				code:   25
				when:   "correction_type == 'under_counted_allotment'"
				debit:  "InventoryPool"
				credit: "SupplierInventory"
				amount: "delta"
			},
			{
				leg:    "inv_corr_pool_down"
				code:   26
				when:   "correction_type == 'supplier_writedown'"
				debit:  "SupplierInventory"
				credit: "InventoryPool"
				amount: "delta"
			},
		]
	}

	// A1 — Travel Agent funds prepaid deposit / credit line in their legal market
	AgentWalletFunded: {
		opcode:      30
		description: "Credits a travel agent's prepaid wallet or approved credit line in their legal market currency"
		fields: {
			agent_id:     { type: "string", required: true }
			legal_market: { type: "string", required: true, in_table: "markets" }
			amount:       { type: "uint",   required: true, min: 1 }
			funding_ref:  { type: "string", required: true }
		}
		bindings: [
			{ name: "sell_currency", expr: "lookup('markets', legal_market, 'currency')" },
		]
		transfers: [
			{
				leg:    "agent_wallet_fund"
				code:   30
				debit:  "AgentFundingMirror"
				credit: "AgentWallet"
				amount: "amount"
			},
		]
	}

	// A2 — Travel Agent withdraws unused prepaid deposit
	AgentWalletWithdrawn: {
		opcode:      31
		description: "Debits a travel agent's prepaid wallet for withdrawal; TB blocks over-withdrawal"
		fields: {
			agent_id:     { type: "string", required: true }
			legal_market: { type: "string", required: true, in_table: "markets" }
			amount:       { type: "uint",   required: true, min: 1 }
			payout_ref:   { type: "string", required: true }
		}
		bindings: [
			{ name: "sell_currency", expr: "lookup('markets', legal_market, 'currency')" },
		]
		transfers: [
			{
				leg:    "agent_wallet_withdraw"
				code:   31
				debit:  "AgentWallet"
				credit: "AgentFundingMirror"
				amount: "amount"
			},
		]
	}

	// T8 — B2B Booking Payment (Prepaid Wallet OR Direct Card + Agent Commission + Same-FX / Cross-FX)
	BookingPaid: {
		opcode:      40
		description: "Atomically charges agent wallet or card, accrues agent commission, platform margin, tax, and supplier payable (same-currency or cross-currency FX)"
		fields: {
			booking_ref:         { type: "string", required: true }
			agent_id:            { type: "string", required: true }
			supplier_id:         { type: "string", required: true }
			legal_market:        { type: "string", required: true, in_table: "markets" }
			supplier_currency:   { type: "string", required: false, enum: ["INR", "USD", "EUR", "GBP"] }
			payment_mode:        { type: "string", required: true, enum: ["wallet", "card"] }
			correlated_event_id: { type: "uint",   required: true, min: 1 }
			gross_charged:       { type: "uint",   required: true, min: 1 }
			supplier_cost:       { type: "uint",   required: true, min: 1 }
			supplier_cost_sell:  { type: "uint",   required: false }
			agent_commission:    { type: "uint",   required: true }
			platform_markup:     { type: "uint",   required: true }
			tax_amount:          { type: "uint",   required: true }
			booking_date:        { type: "date",   required: false }
			tax_rate_bps:        { type: "uint",   required: false }
		}
		bindings: [
			{ name: "sell_currency",      expr: "lookup('markets', legal_market, 'currency')" },
			{ name: "supplier_currency",  expr: "coalesce(supplier_currency, sell_currency)" },
			{ name: "is_cross_fx",        expr: "sell_currency != supplier_currency" },
			{ name: "supplier_cost_sell", expr: "coalesce_int(supplier_cost_sell, is_cross_fx ? 0 : supplier_cost)" },
			{ name: "booking_date",       expr: "coalesce(booking_date, event.date)" },
			{ name: "tax_tier",           expr: "string(coalesce_int(tax_rate_bps, int(lookup('markets', legal_market, 'tax_tier'))))" },
		]
		pre_checks: [
			{
				name:    "I4_amounts_balance"
				expr:    "supplier_cost_sell + agent_commission + platform_markup + tax_amount == gross_charged"
				message: "supplier_cost_sell + agent_commission + platform_markup + tax_amount must equal gross_charged"
			},
			{
				name:    "FX_cross_currency_requires_both_costs"
				expr:    "!is_cross_fx || (supplier_cost_sell > 0 && supplier_cost > 0)"
				message: "cross-currency bookings must provide positive supplier_cost_sell and supplier_cost"
			},
			{
				name:    "FX_same_currency_costs_match"
				expr:    "is_cross_fx || supplier_cost_sell == supplier_cost"
				message: "same-currency bookings must have supplier_cost_sell == supplier_cost"
			},
		]
		correlated_event_id: "correlated_event_id"
		linked:              true
		transfers: [
			{
				leg:    "booking_charge_wallet"
				code:   40
				when:   "payment_mode == 'wallet'"
				debit:  "AgentWallet"
				credit: "PaymentGatewayMirror"
				amount: "gross_charged"
			},
			{
				leg:    "booking_charge_card"
				code:   41
				when:   "payment_mode == 'card'"
				debit:  "AgentBookingBalance"
				credit: "PaymentGatewayMirror"
				amount: "gross_charged"
			},
			{
				leg:    "booking_supplier_same_fx"
				code:   42
				when:   "!is_cross_fx"
				debit:  "PaymentGatewayMirror"
				credit: "SupplierPayable"
				amount: "supplier_cost"
			},
			{
				leg:    "booking_fx_sell_in"
				code:   43
				when:   "is_cross_fx"
				debit:  "PaymentGatewayMirror"
				credit: "FXTransitSell"
				amount: "supplier_cost_sell"
			},
			{
				leg:    "booking_fx_buy_out"
				code:   44
				when:   "is_cross_fx"
				debit:  "FXTransitBuy"
				credit: "SupplierPayable"
				amount: "supplier_cost"
			},
			{
				leg:    "booking_agent_commission"
				code:   45
				when:   "agent_commission > 0"
				debit:  "PaymentGatewayMirror"
				credit: "AgentCommissionPayable"
				amount: "agent_commission"
			},
			{
				leg:    "booking_platform_margin"
				code:   46
				when:   "platform_markup > 0"
				debit:  "PaymentGatewayMirror"
				credit: "PlatformRevenue"
				amount: "platform_markup"
			},
			{
				leg:    "booking_tax"
				code:   47
				when:   "tax_amount > 0"
				debit:  "PaymentGatewayMirror"
				credit: "TaxPayable"
				amount: "tax_amount"
			},
		]
	}

	// T9 — Atomic B2B Booking Cancellation (Inventory Release + Financial Reversal in 1 linked TB batch)
	BookingCancelled: {
		opcode:      41
		description: "Atomically releases rooms from AgentSupplierBookings back to SupplierInventory and reverses financial splits + refunds agent wallet/card"
		fields: {
			booking_ref:         { type: "string", required: true }
			agent_id:            { type: "string", required: true }
			supplier_id:         { type: "string", required: true }
			hotel_code:          { type: "string", required: true }
			room_type:           { type: "string", required: true }
			business_date:       { type: "date",   required: true }
			rooms:               { type: "uint",   required: true, min: 1 }
			legal_market:        { type: "string", required: true, in_table: "markets" }
			supplier_currency:   { type: "string", required: false, enum: ["INR", "USD", "EUR", "GBP"] }
			payment_mode:        { type: "string", required: true, enum: ["wallet", "card"] }
			correlated_event_id: { type: "uint",   required: true, min: 1 }
			gross_refunded:           { type: "uint",   required: true, min: 1 }
			supplier_refund:          { type: "uint",   required: true, min: 1 }
			supplier_refund_sell:     { type: "uint",   required: false }
			commission_reversal:      { type: "uint",   required: true }
			markup_reversal:          { type: "uint",   required: true }
			tax_reversal:             { type: "uint",   required: true }
			post_supplier_settlement: { type: "bool",   required: false }
			post_fx_settlement:       { type: "bool",   required: false }
			post_commission_payout:   { type: "bool",   required: false }
			booking_date:             { type: "date",   required: false }
			tax_rate_bps:             { type: "uint",   required: false }
		}
		bindings: [
			{ name: "sell_currency",        expr: "lookup('markets', legal_market, 'currency')" },
			{ name: "supplier_currency",    expr: "coalesce(supplier_currency, sell_currency)" },
			{ name: "is_cross_fx",          expr: "sell_currency != supplier_currency" },
			{ name: "supplier_refund_sell", expr: "coalesce_int(supplier_refund_sell, is_cross_fx ? 0 : supplier_refund)" },
			{ name: "booking_date",         expr: "coalesce(booking_date, event.date)" },
			{ name: "tax_tier",             expr: "string(coalesce_int(tax_rate_bps, int(lookup('markets', legal_market, 'tax_tier'))))" },
		]
		pre_checks: [
			{
				name:    "I4_refund_amounts_balance"
				expr:    "supplier_refund_sell + commission_reversal + markup_reversal + tax_reversal == gross_refunded"
				message: "supplier_refund_sell + commission_reversal + markup_reversal + tax_reversal must equal gross_refunded"
			},
			{
				name:    "FX_refund_same_currency_match"
				expr:    "is_cross_fx || supplier_refund_sell == supplier_refund"
				message: "same-currency cancellations must have supplier_refund_sell == supplier_refund"
			},
		]
		correlated_event_id: "correlated_event_id"
		linked:              true
		transfers: [
			{
				leg:    "cancel_release_rooms"
				code:   50
				debit:  "AgentSupplierBookings"
				credit: "SupplierInventory"
				amount: "rooms"
			},
			{
				leg:    "cancel_supplier_same_fx"
				code:   51
				when:   "!is_cross_fx && !post_supplier_settlement"
				debit:  "SupplierPayable"
				credit: "PaymentGatewayMirror"
				amount: "supplier_refund"
			},
			{
				leg:    "cancel_supplier_same_fx_clawback"
				code:   59
				when:   "!is_cross_fx && post_supplier_settlement"
				debit:  "SupplierReceivable"
				credit: "PaymentGatewayMirror"
				amount: "supplier_refund"
			},
			{
				leg:    "cancel_fx_buy_reverse"
				code:   52
				when:   "is_cross_fx && !post_supplier_settlement && !post_fx_settlement"
				debit:  "SupplierPayable"
				credit: "FXTransitBuy"
				amount: "supplier_refund"
			},
			{
				leg:    "cancel_fx_buy_clawback"
				code:   62
				when:   "is_cross_fx && post_supplier_settlement && !post_fx_settlement"
				debit:  "SupplierReceivable"
				credit: "FXTransitBuy"
				amount: "supplier_refund"
			},
			{
				leg:    "cancel_fx_sell_reverse"
				code:   53
				when:   "is_cross_fx && !post_fx_settlement"
				debit:  "FXTransitSell"
				credit: "PaymentGatewayMirror"
				amount: "supplier_refund_sell"
			},
			{
				leg:    "cancel_fx_post_settle_buy"
				code:   63
				when:   "is_cross_fx && !post_supplier_settlement && post_fx_settlement"
				debit:  "SupplierPayable"
				credit: "FXRefundTransitBuy"
				amount: "supplier_refund"
			},
			{
				leg:    "cancel_fx_post_settle_clawback"
				code:   64
				when:   "is_cross_fx && post_supplier_settlement && post_fx_settlement"
				debit:  "SupplierReceivable"
				credit: "FXRefundTransitBuy"
				amount: "supplier_refund"
			},
			{
				leg:    "cancel_fx_post_settle_sell"
				code:   65
				when:   "is_cross_fx && post_fx_settlement"
				debit:  "FXRefundTransitSell"
				credit: "PaymentGatewayMirror"
				amount: "supplier_refund_sell"
			},
			{
				leg:    "cancel_commission"
				code:   54
				when:   "commission_reversal > 0 && !post_commission_payout"
				debit:  "AgentCommissionPayable"
				credit: "PaymentGatewayMirror"
				amount: "commission_reversal"
			},
			{
				leg:    "cancel_commission_clawback"
				code:   66
				when:   "commission_reversal > 0 && post_commission_payout"
				debit:  "AgentCommissionClawback"
				credit: "PaymentGatewayMirror"
				amount: "commission_reversal"
			},
			{
				leg:    "cancel_margin"
				code:   55
				when:   "markup_reversal > 0"
				debit:  "PlatformRevenue"
				credit: "PaymentGatewayMirror"
				amount: "markup_reversal"
			},
			{
				leg:    "cancel_tax"
				code:   56
				when:   "tax_reversal > 0"
				debit:  "TaxPayable"
				credit: "PaymentGatewayMirror"
				amount: "tax_reversal"
			},
			{
				leg:    "cancel_refund_wallet"
				code:   57
				when:   "payment_mode == 'wallet'"
				debit:  "PaymentGatewayMirror"
				credit: "AgentWallet"
				amount: "gross_refunded"
			},
			{
				leg:    "cancel_refund_card"
				code:   58
				when:   "payment_mode == 'card'"
				debit:  "PaymentGatewayMirror"
				credit: "AgentBookingBalance"
				amount: "gross_refunded"
			},
		]
	}

	// A3 — Pay out accumulated commission to a Travel Agent
	AgentCommissionPaid: {
		opcode:      50
		description: "Disburses earned AgentCommissionPayable to an agent's bank account; TB blocks over-payout"
		fields: {
			agent_id:     { type: "string", required: true }
			legal_market: { type: "string", required: true, in_table: "markets" }
			amount:       { type: "uint",   required: true, min: 1 }
			payout_ref:   { type: "string", required: true }
		}
		bindings: [
			{ name: "sell_currency", expr: "lookup('markets', legal_market, 'currency')" },
		]
		transfers: [
			{
				leg:    "agent_commission_payout"
				code:   60
				debit:  "AgentCommissionPayable"
				credit: "AgentBankMirror"
				amount: "amount"
			},
		]
	}

	// A4 — Offset an outstanding AgentCommissionClawback against newly earned AgentCommissionPayable
	AgentCommissionClawbackOffset: {
		opcode:      51
		description: "Nets an outstanding AgentCommissionClawback debit note against AgentCommissionPayable"
		fields: {
			agent_id:     { type: "string", required: true }
			legal_market: { type: "string", required: true, in_table: "markets" }
			amount:       { type: "uint",   required: true, min: 1 }
		}
		bindings: [
			{ name: "sell_currency", expr: "lookup('markets', legal_market, 'currency')" },
		]
		transfers: [
			{
				leg:    "agent_comm_clawback_offset"
				code:   61
				debit:  "AgentCommissionPayable"
				credit: "AgentCommissionClawback"
				amount: "amount"
			},
		]
	}

	// T10-O — Offset an outstanding SupplierReceivable clawback against future SupplierPayable
	SupplierClawbackOffset: {
		opcode:      61
		description: "Nets an outstanding SupplierReceivable debit note against SupplierPayable before wire settlement"
		fields: {
			supplier_id:       { type: "string", required: true }
			booking_date:      { type: "date",   required: true }
			supplier_currency: { type: "string", required: true, enum: ["INR", "USD", "EUR", "GBP"] }
			amount:            { type: "uint",   required: true, min: 1 }
		}
		transfers: [
			{
				leg:    "supplier_clawback_offset"
				code:   72
				debit:  "SupplierPayable"
				credit: "SupplierReceivable"
				amount: "amount"
			},
		]
	}

	// T10 — Supplier Settlement Wire Run (I7 post-check enforces SettlementClearing == 0)
	SupplierSettlementRun: {
		opcode:      60
		description: "Settles daily SupplierPayable balances in supplier_currency through SettlementClearing"
		fields: {
			supplier_id:       { type: "string", required: true }
			contract_id:       { type: "string", required: false }
			period_ref:        { type: "string", required: true }
			supplier_currency: { type: "string", required: true, enum: ["INR", "USD", "EUR", "GBP"] }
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
			{ name: "clearing_key", expr: "coalesce(contract_id, supplier_id)" },
		]
		for_each: "rows"
		row_bindings: [
			{ name: "booking_date", expr: "string(row.booking_date)" },
		]
		correlated_event_id: "row.correlated_event_id"
		linked:              true
		transfers: [
			{
				leg:    "supplier_settlement_in"
				code:   70
				debit:  "SupplierPayable"
				credit: "SettlementClearing"
				amount: "row.amount"
			},
			{
				leg:    "supplier_settlement_wire"
				code:   71
				debit:  "SettlementClearing"
				credit: "SupplierBankMirror"
				amount: "row.amount"
			},
		]
		post_checks: [
			{
				name:    "I7_settlement_clearing_zero"
				expr:    "sum_view(accounts, 'SettlementClearing', 'net_balance') == 0"
				message: "SettlementClearing must net to 0 after SupplierSettlementRun (Invariant I7)"
			},
		]
	}

	// T11 — Treasury FX Settlement zeroing FXTransitSell & FXTransitBuy and booking FXGainLoss
	FXSettled: {
		opcode:      70
		description: "Treasury converts collected sell_currency into supplier_currency, zeroing FX transit accounts and booking realized FX gain/loss"
		fields: {
			sell_currency:      { type: "string", required: true, enum: ["INR", "USD", "EUR", "GBP"] }
			supplier_currency:  { type: "string", required: true, enum: ["INR", "USD", "EUR", "GBP"] }
			fx_date:            { type: "date",   required: true }
			booked_sell_amount: { type: "uint",   required: true, min: 1 }
			actual_sell_amount: { type: "uint",   required: true, min: 1 }
			buy_amount:         { type: "uint",   required: true, min: 1 }
			fx_gain_amount:     { type: "uint",   required: false }
			fx_loss_amount:     { type: "uint",   required: false }
		}
		bindings: [
			{ name: "booking_date", expr: "fx_date" },
		]
		pre_checks: [
			{
				name:    "FX_distinct_currencies"
				expr:    "sell_currency != supplier_currency"
				message: "FXSettled requires distinct sell_currency and supplier_currency"
			},
			{
				name:    "FX_gain_or_loss_exclusive"
				expr:    "fx_gain_amount == 0 || fx_loss_amount == 0"
				message: "fx_gain_amount and fx_loss_amount are mutually exclusive"
			},
			{
				name:    "FX_sell_conservation"
				expr:    "actual_sell_amount + fx_gain_amount == booked_sell_amount + fx_loss_amount"
				message: "actual_sell_amount + fx_gain_amount must equal booked_sell_amount + fx_loss_amount"
			},
		]
		linked: true
		transfers: [
			{
				leg:    "fx_sell_convert"
				code:   80
				debit:  "FXTransitSell"
				credit: "FXTreasurySellMirror"
				amount: "booked_sell_amount - fx_gain_amount"
			},
			{
				leg:    "fx_realized_gain"
				code:   81
				when:   "fx_gain_amount > 0"
				debit:  "FXTransitSell"
				credit: "FXGainLoss"
				amount: "fx_gain_amount"
			},
			{
				leg:    "fx_realized_loss"
				code:   82
				when:   "fx_loss_amount > 0"
				debit:  "FXGainLoss"
				credit: "FXTreasurySellMirror"
				amount: "fx_loss_amount"
			},
			{
				leg:    "fx_buy_cover"
				code:   83
				debit:  "FXTreasuryMirror"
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

	// --- Cutover / Opening Balance Migration Flows (Opcodes 80-83) ---

	// M1 — Migrate already-confirmed agent bookings on top of loaded supplier allotment (preserves P2)
	OpeningInventoryMigrated: {
		opcode:      80
		description: "Migrates pre-cutover confirmed agent room blocks from SupplierInventory to AgentSupplierBookings while preserving P2 inventory conservation"
		fields: {
			migration_batch: { type: "string", required: true }
			agent_id:        { type: "string", required: true }
			supplier_id:     { type: "string", required: true }
			hotel_code:      { type: "string", required: true }
			room_type:       { type: "string", required: true }
			business_date:   { type: "date",   required: true }
			confirmed_rooms: { type: "uint",   required: true, min: 1 }
		}
		transfers: [
			{
				leg:    "migrate_agent_confirmed_rooms"
				code:   85
				debit:  "SupplierInventory"
				credit: "AgentSupplierBookings"
				amount: "confirmed_rooms"
			},
		]
	}

	// M2 — Migrate opening Agent financial balances (wallet, accrued commission, commission clawback)
	OpeningAgentBalanceMigrated: {
		opcode:      81
		description: "Seeds pre-cutover AgentWallet, AgentCommissionPayable, and AgentCommissionClawback balances from MigrationEquitySell"
		fields: {
			migration_batch:     { type: "string", required: true }
			agent_id:            { type: "string", required: true }
			legal_market:        { type: "string", required: true, in_table: "markets" }
			wallet_balance:      { type: "uint",   required: false }
			commission_payable:  { type: "uint",   required: false }
			commission_clawback: { type: "uint",   required: false }
		}
		bindings: [
			{ name: "sell_currency", expr: "lookup('markets', legal_market, 'currency')" },
		]
		pre_checks: [
			{
				name:    "M2_non_empty_balance"
				expr:    "wallet_balance > 0 || commission_payable > 0 || commission_clawback > 0"
				message: "at least one opening agent balance must be > 0"
			},
		]
		linked: true
		transfers: [
			{
				leg:    "migrate_agent_wallet"
				code:   86
				when:   "wallet_balance > 0"
				debit:  "MigrationEquitySell"
				credit: "AgentWallet"
				amount: "wallet_balance"
			},
			{
				leg:    "migrate_agent_comm_payable"
				code:   87
				when:   "commission_payable > 0"
				debit:  "MigrationEquitySell"
				credit: "AgentCommissionPayable"
				amount: "commission_payable"
			},
			{
				leg:    "migrate_agent_comm_clawback"
				code:   88
				when:   "commission_clawback > 0"
				debit:  "AgentCommissionClawback"
				credit: "MigrationEquitySell"
				amount: "commission_clawback"
			},
		]
	}

	// M3 — Migrate opening Supplier financial balances (payable & clawback receivable)
	OpeningSupplierBalanceMigrated: {
		opcode:      82
		description: "Seeds pre-cutover SupplierPayable and SupplierReceivable balances from MigrationEquitySupplier"
		fields: {
			migration_batch:     { type: "string", required: true }
			supplier_id:         { type: "string", required: true }
			supplier_currency:   { type: "string", required: true, enum: ["INR", "USD", "EUR", "GBP"] }
			booking_date:        { type: "date",   required: true }
			payable_balance:     { type: "uint",   required: false }
			receivable_clawback: { type: "uint",   required: false }
		}
		pre_checks: [
			{
				name:    "M3_non_empty_balance"
				expr:    "payable_balance > 0 || receivable_clawback > 0"
				message: "at least one opening supplier balance must be > 0"
			},
		]
		linked: true
		transfers: [
			{
				leg:    "migrate_supplier_payable"
				code:   89
				when:   "payable_balance > 0"
				debit:  "MigrationEquitySupplier"
				credit: "SupplierPayable"
				amount: "payable_balance"
			},
			{
				leg:    "migrate_supplier_receivable"
				code:   90
				when:   "receivable_clawback > 0"
				debit:  "SupplierReceivable"
				credit: "MigrationEquitySupplier"
				amount: "receivable_clawback"
			},
		]
	}

	// M4 — Migrate open cross-currency FX transit exposure awaiting treasury settlement
	OpeningFXPositionMigrated: {
		opcode:      83
		description: "Seeds pre-cutover FXTransitSell and FXTransitBuy positions from MigrationEquity accounts"
		fields: {
			migration_batch:   { type: "string", required: true }
			legal_market:      { type: "string", required: true, in_table: "markets" }
			supplier_currency: { type: "string", required: true, enum: ["INR", "USD", "EUR", "GBP"] }
			booking_date:      { type: "date",   required: true }
			sell_amount:       { type: "uint",   required: true, min: 1 }
			buy_amount:        { type: "uint",   required: true, min: 1 }
		}
		bindings: [
			{ name: "sell_currency", expr: "lookup('markets', legal_market, 'currency')" },
		]
		pre_checks: [
			{
				name:    "M4_distinct_currencies"
				expr:    "sell_currency != supplier_currency"
				message: "OpeningFXPositionMigrated requires distinct sell_currency and supplier_currency"
			},
		]
		linked: true
		transfers: [
			{
				leg:    "migrate_fx_transit_sell"
				code:   91
				debit:  "MigrationEquitySell"
				credit: "FXTransitSell"
				amount: "sell_amount"
			},
			{
				leg:    "migrate_fx_transit_buy"
				code:   92
				debit:  "FXTransitBuy"
				credit: "MigrationEquitySupplier"
				amount: "buy_amount"
			},
		]
	}
}
