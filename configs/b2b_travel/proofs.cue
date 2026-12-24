package b2btravel

proofs: {
	P2_inventory_conservation: {
		scope:       "reconciliation_session"
		blocking:    true
		description: "Double-entry room conservation across all suppliers and travel agents (Invariant I8)"
		assertions: [
			{
				name:    "allotment_matches_source"
				expr:    "sum_view(accounts, 'SupplierAllotment', 'net_allotment') == sum_view(accounts, 'InventorySource', 'net_allotted')"
				message: "SUM(SupplierAllotment.net_allotment) must equal SUM(InventorySource.net_allotted)"
			},
			{
				name:    "pool_minus_agent_confirmed_equals_avail_plus_hold"
				expr:    "sum_view(accounts, 'SupplierInventory', 'available') + sum_view(accounts, 'SupplierInventory', 'on_hold') == sum_view(accounts, 'InventoryPool', 'net_pooled') - sum_view(accounts, 'AgentSupplierBookings', 'confirmed_rooms')"
				message: "Supplier operational pool must equal available + on_hold + SUM(AgentSupplierBookings.confirmed_rooms)"
			},
			{
				name:    "pending_holds_match_agent_holds"
				expr:    "sum_view(accounts, 'SupplierInventory', 'on_hold') == sum_view(accounts, 'AgentSupplierBookings', 'held_rooms')"
				message: "SUM(SupplierInventory.on_hold) must equal SUM(AgentSupplierBookings.held_rooms)"
			},
		]
	}

	P4_settlement_clearing_zero: {
		scope:       "settlement"
		blocking:    true
		description: "Every supplier settlement transit account must net to zero (Invariant I7)"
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
