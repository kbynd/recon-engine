package b2btravel

name:        "b2b-travel-marketplace"
version:     "1.0.0"
description: "Multi-agent, multi-supplier B2B travel marketplace ledger with per-agent inventory tracking, prepaid agent wallets, commission payables, supplier settlements, and cross-currency FX"

ledgers: {
	inventory: {
		code:        1000
		unit:        "rooms"
		description: "Integer hotel room-night inventory namespace across all suppliers and agents"
	}
	INR: {
		code:        700
		unit:        "paise"
		description: "Indian Rupee (1 INR = 100 paise)"
	}
	GBP: {
		code:        826
		unit:        "pence"
		description: "British Pound (1 GBP = 100 pence)"
	}
	USD: {
		code:        840
		unit:        "cents"
		description: "US Dollar (1 USD = 100 cents)"
	}
	EUR: {
		code:        978
		unit:        "cents"
		description: "Euro (1 EUR = 100 cents)"
	}
}
