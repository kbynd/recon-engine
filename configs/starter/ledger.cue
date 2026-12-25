// Starter Ledger Pack — "Hello Ledger" (~130 lines total)
//
// A minimal, domain-agnostic marketplace wallet & merchant settlement ledger
// designed for a 5-minute self-test with recon-ctl and recon-engine.
package starter

name:        "starter-wallet-ledger"
version:     "1.0.0"
description: "Minimal USD wallet, order payment, refund, and merchant settlement ledger for quick self-testing"

ledgers: {
	USD: {
		code:        840
		unit:        "cents"
		description: "US Dollar in minor units (100 cents = $1.00)"
	}
}

accounts: {
	// External bank funding mirror (contra for deposits & withdrawals)
	FundingMirror: {
		code:   800
		prefix: "funding_mirror"
		ledger: "USD"
		key:    ["customer_id"]
		views: {
			net_deposited: "debits_posted - credits_posted"
		}
	}

	// Customer prepaid wallet — TigerBeetle hard-blocks spending more than deposited!
	CustomerWallet: {
		code:   200
		prefix: "customer_wallet"
		ledger: "USD"
		key:    ["customer_id"]
		flags:  ["debits_must_not_exceed_credits"]
		views: {
			available: "credits_posted - debits_posted - debits_pending"
			deposited: "credits_posted"
			spent:     "debits_posted"
		}
	}

	// Clearing transit — MUST net to 0 after every PayOrder & RefundOrder (Proof P1)
	OrderClearing: {
		code:   600
		prefix: "order_clearing"
		ledger: "USD"
		key:    []
		views: {
			net_balance: "credits_posted - debits_posted"
		}
	}

	// Amount owed to merchant — TigerBeetle hard-blocks over-settlement!
	MerchantPayable: {
		code:   300
		prefix: "merchant_payable"
		ledger: "USD"
		key:    ["merchant_id"]
		flags:  ["debits_must_not_exceed_credits"]
		views: {
			payable: "credits_posted - debits_posted"
			earned:  "credits_posted"
			settled: "debits_posted"
		}
	}

	// Platform fee revenue
	PlatformFee: {
		code:   400
		prefix: "platform_fee"
		ledger: "USD"
		key:    ["fee_date"]
		views: {
			net_revenue: "credits_posted - debits_posted"
		}
	}

	// External payout bank mirror for merchant wires
	BankMirror: {
		code:   801
		prefix: "bank_mirror"
		ledger: "USD"
		key:    ["merchant_id"]
		views: {
			total_wired: "credits_posted"
		}
	}
}

flows: {
	// 1. Customer tops up their prepaid USD wallet
	FundWallet: {
		opcode:      10
		description: "Credits a customer's prepaid USD wallet from FundingMirror"
		fields: {
			customer_id: { type: "string", required: true }
			amount:      { type: "uint",   required: true, min: 1 }
			funding_ref: { type: "string", required: true }
		}
		transfers: [
			{
				leg:    "wallet_fund"
				code:   10
				debit:  "FundingMirror"
				credit: "CustomerWallet"
				amount: "amount"
			},
		]
	}

	// 2. Customer pays for an order (atomic 3-leg split: Wallet -> Clearing -> Merchant + PlatformFee)
	PayOrder: {
		opcode:      20
		description: "Atomically debits CustomerWallet and splits payment into MerchantPayable + PlatformFee"
		fields: {
			order_id:        { type: "string", required: true }
			customer_id:     { type: "string", required: true }
			merchant_id:     { type: "string", required: true }
			gross_amount:    { type: "uint",   required: true, min: 1 }
			merchant_amount: { type: "uint",   required: true, min: 1 }
			fee_amount:      { type: "uint",   required: true }
			fee_date:        { type: "date",   required: false }
		}
		bindings: [
			{ name: "fee_date", expr: "coalesce(fee_date, event.date)" },
		]
		pre_checks: [
			{
				name:    "amounts_balance"
				expr:    "merchant_amount + fee_amount == gross_amount"
				message: "merchant_amount + fee_amount must equal gross_amount"
			},
		]
		linked: true
		transfers: [
			{
				leg:    "order_charge_wallet"
				code:   20
				debit:  "CustomerWallet"
				credit: "OrderClearing"
				amount: "gross_amount"
			},
			{
				leg:    "order_credit_merchant"
				code:   21
				debit:  "OrderClearing"
				credit: "MerchantPayable"
				amount: "merchant_amount"
			},
			{
				leg:    "order_credit_fee"
				code:   22
				when:   "fee_amount > 0"
				debit:  "OrderClearing"
				credit: "PlatformFee"
				amount: "fee_amount"
			},
		]
		post_checks: [
			{
				name:    "clearing_zero"
				expr:    "sum_view(accounts, 'OrderClearing', 'net_balance') == 0"
				message: "OrderClearing must net to 0"
			},
		]
	}

	// 3. Refund an order back to CustomerWallet (reverses MerchantPayable + PlatformFee atomically)
	RefundOrder: {
		opcode:      21
		description: "Atomically reverses MerchantPayable + PlatformFee and refunds CustomerWallet"
		fields: {
			order_id:        { type: "string", required: true }
			customer_id:     { type: "string", required: true }
			merchant_id:     { type: "string", required: true }
			gross_refund:    { type: "uint",   required: true, min: 1 }
			merchant_refund: { type: "uint",   required: true, min: 1 }
			fee_refund:      { type: "uint",   required: true }
			fee_date:        { type: "date",   required: false }
		}
		bindings: [
			{ name: "fee_date", expr: "coalesce(fee_date, event.date)" },
		]
		pre_checks: [
			{
				name:    "refund_amounts_balance"
				expr:    "merchant_refund + fee_refund == gross_refund"
				message: "merchant_refund + fee_refund must equal gross_refund"
			},
		]
		linked: true
		transfers: [
			{
				leg:    "refund_debit_merchant"
				code:   30
				debit:  "MerchantPayable"
				credit: "OrderClearing"
				amount: "merchant_refund"
			},
			{
				leg:    "refund_debit_fee"
				code:   31
				when:   "fee_refund > 0"
				debit:  "PlatformFee"
				credit: "OrderClearing"
				amount: "fee_refund"
			},
			{
				leg:    "refund_credit_wallet"
				code:   32
				debit:  "OrderClearing"
				credit: "CustomerWallet"
				amount: "gross_refund"
			},
		]
	}

	// 4. Wire MerchantPayable out to merchant's bank (TB blocks over-payout!)
	SettleMerchant: {
		opcode:      30
		description: "Wires accrued MerchantPayable to BankMirror; TigerBeetle rejects over-payout"
		fields: {
			merchant_id: { type: "string", required: true }
			amount:      { type: "uint",   required: true, min: 1 }
			wire_ref:    { type: "string", required: true }
		}
		transfers: [
			{
				leg:    "merchant_wire_out"
				code:   40
				debit:  "MerchantPayable"
				credit: "BankMirror"
				amount: "amount"
			},
		]
	}
}

proofs: {
	P_clearing_zero: {
		scope:       "reconciliation_session"
		blocking:    true
		description: "OrderClearing transit account must always net to 0"
		assertions: [
			{
				name:    "order_clearing_zero"
				expr:    "sum_view(accounts, 'OrderClearing', 'net_balance') == 0"
				message: "OrderClearing net balance must be 0"
			},
		]
	}
}

scenarios: {
	happy_path_and_insufficient_funds_guard: {
		description: "Fund $100 -> Pay $60 ($54 merchant + $6 fee) -> Reject $50 overdraft -> Settle $54 -> Reject $1 overpay"
		steps: [
			{
				flow:     "FundWallet"
				event_id: 101
				payload: { customer_id: "alice", amount: 10000, funding_ref: "ACH-001" }
			},
			{
				flow:     "PayOrder"
				event_id: 102
				payload: {
					order_id: "ORD-1", customer_id: "alice", merchant_id: "acme",
					gross_amount: 6000, merchant_amount: 5400, fee_amount: 600, fee_date: "2026-12-25"
				}
			},
			{
				flow:     "PayOrder"
				event_id: 103
				payload: {
					order_id: "ORD-OVERDRAFT", customer_id: "alice", merchant_id: "acme",
					gross_amount: 5000, merchant_amount: 4500, fee_amount: 500, fee_date: "2026-12-25"
				}
				expect_error: "TransferExceedsCredits"
			},
			{
				flow:     "SettleMerchant"
				event_id: 104
				payload: { merchant_id: "acme", amount: 5400, wire_ref: "WIRE-001" }
			},
			{
				flow:     "SettleMerchant"
				event_id: 105
				payload: { merchant_id: "acme", amount: 1, wire_ref: "WIRE-OVERPAY" }
				expect_error: "TransferExceedsCredits"
			},
		]
		assert_accounts: [
			{ account: "CustomerWallet",  params: { customer_id: "alice" },   views: { available: 4000, deposited: 10000, spent: 6000 } },
			{ account: "MerchantPayable", params: { merchant_id: "acme" },    views: { payable: 0, earned: 5400, settled: 5400 } },
			{ account: "PlatformFee",     params: { fee_date: "2026-12-25" }, views: { net_revenue: 600 } },
			{ account: "BankMirror",      params: { merchant_id: "acme" },    views: { total_wired: 5400 } },
			{ account: "OrderClearing",   params: {},                         views: { net_balance: 0 } },
		]
	}

	order_refund_and_conservation: {
		description: "Fund $50 -> Pay $50 -> Refund $50 -> Wallet restored and MerchantPayable zeroed"
		steps: [
			{ flow: "FundWallet",  event_id: 201, payload: { customer_id: "bob", amount: 5000, funding_ref: "ACH-002" } },
			{ flow: "PayOrder",    event_id: 202, payload: { order_id: "ORD-2", customer_id: "bob", merchant_id: "shop", gross_amount: 5000, merchant_amount: 4500, fee_amount: 500, fee_date: "2026-12-25" } },
			{ flow: "RefundOrder", event_id: 203, payload: { order_id: "ORD-2", customer_id: "bob", merchant_id: "shop", gross_refund: 5000, merchant_refund: 4500, fee_refund: 500, fee_date: "2026-12-25" } },
		]
		assert_accounts: [
			{ account: "CustomerWallet",  params: { customer_id: "bob" },     views: { available: 5000 } },
			{ account: "MerchantPayable", params: { merchant_id: "shop" },    views: { payable: 0 } },
			{ account: "PlatformFee",     params: { fee_date: "2026-12-25" }, views: { net_revenue: 0 } },
			{ account: "OrderClearing",   params: {},                         views: { net_balance: 0 } },
		]
	}
}
