package travel

name:        "travel-marketplace"
version:     "2.2.0"
description: "Multi-market, cross-currency travel marketplace inventory and financial ledger"

ledgers: {
	inventory: {
		code:        1000
		unit:        "rooms"
		description: "Integer hotel room inventory namespace"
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
