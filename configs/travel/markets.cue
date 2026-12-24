package travel

// Reference tables interpreted by the Core Engine via CEL lookup().
// Selling currency and default tax regime are determined strictly by the
// legal market where the booking is sold.
tables: {
	markets: {
		IN: { currency: "INR", tax_tier: "1800", tax_type: "GST" }
		US: { currency: "USD", tax_tier: "0",    tax_type: "NONE" }
		DE: { currency: "EUR", tax_tier: "1900", tax_type: "VAT" }
		FR: { currency: "EUR", tax_tier: "2000", tax_type: "VAT" }
		GB: { currency: "GBP", tax_tier: "2000", tax_type: "VAT" }
	}
}
