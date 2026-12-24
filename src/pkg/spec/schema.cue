// Package spec defines the CUE meta-schema for declarative ledger domain packs.
// Every domain pack (e.g. configs/travel/) is unified against #LedgerSpec by
// pkg/spec.LoadDir before static graph verification and CEL rule compilation.
package spec

#Identifier: =~"^[A-Za-z][A-Za-z0-9_]*$"
#LegName:    =~"^[a-z][a-z0-9_]*$"

#AccountFlag: "debits_must_not_exceed_credits" | "credits_must_not_exceed_debits"

#FieldType: "string" | "uint" | "int" | "bool" | "date" | "rows"

#TransferMode: "standard" | "pending" | "post_pending" | "void_pending"

#ProofScope: "reconciliation_session" | "settlement" | "period_close"

#LedgerDef: {
	code:         uint32 & >0
	unit:         string & != ""
	description?: string
}

#AccountDef: {
	code:         uint16 & >0
	prefix:       string & != ""
	ledger?:      string & != ""
	ledger_from?: string & != ""
	key:          [...string]
	flags?:       [...#AccountFlag]
	views?:       [string]: string
	description?: string
}

#FieldDef: {
	type:         #FieldType
	required?:    bool | *false
	min?:         int64
	enum?:        [...string]
	in_table?:    string & != ""
	row_fields?:  [string]: #FieldDef
	description?: string
}

#BindingDef: {
	name: #Identifier
	expr: string & != ""
}

#CheckDef: {
	name:     string & != ""
	expr:     string & != ""
	message?: string
}

#TransferDef: {
	leg:                  #LegName
	leg_suffix_expr?:     string & != ""
	code:                 uint16 & >0
	mode?:                #TransferMode | *"standard"
	debit?:               #Identifier
	credit?:              #Identifier
	ledger?:              string & != ""
	ledger_from?:         string & != ""
	pending_leg?:           #LegName
	pending_event_id?:      string & != ""
	pending_correlated_id?: string & != ""
	amount?:                string & != ""
	when?:                string & != ""
	correlated_event_id?: string & != ""
	linked?:              bool
}

#ScheduleDef: {
	after:   string & != ""
	emit:    #Identifier
	payload: [string]: string
}

#OnCommitDef: {
	schedule?: #ScheduleDef
}

#FlowDef: {
	opcode:               uint16 & >0
	description?:         string
	fields:               [string]: #FieldDef
	bindings?:            [...#BindingDef]
	pre_checks?:          [...#CheckDef]
	for_each?:            string & != ""
	row_bindings?:        [...#BindingDef]
	correlated_event_id?: string & != ""
	linked?:              bool | *false
	linked_all?:          bool | *false
	transfers:            [...#TransferDef]
	post_checks?:         [...#CheckDef]
	on_commit?:           #OnCommitDef
}

#ProofDef: {
	scope:        #ProofScope
	blocking?:    bool | *true
	description?: string
	assertions:   [...#CheckDef]
}

#ScenarioStep: {
	flow:            #Identifier
	event_id:        uint64 & >0
	correlation_id?: uint64
	timestamp?:      string
	payload:         [string]: _
	expect_error?:   string
}

#AccountAssertion: {
	account:          #Identifier
	params:           [string]: string
	credits_posted?:  uint64
	debits_posted?:   uint64
	credits_pending?: uint64
	debits_pending?:  uint64
	views?:           [string]: int64
}

#ScenarioDef: {
	description?:     string
	steps:            [...#ScenarioStep]
	assert_accounts?: [...#AccountAssertion]
}

#LedgerSpec: {
	name:         string & != ""
	version:      string & != ""
	description?: string
	ledgers:      [string]: #LedgerDef
	tables?:      [string]: [string]: [string]: string
	accounts:     [#Identifier]: #AccountDef
	flows:        [#Identifier]: #FlowDef
	proofs?:      [#Identifier]: #ProofDef
	scenarios?:   [string]: #ScenarioDef
}
