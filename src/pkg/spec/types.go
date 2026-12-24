// Package spec loads, validates, statically verifies, and diffs declarative
// CUE ledger specifications (#LedgerSpec).
package spec

// LedgerSpec is the decoded Go representation of a unified #LedgerSpec CUE
// domain pack. It contains zero domain-specific business logic.
type LedgerSpec struct {
	Name        string                                  `json:"name"`
	Version     string                                  `json:"version"`
	Description string                                  `json:"description,omitempty"`
	Ledgers     map[string]LedgerDef                    `json:"ledgers"`
	Tables      map[string]map[string]map[string]string `json:"tables,omitempty"` // table -> rowKey -> col -> value
	Accounts    map[string]AccountDef                   `json:"accounts"`
	Flows       map[string]FlowDef                      `json:"flows"`
	Proofs      map[string]ProofDef                     `json:"proofs,omitempty"`
	Scenarios   map[string]ScenarioDef                  `json:"scenarios,omitempty"`
}

// LedgerDef defines one TigerBeetle ledger namespace.
type LedgerDef struct {
	Code        uint32 `json:"code"`
	Unit        string `json:"unit"`
	Description string `json:"description,omitempty"`
}

// AccountDef defines one logical TigerBeetle account type, its deterministic
// key layout, TB enforcement flags, and derived read views.
type AccountDef struct {
	Code        uint16            `json:"code"`
	Prefix      string            `json:"prefix"`
	Ledger      string            `json:"ledger,omitempty"`      // static ledger name in Ledgers
	LedgerFrom  string            `json:"ledger_from,omitempty"` // dynamic field name resolving into Ledgers
	Key         []string          `json:"key"`                   // field/binding names or CEL string exprs
	Flags       []string          `json:"flags,omitempty"`
	Views       map[string]string `json:"views,omitempty"` // view name -> CEL expr over TB balance fields
	Description string            `json:"description,omitempty"`
}

// FieldDef defines one input field of a Flow event payload.
type FieldDef struct {
	Type        string              `json:"type"` // string | uint | int | bool | date | rows
	Required    bool                `json:"required,omitempty"`
	Min         *int64              `json:"min,omitempty"`
	Enum        []string            `json:"enum,omitempty"`
	InTable     string              `json:"in_table,omitempty"` // validates value is a key in LedgerSpec.Tables[InTable]
	RowFields   map[string]FieldDef `json:"row_fields,omitempty"`
	Description string              `json:"description,omitempty"`
}

// BindingDef computes a named variable via CEL before pre-checks/transfers.
type BindingDef struct {
	Name string `json:"name"`
	Expr string `json:"expr"`
}

// CheckDef defines a named boolean CEL invariant.
type CheckDef struct {
	Name    string `json:"name"`
	Expr    string `json:"expr"`
	Message string `json:"message,omitempty"`
}

// TransferDef defines one TigerBeetle transfer template inside a flow.
type TransferDef struct {
	Leg               string `json:"leg"`
	LegSuffixExpr     string `json:"leg_suffix_expr,omitempty"`
	Code              uint16 `json:"code"`
	Mode              string `json:"mode,omitempty"` // standard | pending | post_pending | void_pending
	Debit             string `json:"debit,omitempty"`
	Credit            string `json:"credit,omitempty"`
	Ledger            string `json:"ledger,omitempty"`
	LedgerFrom        string `json:"ledger_from,omitempty"`
	PendingLeg          string `json:"pending_leg,omitempty"`
	PendingEventID      string `json:"pending_event_id,omitempty"`
	PendingCorrelatedID string `json:"pending_correlated_id,omitempty"`
	Amount              string `json:"amount,omitempty"`
	When              string `json:"when,omitempty"`
	CorrelatedEventID string `json:"correlated_event_id,omitempty"`
	Linked            *bool  `json:"linked,omitempty"`
}

// ScheduleDef configures a delayed follow-up event emitted on commit (e.g. I5).
type ScheduleDef struct {
	After   string            `json:"after"` // Go time.ParseDuration string, e.g. "15m"
	Emit    string            `json:"emit"`  // target flow name
	Payload map[string]string `json:"payload"`
}

// OnCommitDef defines post-commit side-effects emitted by the executor.
type OnCommitDef struct {
	Schedule *ScheduleDef `json:"schedule,omitempty"`
}

// FlowDef defines how one business event validates and compiles to TB plans.
type FlowDef struct {
	Opcode            uint16              `json:"opcode"`
	Description       string              `json:"description,omitempty"`
	Fields            map[string]FieldDef `json:"fields"`
	Bindings          []BindingDef        `json:"bindings,omitempty"`
	PreChecks         []CheckDef          `json:"pre_checks,omitempty"`
	ForEach           string              `json:"for_each,omitempty"`
	RowBindings       []BindingDef        `json:"row_bindings,omitempty"`
	CorrelatedEventID string              `json:"correlated_event_id,omitempty"`
	Linked            bool                `json:"linked,omitempty"`
	LinkedAll         bool                `json:"linked_all,omitempty"`
	Transfers         []TransferDef       `json:"transfers"`
	PostChecks        []CheckDef          `json:"post_checks,omitempty"`
	OnCommit          *OnCommitDef        `json:"on_commit,omitempty"`
}

// ProofDef defines a reconciliation or period-close structural invariant.
type ProofDef struct {
	Scope       string     `json:"scope"`
	Blocking    bool       `json:"blocking"`
	Description string     `json:"description,omitempty"`
	Assertions  []CheckDef `json:"assertions"`
}

// ScenarioDef defines a declarative end-to-end test scenario bundled in CUE.
type ScenarioDef struct {
	Description    string             `json:"description,omitempty"`
	Steps          []ScenarioStep     `json:"steps"`
	AssertAccounts []AccountAssertion `json:"assert_accounts,omitempty"`
}

// ScenarioStep invokes one flow in a scenario.
type ScenarioStep struct {
	Flow          string         `json:"flow"`
	EventID       uint64         `json:"event_id"`
	CorrelationID uint64         `json:"correlation_id,omitempty"`
	Timestamp     string         `json:"timestamp,omitempty"`
	Payload       map[string]any `json:"payload"`
	ExpectError   string         `json:"expect_error,omitempty"`
}

// AccountAssertion asserts expected TB balances and/or derived view values.
type AccountAssertion struct {
	Account        string            `json:"account"`
	Params         map[string]string `json:"params"`
	CreditsPosted  *uint64           `json:"credits_posted,omitempty"`
	DebitsPosted   *uint64           `json:"debits_posted,omitempty"`
	CreditsPending *uint64           `json:"credits_pending,omitempty"`
	DebitsPending  *uint64           `json:"debits_pending,omitempty"`
	Views          map[string]int64  `json:"views,omitempty"`
}

// EffectiveMode returns the normalized transfer mode ("standard" if omitted).
func (t TransferDef) EffectiveMode() string {
	if t.Mode == "" {
		return "standard"
	}
	return t.Mode
}
