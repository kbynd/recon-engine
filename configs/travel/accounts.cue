package travel

accounts: {
	// --- Inventory Ledger Accounts (LedgerInventory = 1000) ---

	VendorInventory: {
		code:        100
		prefix:      "inventory"
		ledger:      "inventory"
		key:         ["vendor_id", "business_date", "hotel_code", "room_type"]
		flags:       ["debits_must_not_exceed_credits"]
		description: "Operational sellable pool per vendor/date/hotel/room; hard overbooking cap"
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
		key:         ["vendor_id"]
		description: "Per-vendor contra for contractual allotment loads and revocations"
		views: {
			net_allotted: "debits_posted - credits_posted"
		}
	}

	InventoryTransit: {
		code:        102
		prefix:      "inventory_transit"
		ledger:      "inventory"
		key:         []
		description: "Global contra for guest holds, confirmations, and cancellations"
		views: {
			net_confirmed: "credits_posted - debits_posted"
			total_on_hold: "credits_pending"
		}
	}

	VendorAllotment: {
		code:        103
		prefix:      "allotment"
		ledger:      "inventory"
		key:         ["vendor_id", "business_date", "hotel_code", "room_type"]
		flags:       ["debits_must_not_exceed_credits"]
		description: "Contractual allotment per vendor/date/hotel/room (T1/T2 only; isolated from bookings)"
		views: {
			net_allotment: "credits_posted - debits_posted"
		}
	}

	InventoryPool: {
		code:        104
		prefix:      "inventory_pool"
		ledger:      "inventory"
		key:         ["vendor_id"]
		description: "Per-vendor contra for loading/revoking VendorInventory operational pool"
		views: {
			net_pooled: "debits_posted - credits_posted"
		}
	}

	// --- Sell-Side Financial Accounts (currency derived from legal_market) ---

	CustomerCollected: {
		code:        200
		prefix:      "customer_collected"
		ledger_from: "sell_currency"
		key:         ["booking_ref", "legal_market"]
		flags:       ["credits_must_not_exceed_debits"]
		description: "Per-booking guest collections (debits) and refunds/chargebacks (credits); TB enforces <= collected"
		views: {
			collected:     "debits_posted"
			refunded:      "credits_posted"
			net_collected: "debits_posted - credits_posted"
		}
	}

	DisputeReserve: {
		code:        205
		prefix:      "dispute_reserve"
		ledger_from: "sell_currency"
		key:         ["booking_ref", "legal_market"]
		description: "Per-booking card chargeback dispute reserve (pending while open; zeroed when won or lost)"
		views: {
			in_dispute:  "credits_pending"
			net_balance: "credits_posted - debits_posted"
		}
	}

	PlatformRevenue: {
		code:        400
		prefix:      "platform_revenue"
		ledger_from: "sell_currency"
		key:         ["legal_market", "booking_date"]
		description: "Daily platform margin partitioned by legal market (keeps DE and FR EUR books separate)"
		views: {
			gross_margin: "credits_posted"
			net_margin:   "credits_posted - debits_posted"
		}
	}

	PlatformSubsidy: {
		code:        401
		prefix:      "platform_subsidy"
		ledger_from: "sell_currency"
		key:         ["legal_market", "booking_date"]
		description: "Goodwill/non-refundable customer refund subsidies absorbed by platform (kept separate from earned margin)"
		views: {
			total_subsidy: "debits_posted - credits_posted"
		}
	}

	ChargebackLoss: {
		code:        402
		prefix:      "chargeback_loss"
		ledger_from: "sell_currency"
		key:         ["legal_market", "booking_date"]
		description: "Realized card chargeback principal + network fees per legal market and date"
		views: {
			pending_exposure: "debits_pending"
			total_loss:       "debits_posted - credits_posted"
		}
	}

	TaxPayable: {
		code:        500
		prefix:      "tax_payable"
		ledger_from: "sell_currency"
		key:         ["legal_market", "booking_date", "tax_tier"]
		description: "Daily tax liability (GST/VAT) per legal market and rate tier in bps"
		views: {
			net_liability: "credits_posted - debits_posted"
		}
	}

	PaymentGatewayMirror: {
		code:        800
		prefix:      "payment_gateway_mirror"
		ledger_from: "sell_currency"
		key:         ["legal_market"]
		description: "Per-market payment gateway transit mirror; nets to zero after BookingPaid and BookingCancelled"
		views: {
			gross_inflow: "credits_posted"
			net_balance:  "credits_posted - debits_posted"
		}
	}

	ChargebackFeeMirror: {
		code:        804
		prefix:      "chargeback_fee_mirror"
		ledger_from: "sell_currency"
		key:         ["legal_market"]
		description: "PSP/card-network chargeback fee mirror per legal market"
		views: {
			total_fees: "credits_posted"
		}
	}

	// --- Vendor / Buy-Side Financial Accounts (vendor contract currency) ---

	VendorPayable: {
		code:        300
		prefix:      "vendor_payable"
		ledger_from: "vendor_currency"
		key:         ["vendor_id", "booking_date", "vendor_currency"]
		flags:       ["debits_must_not_exceed_credits"]
		description: "Daily amount owed to vendor in vendor's contracted currency; TB blocks over-payment"
		views: {
			net_balance: "credits_posted - debits_posted"
		}
	}

	VendorReceivable: {
		code:        301
		prefix:      "vendor_receivable"
		ledger_from: "vendor_currency"
		key:         ["vendor_id", "vendor_currency"]
		flags:       ["credits_must_not_exceed_debits"]
		description: "Clawbacks / debit notes owed BY vendor after post-settlement cancellations; offset against future payouts"
		views: {
			owed_by_vendor: "debits_posted - credits_posted"
		}
	}

	SettlementClearing: {
		code:        600
		prefix:      "settlement_clearing"
		ledger_from: "vendor_currency"
		key:         ["clearing_key", "period_ref", "vendor_currency"]
		description: "Settlement transit account; must zero after every settlement run (Invariant I7)"
		views: {
			net_balance: "credits_posted - debits_posted"
		}
	}

	ContractSettlementBalance: {
		code:        700
		prefix:      "contract_settlement_balance"
		ledger_from: "vendor_currency"
		key:         ["contract_id", "vendor_currency"]
		flags:       ["debits_must_not_exceed_credits"]
		description: "Aggregated closing balance rolled up from daily VendorPayable on ContractClosed; zeroed by ContractBalanceSettled"
		views: {
			net_balance: "credits_posted - debits_posted"
		}
	}

	BankMirror: {
		code:        801
		prefix:      "bank_mirror"
		ledger_from: "vendor_currency"
		key:         ["vendor_id", "vendor_currency"]
		description: "External bank settlement wire mirror per vendor and payout currency"
		views: {
			total_wired: "credits_posted"
		}
	}

	// --- Cross-Currency FX Accounts (used only when sell_currency != vendor_currency) ---

	FXTransitSell: {
		code:        710
		prefix:      "fx_transit_sell"
		ledger_from: "sell_currency"
		key:         ["sell_currency", "vendor_currency", "booking_date"]
		flags:       ["debits_must_not_exceed_credits"]
		description: "Sell-currency funds collected to cover cross-currency vendor payables; zeroed on FXSettled"
		views: {
			net_balance: "credits_posted - debits_posted"
		}
	}

	FXTransitBuy: {
		code:        711
		prefix:      "fx_transit_buy"
		ledger_from: "vendor_currency"
		key:         ["vendor_currency", "sell_currency", "booking_date"]
		flags:       ["credits_must_not_exceed_debits"]
		description: "Vendor-currency liquidity obligations funded by cross-currency sales; zeroed on FXSettled"
		views: {
			net_exposure: "debits_posted - credits_posted"
		}
	}

	FXGainLoss: {
		code:        712
		prefix:      "fx_gain_loss"
		ledger_from: "sell_currency"
		key:         ["sell_currency", "booking_date"]
		description: "Realized FX gain (credit) or loss (debit) when treasury settles FXTransit or FXRefundTransit at spot"
		views: {
			net_gain_loss: "credits_posted - debits_posted"
		}
	}

	FXRefundTransitSell: {
		code:        713
		prefix:      "fx_refund_transit_sell"
		ledger_from: "sell_currency"
		key:         ["sell_currency", "vendor_currency", "fx_date"]
		flags:       ["credits_must_not_exceed_debits"]
		description: "Sell-currency refund deficit created by post-FX-settlement cancellations; zeroed on FXRefundSettled"
		views: {
			net_deficit: "debits_posted - credits_posted"
		}
	}

	FXRefundTransitBuy: {
		code:        714
		prefix:      "fx_refund_transit_buy"
		ledger_from: "vendor_currency"
		key:         ["vendor_currency", "sell_currency", "fx_date"]
		flags:       ["debits_must_not_exceed_credits"]
		description: "Vendor-currency refund pool returned by vendors after FX settlement; sold back on FXRefundSettled"
		views: {
			net_pool: "credits_posted - debits_posted"
		}
	}

	FXTreasurySellMirror: {
		code:        802
		prefix:      "fx_treasury_sell"
		ledger_from: "sell_currency"
		key:         ["sell_currency"]
		description: "Treasury FX bank mirror in sell currency"
		views: {
			total_sold:   "credits_posted"
			total_bought: "debits_posted"
		}
	}

	FXTreasuryBuyMirror: {
		code:        803
		prefix:      "fx_treasury_buy"
		ledger_from: "vendor_currency"
		key:         ["vendor_currency"]
		description: "Treasury FX bank mirror in vendor currency"
		views: {
			total_bought: "debits_posted"
			total_sold:   "credits_posted"
		}
	}
}
