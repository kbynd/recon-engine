package spec

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// ValidationError aggregates one or more static verification errors discovered
// in a LedgerSpec.
type ValidationError struct {
	Issues []string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("spec verification failed (%d issues):\n  - %s",
		len(e.Issues), strings.Join(e.Issues, "\n  - "))
}

// Verify runs static structural checks on s before CEL compilation or runtime
// execution. It checks:
//   - unique ledger codes, account codes, flow opcodes, transfer legs
//   - account ledger resolution (static or dynamic, mutually exclusive)
//   - ledger isolation: every transfer's debit & credit share the same ledger
//   - pending/post/void integrity: pending_leg exists and transfer codes match
//   - on_commit.schedule targets an existing flow with a valid duration
//   - scenario flow & account references exist
func Verify(s *LedgerSpec) error {
	var issues []string
	add := func(format string, args ...any) {
		issues = append(issues, fmt.Sprintf(format, args...))
	}

	if len(s.Ledgers) == 0 {
		add("at least one ledger must be defined")
	}
	if len(s.Accounts) == 0 {
		add("at least one account must be defined")
	}
	if len(s.Flows) == 0 {
		add("at least one flow must be defined")
	}

	// 1. Ledgers: unique codes.
	ledgerByCode := make(map[uint32]string, len(s.Ledgers))
	for _, name := range sortedKeys(s.Ledgers) {
		l := s.Ledgers[name]
		if l.Code == 0 {
			add("ledger %q: code must be > 0", name)
		} else if prev, dup := ledgerByCode[l.Code]; dup {
			add("ledger %q: duplicate code %d (already used by %q)", name, l.Code, prev)
		} else {
			ledgerByCode[l.Code] = name
		}
	}

	// 2. Accounts: unique codes, valid ledger/ledger_from, valid flags.
	acctByCode := make(map[uint16]string, len(s.Accounts))
	for _, name := range sortedKeys(s.Accounts) {
		a := s.Accounts[name]
		if a.Code == 0 {
			add("account %q: code must be > 0", name)
		} else if prev, dup := acctByCode[a.Code]; dup {
			add("account %q: duplicate code %d (already used by %q)", name, a.Code, prev)
		} else {
			acctByCode[a.Code] = name
		}

		if (a.Ledger == "" && a.LedgerFrom == "") || (a.Ledger != "" && a.LedgerFrom != "") {
			add("account %q: must set exactly one of ledger or ledger_from", name)
		}
		if a.Ledger != "" {
			if _, ok := s.Ledgers[a.Ledger]; !ok {
				add("account %q: references unknown ledger %q", name, a.Ledger)
			}
		}
		for _, fl := range a.Flags {
			if fl != "debits_must_not_exceed_credits" && fl != "credits_must_not_exceed_debits" {
				add("account %q: unknown flag %q", name, fl)
			}
		}
	}

	// Collect all pending legs first so post_pending/void_pending can verify them.
	type pendingInfo struct {
		flowName   string
		code       uint16
		ledger     string
		ledgerFrom string
	}
	pendingLegs := make(map[string]pendingInfo)
	legOwner := make(map[string]string)

	for _, flowName := range sortedKeys(s.Flows) {
		f := s.Flows[flowName]
		for _, tr := range f.Transfers {
			if prev, dup := legOwner[tr.Leg]; dup {
				add("flow %q: duplicate transfer leg %q (already declared in flow %q)", flowName, tr.Leg, prev)
			} else {
				legOwner[tr.Leg] = flowName
			}
			if tr.EffectiveMode() == "pending" {
				var l, lf string
				if acc, ok := s.Accounts[tr.Debit]; ok {
					l, lf = acc.Ledger, acc.LedgerFrom
				}
				pendingLegs[tr.Leg] = pendingInfo{
					flowName:   flowName,
					code:       tr.Code,
					ledger:     l,
					ledgerFrom: lf,
				}
			}
		}
	}

	// 3. Flows: unique opcodes, valid fields, transfers, ledger isolation, schedules.
	flowByOpcode := make(map[uint16]string, len(s.Flows))
	for _, flowName := range sortedKeys(s.Flows) {
		f := s.Flows[flowName]
		if f.Opcode == 0 {
			add("flow %q: opcode must be > 0", flowName)
		} else if prev, dup := flowByOpcode[f.Opcode]; dup {
			add("flow %q: duplicate opcode %d (already used by %q)", flowName, f.Opcode, prev)
		} else {
			flowByOpcode[f.Opcode] = flowName
		}

		if len(f.Transfers) == 0 {
			add("flow %q: must define at least one transfer", flowName)
		}

		if f.ForEach != "" {
			rf, ok := f.Fields[f.ForEach]
			if !ok {
				add("flow %q: for_each references undeclared field %q", flowName, f.ForEach)
			} else if rf.Type != "rows" {
				add("flow %q: for_each field %q must have type 'rows', got %q", flowName, f.ForEach, rf.Type)
			}
		}
		if len(f.RowBindings) > 0 && f.ForEach == "" {
			add("flow %q: row_bindings requires for_each to be set", flowName)
		}

		for fieldName, fd := range f.Fields {
			if fd.Type == "rows" && len(fd.RowFields) == 0 {
				add("flow %q field %q: type 'rows' must declare row_fields", flowName, fieldName)
			}
			if fd.InTable != "" {
				if _, ok := s.Tables[fd.InTable]; !ok {
					add("flow %q field %q: in_table references unknown table %q", flowName, fieldName, fd.InTable)
				}
			}
			for rfn, rfd := range fd.RowFields {
				if rfd.InTable != "" {
					if _, ok := s.Tables[rfd.InTable]; !ok {
						add("flow %q field %q row_field %q: in_table references unknown table %q", flowName, fieldName, rfn, rfd.InTable)
					}
				}
			}
		}

		for idx, tr := range f.Transfers {
			mode := tr.EffectiveMode()
			switch mode {
			case "standard", "pending":
				debitAcc, okD := s.Accounts[tr.Debit]
				if !okD {
					add("flow %q transfer[%d] (%s): unknown debit account %q", flowName, idx, tr.Leg, tr.Debit)
				}
				creditAcc, okC := s.Accounts[tr.Credit]
				if !okC {
					add("flow %q transfer[%d] (%s): unknown credit account %q", flowName, idx, tr.Leg, tr.Credit)
				}
				if okD && okC {
					if !sameLedgerSource(debitAcc, creditAcc) {
						// Allow two different dynamic ledger_from fields ONLY when the transfer
						// is protected by an explicit `when` guard (e.g. sell_currency == vendor_currency).
						// Runtime Build also enforces debit.Ledger == credit.Ledger.
						bothDynamic := debitAcc.Ledger == "" && creditAcc.Ledger == "" && debitAcc.LedgerFrom != "" && creditAcc.LedgerFrom != ""
						if !(bothDynamic && tr.When != "") {
							add("flow %q transfer[%d] (%s): ledger mismatch between debit %q (%s) and credit %q (%s)",
								flowName, idx, tr.Leg, tr.Debit, ledgerDesc(debitAcc), tr.Credit, ledgerDesc(creditAcc))
						}
					}
				}
				if tr.Amount == "" {
					add("flow %q transfer[%d] (%s): amount expression required for %s transfer", flowName, idx, tr.Leg, mode)
				}

			case "post_pending", "void_pending":
				if tr.PendingLeg == "" {
					add("flow %q transfer[%d] (%s): pending_leg required for %s transfer", flowName, idx, tr.Leg, mode)
				} else if pinfo, ok := pendingLegs[tr.PendingLeg]; !ok {
					add("flow %q transfer[%d] (%s): pending_leg %q does not match any pending transfer", flowName, idx, tr.Leg, tr.PendingLeg)
				} else if tr.Code != pinfo.code {
					add("flow %q transfer[%d] (%s): code %d must match pending transfer %q code %d (TB TransferPendingTransferHasDifferentCode)",
						flowName, idx, tr.Leg, tr.Code, tr.PendingLeg, pinfo.code)
				}
				if tr.PendingEventID == "" {
					add("flow %q transfer[%d] (%s): pending_event_id expression required for %s transfer", flowName, idx, tr.Leg, mode)
				}
				if (tr.Ledger == "" && tr.LedgerFrom == "") || (tr.Ledger != "" && tr.LedgerFrom != "") {
					add("flow %q transfer[%d] (%s): %s transfer must set exactly one of ledger or ledger_from", flowName, idx, tr.Leg, mode)
				}
				if tr.Ledger != "" {
					if _, ok := s.Ledgers[tr.Ledger]; !ok {
						add("flow %q transfer[%d] (%s): references unknown ledger %q", flowName, idx, tr.Leg, tr.Ledger)
					}
				}

			default:
				add("flow %q transfer[%d] (%s): unknown mode %q", flowName, idx, tr.Leg, mode)
			}
		}

		// Schedule check (I5).
		if f.OnCommit != nil && f.OnCommit.Schedule != nil {
			sc := f.OnCommit.Schedule
			if _, ok := s.Flows[sc.Emit]; !ok {
				add("flow %q on_commit.schedule: references unknown flow %q", flowName, sc.Emit)
			}
			d, err := time.ParseDuration(sc.After)
			if err != nil || d <= 0 {
				add("flow %q on_commit.schedule: invalid duration %q", flowName, sc.After)
			}
		}
	}

	// 4. Scenarios: verify referenced flows and accounts.
	for _, scName := range sortedKeys(s.Scenarios) {
		sc := s.Scenarios[scName]
		for idx, st := range sc.Steps {
			if _, ok := s.Flows[st.Flow]; !ok {
				add("scenario %q step[%d]: references unknown flow %q", scName, idx, st.Flow)
			}
		}
		for idx, as := range sc.AssertAccounts {
			acc, ok := s.Accounts[as.Account]
			if !ok {
				add("scenario %q assert_accounts[%d]: references unknown account %q", scName, idx, as.Account)
				continue
			}
			for viewName := range as.Views {
				if _, ok := acc.Views[viewName]; !ok {
					add("scenario %q assert_accounts[%d]: account %q has no view %q", scName, idx, as.Account, viewName)
				}
			}
		}
	}

	if len(issues) > 0 {
		return &ValidationError{Issues: issues}
	}
	return nil
}

func sameLedgerSource(a, b AccountDef) bool {
	if a.Ledger != "" || b.Ledger != "" {
		return a.Ledger != "" && a.Ledger == b.Ledger
	}
	return a.LedgerFrom != "" && a.LedgerFrom == b.LedgerFrom
}

func ledgerDesc(a AccountDef) string {
	if a.Ledger != "" {
		return "ledger:" + a.Ledger
	}
	return "ledger_from:" + a.LedgerFrom
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
