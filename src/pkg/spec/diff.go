package spec

import (
	"fmt"
	"reflect"
	"strings"
)

// ChangeSeverity classifies whether a config change is safe to apply on top
// of an existing TigerBeetle datafile or breaks immutable ID/ledger invariants.
type ChangeSeverity string

const (
	SeveritySafe     ChangeSeverity = "SAFE"
	SeverityBreaking ChangeSeverity = "BREAKING"
)

// Change describes a single difference between two LedgerSpec versions.
type Change struct {
	Severity ChangeSeverity `json:"severity"`
	Path     string         `json:"path"`
	Message  string         `json:"message"`
}

// DiffReport is the result of comparing an older LedgerSpec against a newer one.
type DiffReport struct {
	Changes []Change `json:"changes"`
}

// HasBreaking reports whether any breaking change was detected.
func (r DiffReport) HasBreaking() bool {
	for _, c := range r.Changes {
		if c.Severity == SeverityBreaking {
			return true
		}
	}
	return false
}

// String renders a human-readable diff summary.
func (r DiffReport) String() string {
	if len(r.Changes) == 0 {
		return "no changes detected"
	}
	var b strings.Builder
	for _, c := range r.Changes {
		fmt.Fprintf(&b, "[%s] %s: %s\n", c.Severity, c.Path, c.Message)
	}
	return b.String()
}

// Diff compares oldSpec and newSpec and classifies every change as SAFE or
// BREAKING. Any mutation to existing TigerBeetle identifiers (ledger codes,
// account codes/prefixes/keys/flags/ledgers, flow opcodes, or transfer
// legs/codes/modes/endpoints) is flagged BREAKING because TB accounts and
// derived IDs are immutable once written.
func Diff(oldSpec, newSpec *LedgerSpec) DiffReport {
	var changes []Change
	add := func(sev ChangeSeverity, path, format string, args ...any) {
		changes = append(changes, Change{
			Severity: sev,
			Path:     path,
			Message:  fmt.Sprintf(format, args...),
		})
	}

	// Ledgers
	for _, name := range sortedKeys(oldSpec.Ledgers) {
		ol := oldSpec.Ledgers[name]
		nl, ok := newSpec.Ledgers[name]
		if !ok {
			add(SeverityBreaking, "ledgers."+name, "ledger removed (code %d)", ol.Code)
			continue
		}
		if ol.Code != nl.Code {
			add(SeverityBreaking, "ledgers."+name+".code", "changed %d -> %d", ol.Code, nl.Code)
		}
		if ol.Unit != nl.Unit {
			add(SeverityBreaking, "ledgers."+name+".unit", "changed %q -> %q", ol.Unit, nl.Unit)
		}
	}
	for _, name := range sortedKeys(newSpec.Ledgers) {
		if _, ok := oldSpec.Ledgers[name]; !ok {
			add(SeveritySafe, "ledgers."+name, "ledger added (code %d)", newSpec.Ledgers[name].Code)
		}
	}

	// Accounts
	for _, name := range sortedKeys(oldSpec.Accounts) {
		oa := oldSpec.Accounts[name]
		na, ok := newSpec.Accounts[name]
		if !ok {
			add(SeverityBreaking, "accounts."+name, "account removed (code %d)", oa.Code)
			continue
		}
		if oa.Code != na.Code {
			add(SeverityBreaking, "accounts."+name+".code", "changed %d -> %d", oa.Code, na.Code)
		}
		if oa.Prefix != na.Prefix {
			add(SeverityBreaking, "accounts."+name+".prefix", "changed %q -> %q (changes derived TB ID)", oa.Prefix, na.Prefix)
		}
		if oa.Ledger != na.Ledger || oa.LedgerFrom != na.LedgerFrom {
			add(SeverityBreaking, "accounts."+name+".ledger", "changed %s -> %s", ledgerDesc(oa), ledgerDesc(na))
		}
		if !reflect.DeepEqual(oa.Key, na.Key) {
			add(SeverityBreaking, "accounts."+name+".key", "key layout changed %v -> %v (changes derived TB ID)", oa.Key, na.Key)
		}
		if !reflect.DeepEqual(oa.Flags, na.Flags) {
			add(SeverityBreaking, "accounts."+name+".flags", "flags changed %v -> %v (immutable in TB)", oa.Flags, na.Flags)
		}
		if !reflect.DeepEqual(oa.Views, na.Views) {
			add(SeveritySafe, "accounts."+name+".views", "derived views updated")
		}
	}
	for _, name := range sortedKeys(newSpec.Accounts) {
		if _, ok := oldSpec.Accounts[name]; !ok {
			add(SeveritySafe, "accounts."+name, "account added (code %d)", newSpec.Accounts[name].Code)
		}
	}

	// Flows
	for _, name := range sortedKeys(oldSpec.Flows) {
		of := oldSpec.Flows[name]
		nf, ok := newSpec.Flows[name]
		if !ok {
			add(SeverityBreaking, "flows."+name, "flow removed (opcode %d)", of.Opcode)
			continue
		}
		if of.Opcode != nf.Opcode {
			add(SeverityBreaking, "flows."+name+".opcode", "changed %d -> %d", of.Opcode, nf.Opcode)
		}
		// Index transfers by leg for comparison.
		oldTrs := make(map[string]TransferDef, len(of.Transfers))
		for _, t := range of.Transfers {
			oldTrs[t.Leg] = t
		}
		newTrs := make(map[string]TransferDef, len(nf.Transfers))
		for _, t := range nf.Transfers {
			newTrs[t.Leg] = t
		}
		for _, leg := range sortedKeys(oldTrs) {
			ot := oldTrs[leg]
			nt, ok := newTrs[leg]
			if !ok {
				add(SeverityBreaking, "flows."+name+".transfers."+leg, "transfer leg removed")
				continue
			}
			if ot.Code != nt.Code {
				add(SeverityBreaking, "flows."+name+".transfers."+leg+".code", "changed %d -> %d", ot.Code, nt.Code)
			}
			if ot.EffectiveMode() != nt.EffectiveMode() {
				add(SeverityBreaking, "flows."+name+".transfers."+leg+".mode", "changed %q -> %q", ot.EffectiveMode(), nt.EffectiveMode())
			}
			if ot.Debit != nt.Debit || ot.Credit != nt.Credit {
				add(SeverityBreaking, "flows."+name+".transfers."+leg+".accounts", "changed %s->%s to %s->%s", ot.Debit, ot.Credit, nt.Debit, nt.Credit)
			}
			if ot.PendingLeg != nt.PendingLeg {
				add(SeverityBreaking, "flows."+name+".transfers."+leg+".pending_leg", "changed %q -> %q", ot.PendingLeg, nt.PendingLeg)
			}
		}
		for _, leg := range sortedKeys(newTrs) {
			if _, ok := oldTrs[leg]; !ok {
				add(SeveritySafe, "flows."+name+".transfers."+leg, "transfer leg added")
			}
		}
		if !reflect.DeepEqual(of.PreChecks, nf.PreChecks) {
			add(SeveritySafe, "flows."+name+".pre_checks", "pre_checks updated")
		}
		if !reflect.DeepEqual(of.PostChecks, nf.PostChecks) {
			add(SeveritySafe, "flows."+name+".post_checks", "post_checks updated")
		}
	}
	for _, name := range sortedKeys(newSpec.Flows) {
		if _, ok := oldSpec.Flows[name]; !ok {
			add(SeveritySafe, "flows."+name, "flow added (opcode %d)", newSpec.Flows[name].Opcode)
		}
	}

	// Reference tables (e.g. markets -> currency/tax_tier).
	// Adding tables/entries is SAFE; removing or mutating existing entries is BREAKING
	// because derived ledgers/keys for existing entities may change.
	for _, tName := range sortedKeys(oldSpec.Tables) {
		ot := oldSpec.Tables[tName]
		nt, ok := newSpec.Tables[tName]
		if !ok {
			add(SeverityBreaking, "tables."+tName, "table removed")
			continue
		}
		for _, rKey := range sortedKeys(ot) {
			orow := ot[rKey]
			nrow, ok := nt[rKey]
			if !ok {
				add(SeverityBreaking, "tables."+tName+"."+rKey, "table entry removed")
				continue
			}
			if !reflect.DeepEqual(orow, nrow) {
				add(SeverityBreaking, "tables."+tName+"."+rKey, "table entry mutated %v -> %v", orow, nrow)
			}
		}
		for _, rKey := range sortedKeys(nt) {
			if _, ok := ot[rKey]; !ok {
				add(SeveritySafe, "tables."+tName+"."+rKey, "table entry added")
			}
		}
	}
	for _, tName := range sortedKeys(newSpec.Tables) {
		if _, ok := oldSpec.Tables[tName]; !ok {
			add(SeveritySafe, "tables."+tName, "table added")
		}
	}

	// Proofs
	for _, name := range sortedKeys(newSpec.Proofs) {
		if _, ok := oldSpec.Proofs[name]; !ok {
			add(SeveritySafe, "proofs."+name, "proof added")
		} else if !reflect.DeepEqual(oldSpec.Proofs[name], newSpec.Proofs[name]) {
			add(SeveritySafe, "proofs."+name, "proof updated")
		}
	}
	for _, name := range sortedKeys(oldSpec.Proofs) {
		if _, ok := newSpec.Proofs[name]; !ok {
			add(SeveritySafe, "proofs."+name, "proof removed")
		}
	}

	return DiffReport{Changes: changes}
}
