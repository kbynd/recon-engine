// Package engine compiles a verified spec.LedgerSpec and CEL rules into an
// executable, domain-agnostic ledger runtime. It validates incoming event
// envelopes, evaluates pre-flight checks, compiles TigerBeetle plans via
// flows.Builder, evaluates derived account views, and verifies post-checks
// and reconciliation proofs.
package engine

import (
	"encoding/binary"
	"fmt"
	"sort"
	"strings"
	"time"

	"cel.dev/cel-go/cel"
	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
	"github.com/travel-recon/recon/pkg/flows"
	"github.com/travel-recon/recon/pkg/ids"
	"github.com/travel-recon/recon/pkg/rules"
	"github.com/travel-recon/recon/pkg/spec"
)

// EventEnvelope is the generic domain-agnostic event accepted by the engine.
type EventEnvelope struct {
	EventID       uint64         `json:"event_id"`
	CorrelationID uint64         `json:"correlation_id,omitempty"`
	EventSource   string         `json:"event_source,omitempty"`
	Flow          string         `json:"flow"`
	Timestamp     time.Time      `json:"timestamp,omitempty"`
	Payload       map[string]any `json:"payload"`
}

// ScheduledAction represents a delayed follow-up event triggered on commit
// (e.g. Invariant I5: HOLD -> 15m auto-VOID).
type ScheduledAction struct {
	After   time.Duration  `json:"after"`
	Flow    string         `json:"flow"`
	Payload map[string]any `json:"payload"`
}

// BuildResult holds the compiled TB plan and post-commit metadata for one event.
type BuildResult struct {
	FlowName   string
	Opcode     uint16
	Plan       flows.Plan
	Scheduled  *ScheduledAction
	postChecks []compiledCheck
	vars       map[string]any
}

// ProofFailure describes a failed assertion inside a proof.
type ProofFailure struct {
	Assertion string
	Message   string
}

// ProofResult is the outcome of evaluating a named spec.ProofDef.
type ProofResult struct {
	ProofName string
	Scope     string
	Blocking  bool
	Passed    bool
	Failures  []ProofFailure
}

type compiledCheck struct {
	name    string
	message string
	prg     *rules.Program
}

type compiledBinding struct {
	name string
	prg  *rules.Program
}

type compiledAccountRef struct {
	name       string
	def        spec.AccountDef
	keyProgs   []*rules.Program
	ledgerProg *rules.Program // non-nil when AccountDef.LedgerFrom != ""
	ledgerCode uint32         // non-zero when AccountDef.Ledger != ""
}

type compiledTransfer struct {
	def            spec.TransferDef
	whenPrg        *rules.Program
	amountPrg      *rules.Program
	corrIDPrg      *rules.Program
	pendingIDPrg   *rules.Program
	pendingCorrPrg *rules.Program
	legSuffixPrg   *rules.Program
	debitRef       *compiledAccountRef
	creditRef      *compiledAccountRef
	ledgerProg     *rules.Program // for post_pending/void_pending dynamic ledger
	ledgerCode     uint32         // for post_pending/void_pending static ledger
}

type compiledSchedule struct {
	after       time.Duration
	emit        string
	payloadExpr map[string]*rules.Program
}

type compiledFlow struct {
	name              string
	def               spec.FlowDef
	bindings          []compiledBinding
	preChecks         []compiledCheck
	rowBindings       []compiledBinding
	corrIDPrg         *rules.Program
	transfers         []compiledTransfer
	postChecks        []compiledCheck
	postCheckAccounts map[string]struct{} // nil = inspect all touched accounts
	schedule          *compiledSchedule
}

type compiledAccount struct {
	name  string
	def   spec.AccountDef
	views map[string]*rules.Program
}

type compiledProof struct {
	name       string
	def        spec.ProofDef
	assertions []compiledCheck
}

// Engine is an immutable, concurrency-safe compiled ledger specification.
type Engine struct {
	tenantID string // optional; when non-empty, namespaces all TB account & transfer IDs
	spec     *spec.LedgerSpec
	accounts map[string]*compiledAccount
	flows    map[string]*compiledFlow
	proofs   map[string]*compiledProof
}

// Spec returns the underlying verified LedgerSpec.
func (e *Engine) Spec() *spec.LedgerSpec { return e.spec }

// TenantID returns the tenant namespace (empty for standalone/unscoped engines).
func (e *Engine) TenantID() string { return e.tenantID }

// Compile verifies s and compiles all CEL expressions (views, bindings,
// pre-checks, account keys, transfer amounts, post-checks, schedules, proofs).
// Any expression syntax or type error fails fast at load time.
func Compile(s *spec.LedgerSpec) (*Engine, error) {
	return CompileForTenant("", s)
}

// CompileForTenant compiles s scoped to tenantID. When tenantID is non-empty,
// every derived TigerBeetle account ID and transfer ID is cryptographically
// namespaced to that tenant so multiple tenants can safely share one TB cluster.
func CompileForTenant(tenantID string, s *spec.LedgerSpec) (*Engine, error) {
	if err := spec.Verify(s); err != nil {
		return nil, err
	}

	eng := &Engine{
		tenantID: tenantID,
		spec:     s,
		accounts: make(map[string]*compiledAccount, len(s.Accounts)),
		flows:    make(map[string]*compiledFlow, len(s.Flows)),
		proofs:   make(map[string]*compiledProof, len(s.Proofs)),
	}

	// 1. Compile account derived views.
	vEnv, err := rules.ViewEnv()
	if err != nil {
		return nil, fmt.Errorf("engine: build view env: %w", err)
	}
	for accName, accDef := range s.Accounts {
		ca := &compiledAccount{
			name:  accName,
			def:   accDef,
			views: make(map[string]*rules.Program, len(accDef.Views)),
		}
		for viewName, expr := range accDef.Views {
			prg, err := rules.Compile(vEnv, expr, cel.IntType)
			if err != nil {
				return nil, fmt.Errorf("engine: account %q view %q: %w", accName, viewName, err)
			}
			ca.views[viewName] = prg
		}
		eng.accounts[accName] = ca
	}

	// 2. Compile flows.
	for flowName, flowDef := range s.Flows {
		cf, err := compileFlow(s, flowName, flowDef)
		if err != nil {
			return nil, fmt.Errorf("engine: flow %q: %w", flowName, err)
		}
		eng.flows[flowName] = cf
	}

	// 3. Compile proofs.
	pEnv, err := rules.NewEnvBuilder().WithBalanceFunctions().Build()
	if err != nil {
		return nil, fmt.Errorf("engine: build proof env: %w", err)
	}
	for proofName, proofDef := range s.Proofs {
		cp := &compiledProof{
			name:       proofName,
			def:        proofDef,
			assertions: make([]compiledCheck, 0, len(proofDef.Assertions)),
		}
		for _, a := range proofDef.Assertions {
			prg, err := rules.Compile(pEnv, a.Expr, cel.BoolType)
			if err != nil {
				return nil, fmt.Errorf("engine: proof %q assertion %q: %w", proofName, a.Name, err)
			}
			cp.assertions = append(cp.assertions, compiledCheck{
				name:    a.Name,
				message: a.Message,
				prg:     prg,
			})
		}
		eng.proofs[proofName] = cp
	}

	return eng, nil
}

func compileFlow(s *spec.LedgerSpec, flowName string, f spec.FlowDef) (*compiledFlow, error) {
	cf := &compiledFlow{name: flowName, def: f}

	// Base env: event metadata + reference tables + declared fields.
	eb := rules.NewEnvBuilder().
		WithTables(s.Tables).
		Var("event", cel.MapType(cel.StringType, cel.DynType))

	fieldNames := make([]string, 0, len(f.Fields))
	for k := range f.Fields {
		fieldNames = append(fieldNames, k)
	}
	sort.Strings(fieldNames)
	for _, fn := range fieldNames {
		ct, err := rules.FieldCELType(f.Fields[fn].Type)
		if err != nil {
			return nil, fmt.Errorf("field %q: %w", fn, err)
		}
		eb.Var(fn, ct)
	}

	// Compile flow-level bindings sequentially so later bindings see earlier ones.
	for _, b := range f.Bindings {
		env, err := eb.Build()
		if err != nil {
			return nil, fmt.Errorf("binding %q env: %w", b.Name, err)
		}
		prg, err := rules.Compile(env, b.Expr, nil)
		if err != nil {
			return nil, fmt.Errorf("binding %q: %w", b.Name, err)
		}
		cf.bindings = append(cf.bindings, compiledBinding{name: b.Name, prg: prg})
		eb.Var(b.Name, prg.OutputType())
	}

	flowEnv, err := eb.Build()
	if err != nil {
		return nil, fmt.Errorf("flow env: %w", err)
	}

	// Compile pre-checks.
	for _, chk := range f.PreChecks {
		prg, err := rules.Compile(flowEnv, chk.Expr, cel.BoolType)
		if err != nil {
			return nil, fmt.Errorf("pre_check %q: %w", chk.Name, err)
		}
		cf.preChecks = append(cf.preChecks, compiledCheck{
			name:    chk.Name,
			message: chk.Message,
			prg:     prg,
		})
	}

	// Build transfer env (adds `row` + `row_bindings` if for_each is set).
	trEB := eb.Clone()
	if f.ForEach != "" {
		trEB.Var("row", cel.MapType(cel.StringType, cel.DynType))
		for _, rb := range f.RowBindings {
			env, err := trEB.Build()
			if err != nil {
				return nil, fmt.Errorf("row_binding %q env: %w", rb.Name, err)
			}
			prg, err := rules.Compile(env, rb.Expr, nil)
			if err != nil {
				return nil, fmt.Errorf("row_binding %q: %w", rb.Name, err)
			}
			cf.rowBindings = append(cf.rowBindings, compiledBinding{name: rb.Name, prg: prg})
			trEB.Var(rb.Name, prg.OutputType())
		}
	}
	trEnv, err := trEB.Build()
	if err != nil {
		return nil, fmt.Errorf("transfer env: %w", err)
	}

	if f.CorrelatedEventID != "" {
		prg, err := rules.Compile(trEnv, f.CorrelatedEventID, cel.IntType)
		if err != nil {
			return nil, fmt.Errorf("correlated_event_id: %w", err)
		}
		cf.corrIDPrg = prg
	}

	// Compile transfers and all referenced account key expressions.
	for idx, tr := range f.Transfers {
		ct := compiledTransfer{def: tr}
		if tr.When != "" {
			prg, err := rules.Compile(trEnv, tr.When, cel.BoolType)
			if err != nil {
				return nil, fmt.Errorf("transfer[%d] (%s) when: %w", idx, tr.Leg, err)
			}
			ct.whenPrg = prg
		}
		if tr.Amount != "" {
			prg, err := rules.Compile(trEnv, tr.Amount, cel.IntType)
			if err != nil {
				return nil, fmt.Errorf("transfer[%d] (%s) amount: %w", idx, tr.Leg, err)
			}
			ct.amountPrg = prg
		}
		if tr.CorrelatedEventID != "" {
			prg, err := rules.Compile(trEnv, tr.CorrelatedEventID, cel.IntType)
			if err != nil {
				return nil, fmt.Errorf("transfer[%d] (%s) correlated_event_id: %w", idx, tr.Leg, err)
			}
			ct.corrIDPrg = prg
		}
		if tr.LegSuffixExpr != "" {
			prg, err := rules.Compile(trEnv, tr.LegSuffixExpr, cel.StringType)
			if err != nil {
				return nil, fmt.Errorf("transfer[%d] (%s) leg_suffix_expr: %w", idx, tr.Leg, err)
			}
			ct.legSuffixPrg = prg
		}

		mode := tr.EffectiveMode()
		switch mode {
		case "standard", "pending":
			dRef, err := compileAccountRef(s, trEnv, tr.Debit)
			if err != nil {
				return nil, fmt.Errorf("transfer[%d] (%s) debit %q: %w", idx, tr.Leg, tr.Debit, err)
			}
			cRef, err := compileAccountRef(s, trEnv, tr.Credit)
			if err != nil {
				return nil, fmt.Errorf("transfer[%d] (%s) credit %q: %w", idx, tr.Leg, tr.Credit, err)
			}
			ct.debitRef = dRef
			ct.creditRef = cRef
		case "post_pending", "void_pending":
			prg, err := rules.Compile(trEnv, tr.PendingEventID, cel.IntType)
			if err != nil {
				return nil, fmt.Errorf("transfer[%d] (%s) pending_event_id: %w", idx, tr.Leg, err)
			}
			ct.pendingIDPrg = prg
			if tr.PendingCorrelatedID != "" {
				pcPrg, err := rules.Compile(trEnv, tr.PendingCorrelatedID, cel.IntType)
				if err != nil {
					return nil, fmt.Errorf("transfer[%d] (%s) pending_correlated_id: %w", idx, tr.Leg, err)
				}
				ct.pendingCorrPrg = pcPrg
			}
			if tr.Ledger != "" {
				ct.ledgerCode = s.Ledgers[tr.Ledger].Code
			} else {
				lprg, err := rules.Compile(trEnv, tr.LedgerFrom, cel.StringType)
				if err != nil {
					return nil, fmt.Errorf("transfer[%d] (%s) ledger_from %q: %w", idx, tr.Leg, tr.LedgerFrom, err)
				}
				ct.ledgerProg = lprg
			}
		}

		cf.transfers = append(cf.transfers, ct)
	}

	// Compile post-checks (have access to flow vars + accounts balances).
	if len(f.PostChecks) > 0 {
		postEnv, err := eb.Clone().WithBalanceFunctions().Build()
		if err != nil {
			return nil, fmt.Errorf("post_checks env: %w", err)
		}
		for _, chk := range f.PostChecks {
			prg, err := rules.Compile(postEnv, chk.Expr, cel.BoolType)
			if err != nil {
				return nil, fmt.Errorf("post_check %q: %w", chk.Name, err)
			}
			cf.postChecks = append(cf.postChecks, compiledCheck{
				name:    chk.Name,
				message: chk.Message,
				prg:     prg,
			})
		}
		cf.postCheckAccounts = extractPostCheckAccounts(f.PostChecks, s.Accounts)
	}

	// Compile on_commit.schedule if configured.
	if f.OnCommit != nil && f.OnCommit.Schedule != nil {
		sc := f.OnCommit.Schedule
		dur, err := time.ParseDuration(sc.After)
		if err != nil {
			return nil, fmt.Errorf("schedule duration: %w", err)
		}
		cs := &compiledSchedule{
			after:       dur,
			emit:        sc.Emit,
			payloadExpr: make(map[string]*rules.Program, len(sc.Payload)),
		}
		for k, expr := range sc.Payload {
			prg, err := rules.Compile(flowEnv, expr, nil)
			if err != nil {
				return nil, fmt.Errorf("schedule payload %q: %w", k, err)
			}
			cs.payloadExpr[k] = prg
		}
		cf.schedule = cs
	}

	return cf, nil
}

// PostCheckAccounts returns the set of account names referenced by flowName's
// post_checks, or nil if all touched accounts must be inspected.
func (e *Engine) PostCheckAccounts(flowName string) map[string]struct{} {
	cf, ok := e.flows[flowName]
	if !ok {
		return nil
	}
	return cf.postCheckAccounts
}

func extractPostCheckAccounts(checks []spec.CheckDef, allAccounts map[string]spec.AccountDef) map[string]struct{} {
	needed := make(map[string]struct{})
	for _, chk := range checks {
		matchedAny := false
		for accName := range allAccounts {
			if strings.Contains(chk.Expr, "'"+accName+"'") || strings.Contains(chk.Expr, `"`+accName+`"`) {
				needed[accName] = struct{}{}
				matchedAny = true
			}
		}
		if !matchedAny && strings.Contains(chk.Expr, "accounts") {
			// Dynamic/unrecognized accounts expression: safely fall back to all accounts.
			return nil
		}
	}
	return needed
}

func compileAccountRef(s *spec.LedgerSpec, env *cel.Env, accountName string) (*compiledAccountRef, error) {
	accDef := s.Accounts[accountName]
	ref := &compiledAccountRef{
		name:     accountName,
		def:      accDef,
		keyProgs: make([]*rules.Program, 0, len(accDef.Key)),
	}
	for _, keyExpr := range accDef.Key {
		prg, err := rules.Compile(env, keyExpr, cel.StringType)
		if err != nil {
			return nil, fmt.Errorf("key expr %q: %w", keyExpr, err)
		}
		ref.keyProgs = append(ref.keyProgs, prg)
	}
	if accDef.Ledger != "" {
		ref.ledgerCode = s.Ledgers[accDef.Ledger].Code
	} else {
		lprg, err := rules.Compile(env, accDef.LedgerFrom, cel.StringType)
		if err != nil {
			return nil, fmt.Errorf("ledger_from %q: %w", accDef.LedgerFrom, err)
		}
		ref.ledgerProg = lprg
	}
	return ref, nil
}

// Build validates env against its flow schema, evaluates bindings & pre-checks,
// and compiles a TigerBeetle Plan via flows.Builder.
func (e *Engine) Build(env EventEnvelope) (*BuildResult, error) {
	if env.EventID == 0 {
		return nil, fmt.Errorf("engine: event_id must be non-zero")
	}
	cf, ok := e.flows[env.Flow]
	if !ok {
		return nil, fmt.Errorf("engine: unknown flow %q", env.Flow)
	}
	if env.CorrelationID == 0 {
		env.CorrelationID = env.EventID
	}
	if env.EventSource == "" {
		env.EventSource = "engine"
	}
	if env.Timestamp.IsZero() {
		env.Timestamp = time.Now().UTC()
	}

	// Validate and coerce payload fields.
	vars, err := validateAndCoercePayload(cf.name, cf.def.Fields, env.Payload, e.spec.Tables)
	if err != nil {
		return nil, err
	}
	vars["event"] = map[string]any{
		"id":             int64(env.EventID),
		"correlation_id": int64(env.CorrelationID),
		"source":         env.EventSource,
		"date":           env.Timestamp.UTC().Format("2006-01-02"),
		"timestamp":      env.Timestamp.UTC().Format(time.RFC3339),
	}

	// Evaluate flow-level bindings.
	for _, b := range cf.bindings {
		val, err := b.prg.Eval(vars)
		if err != nil {
			return nil, fmt.Errorf("flow %q binding %q: %w", cf.name, b.name, err)
		}
		vars[b.name] = val
	}

	// Evaluate pre-checks (e.g. P3).
	for _, chk := range cf.preChecks {
		ok, err := chk.prg.EvalBool(vars)
		if err != nil {
			return nil, fmt.Errorf("flow %q pre_check %q: %w", cf.name, chk.name, err)
		}
		if !ok {
			msg := chk.message
			if msg == "" {
				msg = chk.prg.Expr()
			}
			return nil, fmt.Errorf("flow %q pre_check %q failed: %s", cf.name, chk.name, msg)
		}
	}

	builder := flows.NewBuilder(env.EventID, 0)

	// Build iteration contexts: 1 iteration for normal flows, N for for_each flows.
	var iterScopes []map[string]any
	if cf.def.ForEach != "" {
		rawRows, _ := vars[cf.def.ForEach].([]map[string]any)
		if len(rawRows) == 0 {
			return nil, fmt.Errorf("flow %q: for_each field %q must contain at least one row", cf.name, cf.def.ForEach)
		}
		iterScopes = make([]map[string]any, 0, len(rawRows))
		for i, row := range rawRows {
			scope := copyMap(vars)
			scope["row"] = row
			for _, rb := range cf.rowBindings {
				val, err := rb.prg.Eval(scope)
				if err != nil {
					return nil, fmt.Errorf("flow %q row[%d] binding %q: %w", cf.name, i, rb.name, err)
				}
				scope[rb.name] = val
			}
			iterScopes = append(iterScopes, scope)
		}
	} else {
		iterScopes = []map[string]any{vars}
	}

	// Emit transfers for each iteration.
	for iterIdx, scope := range iterScopes {
		defaultCorr := uint64(0)
		if cf.corrIDPrg != nil {
			c, err := cf.corrIDPrg.EvalUint64(scope)
			if err != nil {
				return nil, fmt.Errorf("flow %q iter[%d] correlated_event_id: %w", cf.name, iterIdx, err)
			}
			defaultCorr = c
		}

		// Filter active transfers via `when` so flow.Linked correctly terminates on the last active leg.
		active := make([]compiledTransfer, 0, len(cf.transfers))
		for _, ct := range cf.transfers {
			if ct.whenPrg != nil {
				ok, err := ct.whenPrg.EvalBool(scope)
				if err != nil {
					return nil, fmt.Errorf("flow %q transfer %q when: %w", cf.name, ct.def.Leg, err)
				}
				if !ok {
					continue
				}
			}
			active = append(active, ct)
		}

		for i, ct := range active {
			leg := ct.def.Leg
			if ct.legSuffixPrg != nil {
				sfx, err := ct.legSuffixPrg.EvalString(scope)
				if err != nil {
					return nil, fmt.Errorf("flow %q transfer %q leg_suffix_expr: %w", cf.name, ct.def.Leg, err)
				}
				leg += sfx
			}
			scopedLeg := e.scopeLeg(leg)

			corrID := defaultCorr
			if ct.corrIDPrg != nil {
				c, err := ct.corrIDPrg.EvalUint64(scope)
				if err != nil {
					return nil, fmt.Errorf("flow %q transfer %q correlated_event_id: %w", cf.name, leg, err)
				}
				corrID = c
			}

			var amount uint64
			if ct.amountPrg != nil {
				a, err := ct.amountPrg.EvalUint64(scope)
				if err != nil {
					return nil, fmt.Errorf("flow %q transfer %q amount: %w", cf.name, leg, err)
				}
				amount = a
			}

			isLinked := false
			if ct.def.Linked != nil {
				isLinked = *ct.def.Linked
			} else if cf.def.Linked && i < len(active)-1 {
				isLinked = true
			}

			mode := ct.def.EffectiveMode()
			switch mode {
			case "standard":
				dAcc, dLedger, err := e.declareAccount(builder, ct.debitRef, scope)
				if err != nil {
					return nil, fmt.Errorf("flow %q transfer %q debit: %w", cf.name, leg, err)
				}
				cAcc, cLedger, err := e.declareAccount(builder, ct.creditRef, scope)
				if err != nil {
					return nil, fmt.Errorf("flow %q transfer %q credit: %w", cf.name, leg, err)
				}
				if dLedger != cLedger {
					return nil, fmt.Errorf("flow %q transfer %q: runtime ledger mismatch (debit ledger=%d, credit ledger=%d)", cf.name, leg, dLedger, cLedger)
				}
				var trRef *flows.TransferRef
				if isLinked {
					trRef = builder.LinkedTransfer(scopedLeg, corrID)
				} else {
					trRef = builder.Transfer(scopedLeg, corrID)
				}
				trRef.Debit(dAcc).Credit(cAcc).Amount(amount).Code(ct.def.Code)

			case "pending":
				dAcc, dLedger, err := e.declareAccount(builder, ct.debitRef, scope)
				if err != nil {
					return nil, fmt.Errorf("flow %q transfer %q debit: %w", cf.name, leg, err)
				}
				cAcc, cLedger, err := e.declareAccount(builder, ct.creditRef, scope)
				if err != nil {
					return nil, fmt.Errorf("flow %q transfer %q credit: %w", cf.name, leg, err)
				}
				if dLedger != cLedger {
					return nil, fmt.Errorf("flow %q transfer %q: runtime ledger mismatch (debit ledger=%d, credit ledger=%d)", cf.name, leg, dLedger, cLedger)
				}
				trRef := builder.PendingTransfer(scopedLeg, corrID).Debit(dAcc).Credit(cAcc).Amount(amount).Code(ct.def.Code)
				if isLinked {
					trRef.SetLinked(true)
				}

			case "post_pending":
				pendingEvID, err := ct.pendingIDPrg.EvalUint64(scope)
				if err != nil {
					return nil, fmt.Errorf("flow %q transfer %q pending_event_id: %w", cf.name, leg, err)
				}
				var pCorr uint64
				if ct.pendingCorrPrg != nil {
					pCorr, err = ct.pendingCorrPrg.EvalUint64(scope)
					if err != nil {
						return nil, fmt.Errorf("flow %q transfer %q pending_correlated_id: %w", cf.name, leg, err)
					}
				}
				ledgerCode, err := e.resolveTransferLedger(ct, scope)
				if err != nil {
					return nil, fmt.Errorf("flow %q transfer %q ledger: %w", cf.name, leg, err)
				}
				trRef := builder.PostTransfer(scopedLeg, e.scopeLeg(ct.def.PendingLeg), pendingEvID, pCorr).
					Amount(amount).Code(ct.def.Code).Ledger(ledgerCode)
				if isLinked {
					trRef.SetLinked(true)
				}

			case "void_pending":
				pendingEvID, err := ct.pendingIDPrg.EvalUint64(scope)
				if err != nil {
					return nil, fmt.Errorf("flow %q transfer %q pending_event_id: %w", cf.name, leg, err)
				}
				var pCorr uint64
				if ct.pendingCorrPrg != nil {
					pCorr, err = ct.pendingCorrPrg.EvalUint64(scope)
					if err != nil {
						return nil, fmt.Errorf("flow %q transfer %q pending_correlated_id: %w", cf.name, leg, err)
					}
				}
				ledgerCode, err := e.resolveTransferLedger(ct, scope)
				if err != nil {
					return nil, fmt.Errorf("flow %q transfer %q ledger: %w", cf.name, leg, err)
				}
				trRef := builder.VoidTransfer(scopedLeg, e.scopeLeg(ct.def.PendingLeg), pendingEvID, pCorr).
					Code(ct.def.Code).Ledger(ledgerCode)
				if isLinked {
					trRef.SetLinked(true)
				}
			}
		}
	}

	// Build scheduled action if declared (I5).
	var sched *ScheduledAction
	if cf.schedule != nil {
		payload := make(map[string]any, len(cf.schedule.payloadExpr))
		for k, prg := range cf.schedule.payloadExpr {
			val, err := prg.Eval(vars)
			if err != nil {
				return nil, fmt.Errorf("flow %q schedule payload %q: %w", cf.name, k, err)
			}
			payload[k] = val
		}
		sched = &ScheduledAction{
			After:   cf.schedule.after,
			Flow:    cf.schedule.emit,
			Payload: payload,
		}
	}

	plan := builder.Build()
	// linked_all links every transfer emitted across all for_each iterations into
	// a single atomic TigerBeetle chain (terminating on the last transfer).
	if cf.def.LinkedAll && len(plan.Transfers) > 1 {
		for i := range plan.Transfers {
			tf := plan.Transfers[i].TransferFlags()
			tf.Linked = i < len(plan.Transfers)-1
			plan.Transfers[i].Flags = tf.ToUint16()
		}
	}

	return &BuildResult{
		FlowName:   cf.name,
		Opcode:     cf.def.Opcode,
		Plan:       plan,
		Scheduled:  sched,
		postChecks: cf.postChecks,
		vars:       vars,
	}, nil
}

func (e *Engine) scopeLeg(leg string) string {
	if e.tenantID == "" {
		return leg
	}
	return e.tenantID + ":" + leg
}

func (e *Engine) declareAccount(b *flows.Builder, ref *compiledAccountRef, scope map[string]any) (*flows.AccountRef, uint32, error) {
	keyParts := make([]string, 0, 2+len(ref.keyProgs))
	if e.tenantID != "" {
		keyParts = append(keyParts, "tenant:"+e.tenantID)
	}
	keyParts = append(keyParts, ref.def.Prefix)
	for i, kp := range ref.keyProgs {
		s, err := kp.EvalString(scope)
		if err != nil {
			return nil, 0, fmt.Errorf("account %q key[%d]: %w", ref.name, i, err)
		}
		if s == "" {
			return nil, 0, fmt.Errorf("account %q key[%d] (%s) resolved to empty string", ref.name, i, ref.def.Key[i])
		}
		keyParts = append(keyParts, s)
	}

	ledgerCode := ref.ledgerCode
	if ref.ledgerProg != nil {
		lname, err := ref.ledgerProg.EvalString(scope)
		if err != nil {
			return nil, 0, fmt.Errorf("account %q ledger_from: %w", ref.name, err)
		}
		ldef, ok := e.spec.Ledgers[lname]
		if !ok {
			return nil, 0, fmt.Errorf("account %q: unknown runtime ledger %q", ref.name, lname)
		}
		ledgerCode = ldef.Code
	}

	accRef := b.Account(keyParts...).Name(ref.name).Code(ref.def.Code).Ledger(ledgerCode)
	for _, fl := range ref.def.Flags {
		switch fl {
		case "debits_must_not_exceed_credits":
			accRef.DebitsMustNotExceedCredits()
		case "credits_must_not_exceed_debits":
			accRef.CreditsMustNotExceedDebits()
		}
	}
	return accRef, ledgerCode, nil
}

func (e *Engine) resolveTransferLedger(ct compiledTransfer, scope map[string]any) (uint32, error) {
	if ct.ledgerProg == nil {
		return ct.ledgerCode, nil
	}
	lname, err := ct.ledgerProg.EvalString(scope)
	if err != nil {
		return 0, err
	}
	ldef, ok := e.spec.Ledgers[lname]
	if !ok {
		return 0, fmt.Errorf("unknown runtime ledger %q", lname)
	}
	return ldef.Code, nil
}

// DeriveAccount derives the AccountMeta (TB ID, Code, Ledger, KeyParts) for a
// named account using explicit string parameters (for reads, queries, and tests).
func (e *Engine) DeriveAccount(accountName string, params map[string]string) (flows.AccountMeta, error) {
	ca, ok := e.accounts[accountName]
	if !ok {
		return flows.AccountMeta{}, fmt.Errorf("engine: unknown account %q", accountName)
	}
	keyParts := make([]string, 0, 2+len(ca.def.Key))
	if e.tenantID != "" {
		keyParts = append(keyParts, "tenant:"+e.tenantID)
	}
	keyParts = append(keyParts, ca.def.Prefix)
	for _, k := range ca.def.Key {
		v, ok := params[k]
		if !ok || v == "" {
			return flows.AccountMeta{}, fmt.Errorf("engine: account %q missing key param %q", accountName, k)
		}
		keyParts = append(keyParts, v)
	}
	var ledgerCode uint32
	if ca.def.Ledger != "" {
		ledgerCode = e.spec.Ledgers[ca.def.Ledger].Code
	} else {
		lname, ok := params[ca.def.LedgerFrom]
		if !ok || lname == "" {
			return flows.AccountMeta{}, fmt.Errorf("engine: account %q missing ledger param %q", accountName, ca.def.LedgerFrom)
		}
		ldef, ok := e.spec.Ledgers[lname]
		if !ok {
			return flows.AccountMeta{}, fmt.Errorf("engine: account %q unknown ledger %q", accountName, lname)
		}
		ledgerCode = ldef.Code
	}
	return flows.AccountMeta{
		ID:       ids.DeriveAccountID(keyParts...),
		Name:     accountName,
		Code:     ca.def.Code,
		Ledger:   ledgerCode,
		KeyParts: keyParts,
	}, nil
}

// EvaluateViews computes all raw TB balance fields plus CUE-defined views for
// a TigerBeetle account.
func (e *Engine) EvaluateViews(accountName string, acc types.Account) (map[string]int64, error) {
	ca, ok := e.accounts[accountName]
	if !ok {
		return nil, fmt.Errorf("engine: unknown account %q", accountName)
	}
	cp := int64(u128Lo(acc.CreditsPosted))
	dp := int64(u128Lo(acc.DebitsPosted))
	cpend := int64(u128Lo(acc.CreditsPending))
	dpend := int64(u128Lo(acc.DebitsPending))

	celVars := map[string]any{
		"credits_posted":  cp,
		"debits_posted":   dp,
		"credits_pending": cpend,
		"debits_pending":  dpend,
	}
	out := map[string]int64{
		"credits_posted":  cp,
		"debits_posted":   dp,
		"credits_pending": cpend,
		"debits_pending":  dpend,
	}
	for viewName, prg := range ca.views {
		v, err := prg.EvalInt64(celVars)
		if err != nil {
			return nil, fmt.Errorf("engine: account %q view %q: %w", accountName, viewName, err)
		}
		out[viewName] = v
	}
	return out, nil
}

// EvaluatePostChecks evaluates a BuildResult's post_checks against the latest
// queried account balances (map[AccountName][]map[fieldOrView]int64).
func (e *Engine) EvaluatePostChecks(res *BuildResult, balances map[string][]map[string]int64) error {
	if len(res.postChecks) == 0 {
		return nil
	}
	scope := copyMap(res.vars)
	scope["accounts"] = balances
	for _, chk := range res.postChecks {
		ok, err := chk.prg.EvalBool(scope)
		if err != nil {
			return fmt.Errorf("flow %q post_check %q: %w", res.FlowName, chk.name, err)
		}
		if !ok {
			msg := chk.message
			if msg == "" {
				msg = chk.prg.Expr()
			}
			return fmt.Errorf("flow %q post_check %q failed: %s", res.FlowName, chk.name, msg)
		}
	}
	return nil
}

// ProofAccounts returns the sorted list of account names referenced by all
// proofs matching scope ("all" or a specific scope), or nil if any proof
// dynamically inspects all accounts (requiring a full scan).
func (e *Engine) ProofAccounts(scope string) []string {
	needed := make(map[string]struct{})
	for _, cp := range e.proofs {
		if scope != "all" && cp.def.Scope != scope {
			continue
		}
		for _, a := range cp.def.Assertions {
			matchedAny := false
			for accName := range e.spec.Accounts {
				if strings.Contains(a.Expr, "'"+accName+"'") || strings.Contains(a.Expr, `"`+accName+`"`) {
					needed[accName] = struct{}{}
					matchedAny = true
				}
			}
			if !matchedAny && strings.Contains(a.Expr, "accounts") {
				return nil
			}
		}
	}
	out := make([]string, 0, len(needed))
	for name := range needed {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// EvaluateProof evaluates a named ProofDef against the supplied account balance
// snapshots (map[AccountName][]map[fieldOrView]int64).
func (e *Engine) EvaluateProof(proofName string, balances map[string][]map[string]int64) (*ProofResult, error) {
	cp, ok := e.proofs[proofName]
	if !ok {
		return nil, fmt.Errorf("engine: unknown proof %q", proofName)
	}
	res := &ProofResult{
		ProofName: proofName,
		Scope:     cp.def.Scope,
		Blocking:  cp.def.Blocking,
		Passed:    true,
	}
	vars := map[string]any{"accounts": balances}
	for _, a := range cp.assertions {
		ok, err := a.prg.EvalBool(vars)
		if err != nil {
			return nil, fmt.Errorf("proof %q assertion %q: %w", proofName, a.name, err)
		}
		if !ok {
			res.Passed = false
			msg := a.message
			if msg == "" {
				msg = a.prg.Expr()
			}
			res.Failures = append(res.Failures, ProofFailure{Assertion: a.name, Message: msg})
		}
	}
	return res, nil
}

// --- Payload validation & coercion ---

func validateAndCoercePayload(flowName string, fields map[string]spec.FieldDef, payload map[string]any, tables map[string]map[string]map[string]string) (map[string]any, error) {
	out := make(map[string]any, len(fields))
	for name, fd := range fields {
		raw, exists := payload[name]
		if !exists || raw == nil {
			if fd.Required {
				return nil, fmt.Errorf("flow %q: missing required field %q", flowName, name)
			}
			out[name] = zeroForType(fd.Type)
			continue
		}
		val, err := coerceField(flowName, name, fd, raw, tables)
		if err != nil {
			return nil, err
		}
		out[name] = val
	}
	return out, nil
}

func coerceField(flowName, fieldName string, fd spec.FieldDef, raw any, tables map[string]map[string]map[string]string) (any, error) {
	switch fd.Type {
	case "string":
		s, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("flow %q field %q: expected string, got %T", flowName, fieldName, raw)
		}
		if fd.Required && s == "" {
			return nil, fmt.Errorf("flow %q field %q: must not be empty", flowName, fieldName)
		}
		if len(fd.Enum) > 0 && s != "" && !contains(fd.Enum, s) {
			return nil, fmt.Errorf("flow %q field %q: value %q not in enum %v", flowName, fieldName, s, fd.Enum)
		}
		if fd.InTable != "" && s != "" {
			if _, ok := tables[fd.InTable][s]; !ok {
				return nil, fmt.Errorf("flow %q field %q: value %q not found in table %q", flowName, fieldName, s, fd.InTable)
			}
		}
		return s, nil

	case "date":
		s, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("flow %q field %q: expected date string, got %T", flowName, fieldName, raw)
		}
		if s == "" {
			if fd.Required {
				return nil, fmt.Errorf("flow %q field %q: date must not be empty", flowName, fieldName)
			}
			return "", nil
		}
		if _, err := time.Parse("2006-01-02", s); err != nil {
			return nil, fmt.Errorf("flow %q field %q: invalid ISO date %q (want YYYY-MM-DD)", flowName, fieldName, s)
		}
		return s, nil

	case "uint", "int":
		n, err := toInt64(raw)
		if err != nil {
			return nil, fmt.Errorf("flow %q field %q: %w", flowName, fieldName, err)
		}
		if fd.Type == "uint" && n < 0 {
			return nil, fmt.Errorf("flow %q field %q: uint must be >= 0, got %d", flowName, fieldName, n)
		}
		if fd.Min != nil && n < *fd.Min {
			return nil, fmt.Errorf("flow %q field %q: value %d < min %d", flowName, fieldName, n, *fd.Min)
		}
		return n, nil

	case "bool":
		b, ok := raw.(bool)
		if !ok {
			return nil, fmt.Errorf("flow %q field %q: expected bool, got %T", flowName, fieldName, raw)
		}
		return b, nil

	case "rows":
		list, err := toRowSlice(raw)
		if err != nil {
			return nil, fmt.Errorf("flow %q field %q: %w", flowName, fieldName, err)
		}
		if fd.Required && len(list) == 0 {
			return nil, fmt.Errorf("flow %q field %q: must contain at least one row", flowName, fieldName)
		}
		coerced := make([]map[string]any, 0, len(list))
		for i, row := range list {
			cr, err := validateAndCoercePayload(fmt.Sprintf("%s.%s[%d]", flowName, fieldName, i), fd.RowFields, row, tables)
			if err != nil {
				return nil, err
			}
			coerced = append(coerced, cr)
		}
		return coerced, nil

	default:
		return nil, fmt.Errorf("flow %q field %q: unsupported type %q", flowName, fieldName, fd.Type)
	}
}

func toInt64(raw any) (int64, error) {
	switch v := raw.(type) {
	case int:
		return int64(v), nil
	case int64:
		return v, nil
	case int32:
		return int64(v), nil
	case uint:
		return int64(v), nil
	case uint64:
		return int64(v), nil
	case uint32:
		return int64(v), nil
	case float64:
		// JSON decoding into map[string]any yields float64 for numbers.
		if float64(int64(v)) != v {
			return 0, fmt.Errorf("expected integer, got non-integer float %v", v)
		}
		return int64(v), nil
	default:
		return 0, fmt.Errorf("expected integer, got %T", raw)
	}
}

func toRowSlice(raw any) ([]map[string]any, error) {
	switch v := raw.(type) {
	case []map[string]any:
		return v, nil
	case []any:
		out := make([]map[string]any, 0, len(v))
		for i, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("row[%d] expected object, got %T", i, item)
			}
			out = append(out, m)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("expected list of objects, got %T", raw)
	}
}

func zeroForType(t string) any {
	switch t {
	case "string", "date":
		return ""
	case "uint", "int":
		return int64(0)
	case "bool":
		return false
	case "rows":
		return []map[string]any{}
	default:
		return nil
	}
}

func contains(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func copyMap(m map[string]any) map[string]any {
	cp := make(map[string]any, len(m)+2)
	for k, v := range m {
		cp[k] = v
	}
	return cp
}

func u128Lo(v types.Uint128) uint64 {
	b := v.Bytes()
	return binary.LittleEndian.Uint64(b[0:8])
}

// Describe returns a human-readable summary of the compiled spec topology
// (used by `recon-ctl inspect`).
func (e *Engine) Describe() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Ledger Spec: %s (v%s)\n", e.spec.Name, e.spec.Version)
	if e.spec.Description != "" {
		fmt.Fprintf(&b, "  %s\n", e.spec.Description)
	}

	b.WriteString("\nLedgers:\n")
	lNames := make([]string, 0, len(e.spec.Ledgers))
	for k := range e.spec.Ledgers {
		lNames = append(lNames, k)
	}
	sort.Strings(lNames)
	for _, name := range lNames {
		l := e.spec.Ledgers[name]
		fmt.Fprintf(&b, "  - %-12s code=%-5d unit=%s\n", name, l.Code, l.Unit)
	}

	b.WriteString("\nAccounts:\n")
	aNames := make([]string, 0, len(e.spec.Accounts))
	for k := range e.spec.Accounts {
		aNames = append(aNames, k)
	}
	sort.Strings(aNames)
	for _, name := range aNames {
		a := e.spec.Accounts[name]
		ledgerRef := a.Ledger
		if ledgerRef == "" {
			ledgerRef = "$" + a.LedgerFrom
		}
		fmt.Fprintf(&b, "  - %-26s code=%-4d ledger=%-14s key=[%s] flags=%v\n",
			name, a.Code, ledgerRef, strings.Join(append([]string{a.Prefix}, a.Key...), ", "), a.Flags)
	}

	b.WriteString("\nFlows:\n")
	fNames := make([]string, 0, len(e.spec.Flows))
	for k := range e.spec.Flows {
		fNames = append(fNames, k)
	}
	sort.Strings(fNames)
	for _, name := range fNames {
		f := e.spec.Flows[name]
		extras := []string{}
		if f.Linked {
			extras = append(extras, "linked")
		}
		if f.ForEach != "" {
			extras = append(extras, "for_each="+f.ForEach)
		}
		if len(f.PreChecks) > 0 {
			extras = append(extras, fmt.Sprintf("pre=%d", len(f.PreChecks)))
		}
		if len(f.PostChecks) > 0 {
			extras = append(extras, fmt.Sprintf("post=%d", len(f.PostChecks)))
		}
		if f.OnCommit != nil && f.OnCommit.Schedule != nil {
			extras = append(extras, fmt.Sprintf("schedule=%s->%s", f.OnCommit.Schedule.After, f.OnCommit.Schedule.Emit))
		}
		fmt.Fprintf(&b, "  - %-22s opcode=%-4d legs=%d %s\n", name, f.Opcode, len(f.Transfers), strings.Join(extras, " "))
		for _, t := range f.Transfers {
			mode := t.EffectiveMode()
			switch mode {
			case "post_pending", "void_pending":
				fmt.Fprintf(&b, "      [%s] leg=%s code=%d pending_leg=%s\n", mode, t.Leg, t.Code, t.PendingLeg)
			default:
				fmt.Fprintf(&b, "      [%s] leg=%s code=%d %s -> %s (amt: %s)\n", mode, t.Leg, t.Code, t.Debit, t.Credit, t.Amount)
			}
		}
	}

	if len(e.spec.Proofs) > 0 {
		b.WriteString("\nProofs:\n")
		pNames := make([]string, 0, len(e.spec.Proofs))
		for k := range e.spec.Proofs {
			pNames = append(pNames, k)
		}
		sort.Strings(pNames)
		for _, name := range pNames {
			p := e.spec.Proofs[name]
			fmt.Fprintf(&b, "  - %-28s scope=%-22s blocking=%v assertions=%d\n", name, p.Scope, p.Blocking, len(p.Assertions))
		}
	}
	return b.String()
}
