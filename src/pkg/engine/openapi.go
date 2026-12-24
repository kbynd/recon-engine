package engine

import (
	"fmt"
	"sort"

	"github.com/travel-recon/recon/pkg/spec"
)

// CommandDescriptor describes one CUE-defined flow exposed as a tenant business
// command API endpoint, including its JSON Schema and a runnable example payload.
type CommandDescriptor struct {
	Name              string         `json:"name"`
	Opcode            uint16         `json:"opcode"`
	Method            string         `json:"method"`
	Path              string         `json:"path"`
	Description       string         `json:"description,omitempty"`
	Linked            bool           `json:"linked,omitempty"`
	LinkedAll         bool           `json:"linked_all,omitempty"`
	ForEach           string         `json:"for_each,omitempty"`
	PreChecks         []string       `json:"pre_checks,omitempty"`
	PostChecks        []string       `json:"post_checks,omitempty"`
	ScheduledFollowUp string         `json:"scheduled_follow_up,omitempty"`
	InputSchema       map[string]any `json:"input_schema"`
	ExamplePayload    map[string]any `json:"example_payload"`
}

// CommandCatalog generates typed command descriptors for every flow in the
// compiled LedgerSpec, scoped to tenantID.
func (e *Engine) CommandCatalog(tenantID string) []CommandDescriptor {
	if tenantID == "" {
		tenantID = e.tenantID
	}
	if tenantID == "" {
		tenantID = "default"
	}

	examples := extractScenarioExamples(e.spec)

	names := make([]string, 0, len(e.spec.Flows))
	for name := range e.spec.Flows {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]CommandDescriptor, 0, len(names))
	for _, name := range names {
		f := e.spec.Flows[name]
		desc := CommandDescriptor{
			Name:        name,
			Opcode:      f.Opcode,
			Method:      "POST",
			Path:        fmt.Sprintf("/v1/tenants/%s/commands/%s", tenantID, name),
			Description: f.Description,
			Linked:      f.Linked,
			LinkedAll:   f.LinkedAll,
			ForEach:     f.ForEach,
			InputSchema: fieldsToJSONSchema(f.Fields, e.spec.Tables),
		}
		for _, c := range f.PreChecks {
			desc.PreChecks = append(desc.PreChecks, c.Name+": "+c.Expr)
		}
		for _, c := range f.PostChecks {
			desc.PostChecks = append(desc.PostChecks, c.Name+": "+c.Expr)
		}
		if f.OnCommit != nil && f.OnCommit.Schedule != nil {
			desc.ScheduledFollowUp = fmt.Sprintf("%s -> %s", f.OnCommit.Schedule.After, f.OnCommit.Schedule.Emit)
		}
		if ex, ok := examples[name]; ok {
			desc.ExamplePayload = ex
		} else {
			desc.ExamplePayload = synthesizeExample(f.Fields, e.spec.Tables)
		}
		out = append(out, desc)
	}
	return out
}

// OpenAPISpec generates a live OpenAPI 3.1.0 document exposing every flow in
// this tenant's CUE spec as a typed business command endpoint plus all accounts
// as typed query endpoints.
func (e *Engine) OpenAPISpec(tenantID string) map[string]any {
	if tenantID == "" {
		tenantID = e.tenantID
	}
	if tenantID == "" {
		tenantID = "default"
	}

	paths := make(map[string]any)

	// 1. Business command endpoints (one per CUE flow).
	for _, cmd := range e.CommandCatalog(tenantID) {
		paths[cmd.Path] = map[string]any{
			"post": map[string]any{
				"operationId": "cmd_" + cmd.Name,
				"tags":        []string{"Commands"},
				"summary":     fmt.Sprintf("%s (opcode %d)", cmd.Name, cmd.Opcode),
				"description": cmd.Description,
				"parameters": []map[string]any{
					{
						"name":        "X-Event-Id",
						"in":          "header",
						"required":    false,
						"description": "Positive uint64 idempotency key (required when posting flat command JSON instead of {event_id, payload} envelope)",
						"schema":      map[string]any{"type": "integer", "minimum": 1},
					},
					{
						"name":        "X-Correlation-Id",
						"in":          "header",
						"required":    false,
						"description": "Optional upstream correlation ID",
						"schema":      map[string]any{"type": "integer", "minimum": 1},
					},
				},
				"requestBody": map[string]any{
					"required": true,
					"content": map[string]any{
						"application/json": map[string]any{
							"schema":  cmd.InputSchema,
							"example": cmd.ExamplePayload,
						},
					},
				},
				"responses": map[string]any{
					"200": map[string]any{"description": "Command committed (or idempotent replay)"},
					"400": map[string]any{"description": "Schema validation or CEL pre-check failed"},
					"409": map[string]any{"description": "TigerBeetle invariant rejected (e.g. overbooking, over-refund)"},
					"422": map[string]any{"description": "Post-execution invariant check failed"},
				},
			},
		}
	}

	// 2. Account balance/view query endpoints (one per CUE account).
	accNames := make([]string, 0, len(e.spec.Accounts))
	for name := range e.spec.Accounts {
		accNames = append(accNames, name)
	}
	sort.Strings(accNames)
	for _, accName := range accNames {
		acc := e.spec.Accounts[accName]
		seenParam := make(map[string]bool)
		params := make([]map[string]any, 0, len(acc.Key)+1)
		for _, k := range acc.Key {
			if seenParam[k] {
				continue
			}
			seenParam[k] = true
			params = append(params, map[string]any{
				"name":     k,
				"in":       "query",
				"required": true,
				"schema":   map[string]any{"type": "string"},
			})
		}
		if acc.LedgerFrom != "" && !seenParam[acc.LedgerFrom] {
			params = append(params, map[string]any{
				"name":     acc.LedgerFrom,
				"in":       "query",
				"required": true,
				"schema":   map[string]any{"type": "string"},
			})
		}
		p := fmt.Sprintf("/v1/tenants/%s/accounts/%s", tenantID, accName)
		paths[p] = map[string]any{
			"get": map[string]any{
				"operationId": "query_" + accName,
				"tags":        []string{"Accounts"},
				"summary":     fmt.Sprintf("Query %s balances & CEL views (code %d)", accName, acc.Code),
				"description": acc.Description,
				"parameters":  params,
				"responses": map[string]any{
					"200": map[string]any{"description": "Derived TigerBeetle account views"},
					"400": map[string]any{"description": "Missing required key query parameter"},
				},
			},
		}
	}

	// 3. Reconciliation endpoint.
	paths[fmt.Sprintf("/v1/tenants/%s/reconcile", tenantID)] = map[string]any{
		"post": map[string]any{
			"operationId": "run_reconciliation",
			"tags":        []string{"Reconciliation"},
			"summary":     "Execute reconciliation session (P1 external compare + P2/P4/P5 blocking proofs)",
			"responses": map[string]any{
				"200": map[string]any{"description": "Reconciliation session COMPLETED"},
				"422": map[string]any{"description": "Blocking proof failed (Invariant I8 — session FAILED)"},
			},
		},
	}

	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       fmt.Sprintf("%s — Tenant %q Business Command API", e.spec.Name, tenantID),
			"version":     e.spec.Version,
			"description": e.spec.Description,
		},
		"paths": paths,
	}
}

func fieldsToJSONSchema(fields map[string]spec.FieldDef, tables map[string]map[string]map[string]string) map[string]any {
	props := make(map[string]any, len(fields))
	var required []string

	names := make([]string, 0, len(fields))
	for k := range fields {
		names = append(names, k)
	}
	sort.Strings(names)

	for _, name := range names {
		fd := fields[name]
		if fd.Required {
			required = append(required, name)
		}
		prop := make(map[string]any)
		if fd.Description != "" {
			prop["description"] = fd.Description
		}
		switch fd.Type {
		case "string":
			prop["type"] = "string"
		case "date":
			prop["type"] = "string"
			prop["format"] = "date"
		case "uint":
			prop["type"] = "integer"
			prop["minimum"] = int64(0)
			if fd.Min != nil {
				prop["minimum"] = *fd.Min
			}
		case "int":
			prop["type"] = "integer"
			if fd.Min != nil {
				prop["minimum"] = *fd.Min
			}
		case "bool":
			prop["type"] = "boolean"
		case "rows":
			prop["type"] = "array"
			prop["minItems"] = 1
			prop["items"] = fieldsToJSONSchema(fd.RowFields, tables)
		}
		if len(fd.Enum) > 0 {
			prop["enum"] = fd.Enum
		}
		if fd.InTable != "" {
			if tbl, ok := tables[fd.InTable]; ok {
				keys := make([]string, 0, len(tbl))
				for k := range tbl {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				prop["enum"] = keys
				prop["x-table"] = fd.InTable
			}
		}
		props[name] = prop
	}

	schema := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func extractScenarioExamples(s *spec.LedgerSpec) map[string]map[string]any {
	out := make(map[string]map[string]any)
	scNames := make([]string, 0, len(s.Scenarios))
	for k := range s.Scenarios {
		scNames = append(scNames, k)
	}
	sort.Strings(scNames)
	for _, scName := range scNames {
		sc := s.Scenarios[scName]
		for _, st := range sc.Steps {
			if st.ExpectError != "" {
				continue
			}
			if _, exists := out[st.Flow]; !exists && len(st.Payload) > 0 {
				out[st.Flow] = st.Payload
			}
		}
	}
	return out
}

func synthesizeExample(fields map[string]spec.FieldDef, tables map[string]map[string]map[string]string) map[string]any {
	ex := make(map[string]any)
	for name, fd := range fields {
		switch fd.Type {
		case "string":
			if len(fd.Enum) > 0 {
				ex[name] = fd.Enum[0]
			} else if fd.InTable != "" {
				for k := range tables[fd.InTable] {
					ex[name] = k
					break
				}
			} else {
				ex[name] = "sample_" + name
			}
		case "date":
			ex[name] = "2026-06-15"
		case "uint", "int":
			v := int64(1)
			if fd.Min != nil && *fd.Min > v {
				v = *fd.Min
			}
			ex[name] = v
		case "bool":
			ex[name] = false
		case "rows":
			ex[name] = []map[string]any{synthesizeExample(fd.RowFields, tables)}
		}
	}
	return ex
}
