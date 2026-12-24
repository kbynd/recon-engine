package travel

proofs: {
	P2_inventory_conservation: {
		scope:       "reconciliation_session"
		blocking:    true
		description: "Double-entry conservation across contractual allotment and operational inventory pools (Invariant I8)"
		assertions: [
			{
				name:    "allotment_matches_source"
				expr:    "sum_view(accounts, 'VendorAllotment', 'net_allotment') == sum_view(accounts, 'InventorySource', 'net_allotted')"
				message: "SUM(VendorAllotment.net_allotment) must equal SUM(InventorySource.net_allotted)"
			},
			{
				name:    "pool_minus_confirmed_equals_avail_plus_hold"
				expr:    "sum_view(accounts, 'VendorInventory', 'available') + sum_view(accounts, 'VendorInventory', 'on_hold') == sum_view(accounts, 'InventoryPool', 'net_pooled') - sum_view(accounts, 'InventoryTransit', 'net_confirmed')"
				message: "Operational pool balance must equal available + on_hold + net_confirmed"
			},
			{
				name:    "pending_holds_match_transit"
				expr:    "sum_view(accounts, 'VendorInventory', 'on_hold') == sum_view(accounts, 'InventoryTransit', 'total_on_hold')"
				message: "SUM(VendorInventory.on_hold) must equal InventoryTransit.credits_pending"
			},
		]
	}

	P4_settlement_clearing_zero: {
		scope:       "settlement"
		blocking:    true
		description: "Every settlement transit account must net to zero (Invariant I7)"
		assertions: [
			{
				name:    "clearing_zero"
				expr:    "sum_view(accounts, 'SettlementClearing', 'net_balance') == 0"
				message: "SettlementClearing net balance must be 0"
			},
		]
	}

	P5_gateway_transit_zero: {
		scope:       "period_close"
		blocking:    true
		description: "PaymentGatewayMirror must hold zero residual funds across all legal markets"
		assertions: [
			{
				name:    "gateway_zero"
				expr:    "sum_view(accounts, 'PaymentGatewayMirror', 'net_balance') == 0"
				message: "PaymentGatewayMirror net balance must be 0"
			},
		]
	}
}
