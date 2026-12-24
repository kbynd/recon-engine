package b2btravel

accounts: {
	// --- Inventory Ledger Accounts (inventory = 1000) ---

	SupplierInventory: {
		code:        100
		prefix:      "supplier_inventory"
		ledger:      "inventory"
		key:         ["supplier_id", "business_date", "hotel_code", "room_type"]
		flags:       ["debits_must_not_exceed_credits"]
		description: "Live sellable room pool per supplier/date/hotel/room; TigerBeetle hard-blocks overbooking across racing agents"
		views: {
			available: "credits_posted - debits_posted - debits_pending"
			confirmed: "debits_posted"
			on_hold:   "debits_pending"
		}
	}

	InventorySource: {
		code:        101
		prefix:      "inventory_source"
		ledger:      "inventory"
		key:         ["supplier_id"]
		description: "Per-supplier contra for contractual allotment loads and revocations"
		views: {
			net_allotted: "debits_posted - credits_posted"
		}
	}

	SupplierAllotment: {
		code:        103
		prefix:      "supplier_allotment"
		ledger:      "inventory"
		key:         ["supplier_id", "business_date", "hotel_code", "room_type"]
		flags:       ["debits_must_not_exceed_credits"]
		description: "Contractual allotment per supplier/date/hotel/room (T1/T2 only; isolated from operational bookings)"
		views: {
			net_allotment: "credits_posted - debits_posted"
		}
	}

	InventoryPool: {
		code:        104
		prefix:      "inventory_pool"
		ledger:      "inventory"
		key:         ["supplier_id"]
		description: "Per-supplier contra for operational room pool loads, revocations, and T7 adjustments"
		views: {
			net_pooled: "debits_posted - credits_posted"
		}
	}

	AgentSupplierBookings: {
		code:        105
		prefix:      "agent_supplier_bookings"
		ledger:      "inventory"
		key:         ["agent_id", "supplier_id", "business_date", "hotel_code", "room_type"]
		flags:       ["debits_must_not_exceed_credits"]
		description: "Exact rooms held and confirmed by a specific travel agent against a specific supplier's hotel/room/date"
		views: {
			confirmed_rooms: "credits_posted - debits_posted"
			held_rooms:      "credits_pending"
			gross_booked:    "credits_posted"
			cancelled_rooms: "debits_posted"
		}
	}

	// --- Agent & Sell-Side Financial Accounts (sell_currency from legal_market) ---

	AgentBookingBalance: {
		code:        200
		prefix:      "agent_booking_balance"
		ledger_from: "sell_currency"
		key:         ["booking_ref", "agent_id", "legal_market"]
		flags:       ["credits_must_not_exceed_debits"]
		description: "Per-booking card-mode collections (debits) and refunds (credits); TB enforces refunded <= collected"
		views: {
			charged:     "debits_posted"
			refunded:    "credits_posted"
			net_charged: "debits_posted - credits_posted"
		}
	}

	AgentWallet: {
		code:        210
		prefix:      "agent_wallet"
		ledger_from: "sell_currency"
		key:         ["agent_id", "legal_market"]
		flags:       ["debits_must_not_exceed_credits"]
		description: "Prepaid deposit and approved credit line per travel agent and legal market; TB hard-blocks bookings exceeding available funds"
		views: {
			available_balance: "credits_posted - debits_posted - debits_pending"
			total_funded:      "credits_posted"
			total_spent:       "debits_posted"
		}
	}

	AgentCommissionPayable: {
		code:        220
		prefix:      "agent_commission_payable"
		ledger_from: "sell_currency"
		key:         ["agent_id", "legal_market"]
		flags:       ["debits_must_not_exceed_credits"]
		description: "Accumulated commission owed to a travel agent in their legal market; TB blocks over-payout"
		views: {
			payable:      "credits_posted - debits_posted"
			total_earned: "credits_posted"
			total_paid:   "debits_posted"
		}
	}

	AgentCommissionClawback: {
		code:        221
		prefix:      "agent_commission_clawback"
		ledger_from: "sell_currency"
		key:         ["agent_id", "legal_market"]
		flags:       ["credits_must_not_exceed_debits"]
		description: "Commission debit notes owed BY a travel agent after post-payout booking cancellations; offset against future payouts"
		views: {
			owed_by_agent: "debits_posted - credits_posted"
		}
	}

	PlatformRevenue: {
		code:        400
		prefix:      "platform_revenue"
		ledger_from: "sell_currency"
		key:         ["legal_market", "booking_date"]
		description: "Daily marketplace net markup partitioned by legal market"
		views: {
			gross_margin: "credits_posted"
			net_margin:   "credits_posted - debits_posted"
		}
	}

	TaxPayable: {
		code:        500
		prefix:      "tax_payable"
		ledger_from: "sell_currency"
		key:         ["legal_market", "booking_date", "tax_tier"]
		description: "Daily GST/VAT liability per legal market and rate tier in bps"
		views: {
			net_liability: "credits_posted - debits_posted"
		}
	}

	PaymentGatewayMirror: {
		code:        800
		prefix:      "payment_gateway_mirror"
		ledger_from: "sell_currency"
		key:         ["legal_market"]
		description: "Per-market payment clearing mirror; nets to zero after every BookingPaid and BookingCancelled (Proof P5)"
		views: {
			gross_inflow: "credits_posted"
			net_balance:  "credits_posted - debits_posted"
		}
	}

	AgentFundingMirror: {
		code:        802
		prefix:      "agent_funding_mirror"
		ledger_from: "sell_currency"
		key:         ["agent_id", "legal_market"]
		description: "External bank/credit-line funding mirror for AgentWallet deposits and withdrawals"
		views: {
			net_funded: "debits_posted - credits_posted"
		}
	}

	AgentBankMirror: {
		code:        803
		prefix:      "agent_bank_mirror"
		ledger_from: "sell_currency"
		key:         ["agent_id", "legal_market"]
		description: "External bank payout mirror for agent commission disbursements"
		views: {
			total_paid: "credits_posted"
		}
	}

	// --- Supplier / Buy-Side Financial Accounts (supplier_currency) ---

	SupplierPayable: {
		code:        300
		prefix:      "supplier_payable"
		ledger_from: "supplier_currency"
		key:         ["supplier_id", "booking_date", "supplier_currency"]
		flags:       ["debits_must_not_exceed_credits"]
		description: "Daily amount owed to a supplier in their contracted currency; TB blocks over-settlement"
		views: {
			net_balance:   "credits_posted - debits_posted"
			total_accrued: "credits_posted"
			total_settled: "debits_posted"
		}
	}

	SupplierReceivable: {
		code:        301
		prefix:      "supplier_receivable"
		ledger_from: "supplier_currency"
		key:         ["supplier_id", "supplier_currency"]
		flags:       ["credits_must_not_exceed_debits"]
		description: "Clawbacks / debit notes owed BY a supplier after post-settlement booking cancellations; offset against future wires"
		views: {
			owed_by_supplier: "debits_posted - credits_posted"
		}
	}

	SettlementClearing: {
		code:        600
		prefix:      "settlement_clearing"
		ledger_from: "supplier_currency"
		key:         ["clearing_key", "period_ref", "supplier_currency"]
		description: "Supplier settlement transit account; must zero after every settlement run (Invariant I7 / Proof P4)"
		views: {
			net_balance: "credits_posted - debits_posted"
		}
	}

	SupplierBankMirror: {
		code:        801
		prefix:      "supplier_bank_mirror"
		ledger_from: "supplier_currency"
		key:         ["supplier_id", "supplier_currency"]
		description: "External bank wire mirror for supplier settlements"
		views: {
			total_wired: "credits_posted"
		}
	}

	// --- Cross-Currency FX Accounts (when agent sell_currency != supplier_currency) ---

	FXTransitSell: {
		code:        710
		prefix:      "fx_transit_sell"
		ledger_from: "sell_currency"
		key:         ["sell_currency", "supplier_currency", "booking_date"]
		flags:       ["debits_must_not_exceed_credits"]
		description: "Sell-currency funds collected from agents for cross-currency supplier bookings; zeroed on FXSettled"
		views: {
			net_balance: "credits_posted - debits_posted"
		}
	}

	FXTransitBuy: {
		code:        711
		prefix:      "fx_transit_buy"
		ledger_from: "supplier_currency"
		key:         ["supplier_currency", "sell_currency", "booking_date"]
		flags:       ["credits_must_not_exceed_debits"]
		description: "Supplier-currency liquidity obligation funded by cross-currency agent sales; zeroed on FXSettled"
		views: {
			net_exposure: "debits_posted - credits_posted"
		}
	}

	FXGainLoss: {
		code:        712
		prefix:      "fx_gain_loss"
		ledger_from: "sell_currency"
		key:         ["sell_currency", "supplier_currency", "booking_date"]
		description: "Realized FX gain (credits) or loss (debits) when treasury settles cross-currency transit"
		views: {
			net_gain: "credits_posted - debits_posted"
		}
	}

	FXRefundTransitSell: {
		code:        713
		prefix:      "fx_refund_transit_sell"
		ledger_from: "sell_currency"
		key:         ["sell_currency", "supplier_currency", "booking_date"]
		flags:       ["credits_must_not_exceed_debits"]
		description: "Post-FX-settlement refund deficit in sell_currency awaiting reverse FX conversion"
		views: {
			net_deficit: "debits_posted - credits_posted"
		}
	}

	FXRefundTransitBuy: {
		code:        714
		prefix:      "fx_refund_transit_buy"
		ledger_from: "supplier_currency"
		key:         ["supplier_currency", "sell_currency", "booking_date"]
		flags:       ["debits_must_not_exceed_credits"]
		description: "Post-FX-settlement returned supplier_currency pool awaiting reverse FX conversion"
		views: {
			net_pool: "credits_posted - debits_posted"
		}
	}

	FXTreasuryMirror: {
		code:        805
		prefix:      "fx_treasury_mirror"
		ledger_from: "supplier_currency"
		key:         ["supplier_currency", "sell_currency"]
		description: "Treasury FX bank mirror on supplier currency side"
		views: {
			total_settled: "credits_posted"
		}
	}

	FXTreasurySellMirror: {
		code:        806
		prefix:      "fx_treasury_sell_mirror"
		ledger_from: "sell_currency"
		key:         ["sell_currency", "supplier_currency"]
		description: "Treasury FX bank mirror on sell currency side"
		views: {
			total_converted: "credits_posted"
		}
	}

	// --- Cutover / Opening Balance Migration Equity Contra Accounts ---

	MigrationEquitySell: {
		code:        900
		prefix:      "migration_equity_sell"
		ledger_from: "sell_currency"
		key:         ["migration_batch", "legal_market"]
		description: "Auditable contra account for opening financial balances migrated in sell_currency (wallets, commissions, FX sell transit)"
		views: {
			net_seeded: "debits_posted - credits_posted"
		}
	}

	MigrationEquitySupplier: {
		code:        901
		prefix:      "migration_equity_supplier"
		ledger_from: "supplier_currency"
		key:         ["migration_batch", "supplier_currency"]
		description: "Auditable contra account for opening financial balances migrated in supplier_currency (payables, clawbacks, FX buy transit)"
		views: {
			net_seeded: "debits_posted - credits_posted"
		}
	}
}
