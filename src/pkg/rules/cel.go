// Package rules compiles and evaluates strongly-typed CEL expressions for
// declarative ledger specs. All expressions are compiled and type-checked once
// at spec load time so the hot path performs zero parsing.
package rules

import (
	"fmt"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
)

// Program wraps a compiled CEL program and its static output type.
type Program struct {
	expr       string
	prg        cel.Program
	outputType *cel.Type
}

// Expr returns the original CEL source expression.
func (p *Program) Expr() string { return p.expr }

// OutputType returns the statically inferred CEL output type.
func (p *Program) OutputType() *cel.Type { return p.outputType }

// Eval evaluates p against vars and returns the native Go value (recursively
// unwrapping CEL lists and maps into []any and map[string]any).
func (p *Program) Eval(vars map[string]any) (any, error) {
	out, _, err := p.prg.Eval(vars)
	if err != nil {
		return nil, fmt.Errorf("eval %q: %w", p.expr, err)
	}
	return toNative(out), nil
}

func toNative(v ref.Val) any {
	if v == nil {
		return nil
	}
	if lister, ok := v.(traits.Lister); ok {
		out := make([]any, 0)
		it := lister.Iterator()
		for it.HasNext() == types.True {
			out = append(out, toNative(it.Next()))
		}
		return out
	}
	if mapper, ok := v.(traits.Mapper); ok {
		out := make(map[string]any)
		it := mapper.Iterator()
		for it.HasNext() == types.True {
			k := it.Next()
			val := mapper.Get(k)
			out[fmt.Sprint(k.Value())] = toNative(val)
		}
		return out
	}
	return v.Value()
}

// EvalBool evaluates p and requires a boolean result.
func (p *Program) EvalBool(vars map[string]any) (bool, error) {
	out, _, err := p.prg.Eval(vars)
	if err != nil {
		return false, fmt.Errorf("eval bool %q: %w", p.expr, err)
	}
	b, ok := out.Value().(bool)
	if !ok {
		return false, fmt.Errorf("eval bool %q: got %T, want bool", p.expr, out.Value())
	}
	return b, nil
}

// EvalInt64 evaluates p and requires an int64 result.
func (p *Program) EvalInt64(vars map[string]any) (int64, error) {
	out, _, err := p.prg.Eval(vars)
	if err != nil {
		return 0, fmt.Errorf("eval int %q: %w", p.expr, err)
	}
	switch v := out.Value().(type) {
	case int64:
		return v, nil
	case uint64:
		return int64(v), nil
	default:
		return 0, fmt.Errorf("eval int %q: got %T, want int64", p.expr, out.Value())
	}
}

// EvalUint64 evaluates p and requires a non-negative integer result.
func (p *Program) EvalUint64(vars map[string]any) (uint64, error) {
	n, err := p.EvalInt64(vars)
	if err != nil {
		return 0, err
	}
	if n < 0 {
		return 0, fmt.Errorf("eval uint %q: negative result %d", p.expr, n)
	}
	return uint64(n), nil
}

// EvalString evaluates p and requires a string result.
func (p *Program) EvalString(vars map[string]any) (string, error) {
	out, _, err := p.prg.Eval(vars)
	if err != nil {
		return "", fmt.Errorf("eval string %q: %w", p.expr, err)
	}
	s, ok := out.Value().(string)
	if !ok {
		return "", fmt.Errorf("eval string %q: got %T, want string", p.expr, out.Value())
	}
	return s, nil
}

// EnvBuilder incrementally builds a typed CEL environment.
type EnvBuilder struct {
	opts []cel.EnvOption
}

// NewEnvBuilder creates an EnvBuilder pre-loaded with ledger helper functions
// (coalesce, coalesce_int, sum_field).
func NewEnvBuilder() *EnvBuilder {
	return &EnvBuilder{
		opts: []cel.EnvOption{
			cel.Function("coalesce",
				cel.Overload("coalesce_string_string",
					[]*cel.Type{cel.StringType, cel.StringType},
					cel.StringType,
					cel.BinaryBinding(func(lhs, rhs ref.Val) ref.Val {
						if s, ok := lhs.Value().(string); ok && s != "" {
							return lhs
						}
						return rhs
					}),
				),
			),
			cel.Function("coalesce_int",
				cel.Overload("coalesce_int_int",
					[]*cel.Type{cel.IntType, cel.IntType},
					cel.IntType,
					cel.BinaryBinding(func(lhs, rhs ref.Val) ref.Val {
						if n, ok := lhs.Value().(int64); ok && n != 0 {
							return lhs
						}
						return rhs
					}),
				),
			),
			cel.Function("sum_field",
				cel.Overload("sum_field_list_string",
					[]*cel.Type{cel.ListType(cel.MapType(cel.StringType, cel.DynType)), cel.StringType},
					cel.IntType,
					cel.BinaryBinding(func(listVal, fieldVal ref.Val) ref.Val {
						lister, ok := listVal.(traits.Lister)
						if !ok {
							return types.NewErr("sum_field: first arg must be a list")
						}
						fieldStr, ok := fieldVal.Value().(string)
						if !ok {
							return types.NewErr("sum_field: second arg must be a string")
						}
						key := types.String(fieldStr)
						var total int64
						it := lister.Iterator()
						for it.HasNext() == types.True {
							elem := it.Next()
							mapper, ok := elem.(traits.Mapper)
							if !ok {
								return types.NewErr("sum_field: list element must be a map")
							}
							v, found := mapper.Find(key)
							if !found {
								continue
							}
							switch n := v.Value().(type) {
							case int64:
								total += n
							case uint64:
								total += int64(n)
							case int:
								total += int64(n)
							default:
								return types.NewErr("sum_field: field %q is %T, want integer", fieldStr, v.Value())
							}
						}
						return types.Int(total)
					}),
				),
			),
		},
	}
}

// Var adds a typed variable to the environment.
func (b *EnvBuilder) Var(name string, t *cel.Type) *EnvBuilder {
	b.opts = append(b.opts, cel.Variable(name, t))
	return b
}

// WithTables registers a lookup(tableName, rowKey, colName) -> string CEL
// function backed by the spec's declarative reference tables (e.g. markets).
func (b *EnvBuilder) WithTables(tables map[string]map[string]map[string]string) *EnvBuilder {
	b.opts = append(b.opts,
		cel.Function("lookup",
			cel.Overload("lookup_string_string_string",
				[]*cel.Type{cel.StringType, cel.StringType, cel.StringType},
				cel.StringType,
				cel.FunctionBinding(func(args ...ref.Val) ref.Val {
					tblName, ok1 := args[0].Value().(string)
					rowKey, ok2 := args[1].Value().(string)
					colName, ok3 := args[2].Value().(string)
					if !ok1 || !ok2 || !ok3 {
						return types.NewErr("lookup: all 3 arguments must be strings")
					}
					tbl, ok := tables[tblName]
					if !ok {
						return types.NewErr("lookup: unknown table %q", tblName)
					}
					row, ok := tbl[rowKey]
					if !ok {
						return types.NewErr("lookup: key %q not found in table %q", rowKey, tblName)
					}
					val, ok := row[colName]
					if !ok {
						return types.NewErr("lookup: column %q not found for %q.%q", colName, tblName, rowKey)
					}
					return types.String(val)
				}),
			),
		),
	)
	return b
}

// WithBalanceFunctions registers account-balance inspection variables & helpers
// for post_checks and proofs:
//   - accounts: map<string, list<map<string, int>>>
//   - sum_view(accountName, fieldName) -> int
//   - balance(accountName) -> map<string, int> (requires exactly 1 account instance)
func (b *EnvBuilder) WithBalanceFunctions() *EnvBuilder {
	acctMapType := cel.MapType(cel.StringType, cel.ListType(cel.MapType(cel.StringType, cel.IntType)))
	b.opts = append(b.opts,
		cel.Variable("accounts", acctMapType),
		cel.Function("sum_view",
			cel.Overload("sum_view_accounts_string_string",
				[]*cel.Type{acctMapType, cel.StringType, cel.StringType},
				cel.IntType,
				cel.FunctionBinding(func(args ...ref.Val) ref.Val {
					return sumViewImpl(args[0], args[1], args[2])
				}),
			),
		),
	)
	return b
}

func sumViewImpl(accountsVal, acctNameVal, fieldVal ref.Val) ref.Val {
	topMap, ok := accountsVal.(traits.Mapper)
	if !ok {
		return types.NewErr("sum_view: accounts must be a map")
	}
	listVal, found := topMap.Find(acctNameVal)
	if !found {
		return types.Int(0)
	}
	lister, ok := listVal.(traits.Lister)
	if !ok {
		return types.NewErr("sum_view: account entry must be a list")
	}
	var total int64
	it := lister.Iterator()
	for it.HasNext() == types.True {
		elem := it.Next()
		m, ok := elem.(traits.Mapper)
		if !ok {
			return types.NewErr("sum_view: balance entry must be a map")
		}
		v, ok := m.Find(fieldVal)
		if !ok {
			return types.NewErr("sum_view: field %v not found on account %v", fieldVal.Value(), acctNameVal.Value())
		}
		n, ok := v.Value().(int64)
		if !ok {
			return types.NewErr("sum_view: field %v is %T, want int64", fieldVal.Value(), v.Value())
		}
		total += n
	}
	return types.Int(total)
}

// Clone returns an independent copy of the EnvBuilder (so per-row or
// post-check scopes can extend a flow env without mutating the base).
func (b *EnvBuilder) Clone() *EnvBuilder {
	cp := make([]cel.EnvOption, len(b.opts))
	copy(cp, b.opts)
	return &EnvBuilder{opts: cp}
}

// Build constructs the CEL environment.
func (b *EnvBuilder) Build() (*cel.Env, error) {
	return cel.NewEnv(b.opts...)
}

// Compile compiles expr in env and optionally checks that its static output
// type matches wantType (pass nil to allow any non-float type, or cel.DynType
// to skip strict type matching when indexing dynamic maps like row.amount).
func Compile(env *cel.Env, expr string, wantType *cel.Type) (*Program, error) {
	ast, iss := env.Compile(expr)
	if iss.Err() != nil {
		return nil, fmt.Errorf("compile CEL %q: %w", expr, iss.Err())
	}
	outType := ast.OutputType()
	// Ban floating-point arithmetic in ledger rules to prevent rounding errors.
	if outType == cel.DoubleType {
		return nil, fmt.Errorf("compile CEL %q: floating-point output is prohibited in ledger rules (use integer minor units)", expr)
	}
	if wantType != nil && outType != cel.DynType && outType != wantType {
		return nil, fmt.Errorf("compile CEL %q: output type %s does not match required %s", expr, outType, wantType)
	}
	prg, err := env.Program(ast)
	if err != nil {
		return nil, fmt.Errorf("program CEL %q: %w", expr, err)
	}
	return &Program{
		expr:       expr,
		prg:        prg,
		outputType: outType,
	}, nil
}

// ViewEnv builds the standard CEL environment for AccountDef.Views expressions.
func ViewEnv() (*cel.Env, error) {
	return NewEnvBuilder().
		Var("credits_posted", cel.IntType).
		Var("debits_posted", cel.IntType).
		Var("credits_pending", cel.IntType).
		Var("debits_pending", cel.IntType).
		Build()
}

// FieldCELType maps a spec FieldDef.Type string to its CEL type.
func FieldCELType(specType string) (*cel.Type, error) {
	switch specType {
	case "string", "date":
		return cel.StringType, nil
	case "uint", "int":
		return cel.IntType, nil
	case "bool":
		return cel.BoolType, nil
	case "rows":
		return cel.ListType(cel.MapType(cel.StringType, cel.DynType)), nil
	default:
		return nil, fmt.Errorf("unknown spec field type %q", specType)
	}
}
