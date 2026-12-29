package converter

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// This fixture is copied unchanged from the approved, source-authored v3
// oracle. The evaluator below intentionally implements only its small grammar.
type nativeOracle struct {
	Cases []struct {
		ID              string           `json:"id"`
		Query           string           `json:"query"`
		AST             json.RawMessage  `json:"expanded_filter_ast"`
		Rows            []map[string]any `json:"finite_rows"`
		Kept            []string         `json:"kept_rows"`
		PredicateValues map[string]any   `json:"predicate_values"`
		StageValues     map[string][]any `json:"stage_values"`
	} `json:"cases"`
	Failures []struct{ ID, Query string } `json:"failure_controls"`
}

type oracleValue struct {
	v       any
	unknown bool
}

func known(v any) oracleValue { return oracleValue{v: v} }
func unknown() oracleValue    { return oracleValue{unknown: true} }

func TestKQLNativeLocalFunctionRuntimeOracleV3(t *testing.T) {
	data, err := os.ReadFile("testdata/kql_native_local_function_oracle_v3.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture nativeOracle
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) != 11 || len(fixture.Failures) != 6 {
		t.Fatalf("fixture drift: positives=%d failures=%d", len(fixture.Cases), len(fixture.Failures))
	}

	var rows int
	for _, tc := range fixture.Cases {
		t.Run(tc.ID, func(t *testing.T) {
			rows += len(tc.Rows)
			wantExprs, err := oracleAST(tc.AST)
			if err != nil {
				t.Fatal(err)
			}
			if got := keptByMode(wantExprs, tc.Rows, false); !reflect.DeepEqual(got, tc.Kept) {
				t.Fatalf("independent authored AST kept rows %v, fixture says %v", got, tc.Kept)
			}
			assertAuthoredPredicateValues(t, tc.Rows, wantExprs, tc.PredicateValues, tc.StageValues)
			wantSelection := make([]plan.Expr, len(wantExprs))
			for i, expr := range wantExprs {
				wantSelection[i], err = kqlTruthT(expr)
				if err != nil {
					t.Fatalf("independent KQL Truth.T projection: %v", err)
				}
			}
			if got := keptByPlan(wantSelection, tc.Rows); !reflect.DeepEqual(got, tc.Kept) {
				t.Fatalf("independent expected Truth.T kept rows %v, fixture says %v", got, tc.Kept)
			}
			resp, out := ConvertWith(Request{Source: "kql", Target: "spl", Query: tc.Query}, Total)
			source := plan.InlineLets(translate.Read(plan.KQL, tc.Query)).Query
			gotSource := filterExprs(source)
			if tc.ID == "string_array_conditional_helper" {
				if len(gotSource) == 0 {
					t.Errorf("required actual returned Index mutation witness absent: KQL source plan has no Filter (reader retained unreadable syntax)")
				} else {
					assertIndexMutation(t, gotSource[0], tc.Rows, tc.Kept)
				}
			}
			if resp.Status != "success" && resp.Status != "warning" {
				t.Fatalf("public response not complete: %+v", resp)
			}
			if resp.Fidelity != "exact" && resp.Fidelity != "notes" || resp.Output == "" {
				t.Fatalf("public response has no complete output: %+v", resp)
			}
			if out == nil || out.SourceFailure != nil || out.Text == "" {
				t.Fatalf("missing public translation outcome: %+v", out)
			}

			if len(gotSource) != len(wantExprs) {
				t.Fatalf("source filter count %d, want %d; source plan:\n%s", len(gotSource), len(wantExprs), plan.Dump(source))
			}
			for i := range wantSelection {
				if plan.DumpExpr(gotSource[i]) != plan.DumpExpr(wantSelection[i]) {
					t.Errorf("source Truth.T[%d] = %s; independent KQL projection = %s", i, plan.DumpExpr(gotSource[i]), plan.DumpExpr(wantSelection[i]))
				}
			}
			t.Logf("authored source AST: %s", dumpExprs(wantExprs))
			t.Logf("independent expected Truth.T: %s", dumpExprs(wantSelection))
			t.Logf("actual source plan: %s", dumpExprs(gotSource))
			assertNoOpaqueOrIdentity(t, source, gotSource)
			wantReads := exprReads(wantSelection)
			if got := exprReads(gotSource); !reflect.DeepEqual(got, wantReads) {
				t.Errorf("source field reads %v, want %v", got, wantReads)
			}
			if got := keptByPlan(gotSource, tc.Rows); !reflect.DeepEqual(got, tc.Kept) {
				t.Errorf("source plan kept rows %v, want %v", got, tc.Kept)
			}

			target := translate.Read(plan.SPL, resp.Output)
			targetFilters := filterExprs(target)
			targetRows := splTypedBoolRows(tc.Rows)
			t.Logf("actual read-back SPL plan: %s", plan.Dump(target))
			t.Logf("actual read-back SPL filters: %s", dumpExprs(targetFilters))
			if tc.ID == "negated_boolean_null" {
				t.Log("read-back row model: source bool Flag encoded only for SPL as string \"true\"/\"false\"; null and omission preserved")
			}
			if len(targetFilters) == 0 {
				t.Errorf("read-back SPL has no filter; output=%q", resp.Output)
			} else if got := keptByPlan(targetFilters, targetRows); !reflect.DeepEqual(got, tc.Kept) {
				t.Errorf("read-back SPL kept rows %v, want %v", got, tc.Kept)
			}
			assertNoOpaqueOrIdentity(t, target, targetFilters)
			if len(targetFilters) > 0 && !reflect.DeepEqual(exprReads(targetFilters), wantReads) {
				t.Errorf("read-back field reads %v, want %v", exprReads(targetFilters), wantReads)
			}

			if tc.ID == "minimized_threshold" {
				assertThresholdMutation(t, gotSource[0], tc.Rows, tc.Kept)
			}
			if tc.ID == "negated_numeric_null" {
				assertUnguardedNotMutation(t, gotSource[0], tc.Rows, tc.Kept)
			}
		})
	}
	if rows != 47 {
		t.Fatalf("fixture row count %d, want 47", rows)
	}
	for _, tc := range fixture.Failures {
		t.Run("failure_"+tc.ID, func(t *testing.T) {
			got := Convert(Request{Source: "kql", Target: "spl", Query: tc.Query})
			if got.Status != "error" || got.Output != "" || got.Beside != "" {
				t.Fatalf("failure contract not met: %+v", got)
			}
			for _, c := range got.Carried {
				if c.Place != nil {
					t.Fatalf("failure has target place: %+v", c)
				}
			}
		})
	}
}

func filterExprs(q *plan.Query) []plan.Expr {
	var out []plan.Expr
	if q == nil || q.Root == nil {
		return out
	}
	for _, s := range q.Root.Stages {
		if f, ok := s.(*plan.Filter); ok {
			out = append(out, f.Cond)
		}
	}
	return out
}

// The JSON AST is mapped to only the public plan nodes named by the fixture.
func oracleAST(raw json.RawMessage) ([]plan.Expr, error) {
	var list []json.RawMessage
	if len(raw) > 0 && raw[0] == '[' {
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, err
		}
	} else {
		list = []json.RawMessage{raw}
	}
	out := make([]plan.Expr, 0, len(list))
	for _, r := range list {
		e, err := oracleExpr(r)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}
func oracleExpr(raw json.RawMessage) (plan.Expr, error) {
	var n map[string]json.RawMessage
	if err := json.Unmarshal(raw, &n); err != nil {
		return nil, err
	}
	if b := n["field"]; b != nil {
		var s string
		_ = json.Unmarshal(b, &s)
		return plan.F(s), nil
	}
	if b := n["int"]; b != nil {
		var x json.Number
		d := json.NewDecoder(strings.NewReader(string(b)))
		d.UseNumber()
		_ = d.Decode(&x)
		return &plan.Lit{Kind: plan.Int, Text: string(b)}, nil
	}
	if b := n["string"]; b != nil {
		var s string
		_ = json.Unmarshal(b, &s)
		return plan.Str(s), nil
	}
	if b := n["op"]; b != nil {
		var op string
		_ = json.Unmarshal(b, &op)
		if op == "not" {
			x, e := oracleExpr(n["value"])
			if e != nil {
				return nil, e
			}
			return &plan.Not{X: x}, nil
		}
		l, e := oracleExpr(n["left"])
		if e != nil {
			return nil, e
		}
		r, e := oracleExpr(n["right"])
		if e != nil {
			return nil, e
		}
		switch op {
		case "and":
			return plan.AndOf(l, r), nil
		case "or":
			return plan.OrOf(l, r), nil
		case "+", "-", "*", "/", "%":
			return &plan.Arith{Op: op, L: l, R: r}, nil
		case ">":
			return &plan.Cmp{Op: plan.Gt, L: l, R: r}, nil
		case ">=":
			return &plan.Cmp{Op: plan.Ge, L: l, R: r}, nil
		case "==":
			return &plan.Cmp{Op: plan.Eq, L: l, R: r}, nil
		default:
			return nil, fmt.Errorf("unsupported authored op %q", op)
		}
	}
	if b := n["call"]; b != nil {
		var fn string
		_ = json.Unmarshal(b, &fn)
		if fn == "iif" {
			fn = plan.FnIf
		}
		if fn == "array_length" {
			fn = plan.FnArrayLen
		}
		var rawArgs []json.RawMessage
		_ = json.Unmarshal(n["args"], &rawArgs)
		args := make([]plan.Expr, len(rawArgs))
		for i, a := range rawArgs {
			x, e := oracleExpr(a)
			if e != nil {
				return nil, e
			}
			args[i] = x
		}
		return &plan.Call{Fn: fn, Native: fn, Lang: plan.KQL, Args: args}, nil
	}
	if b := n["index"]; b != nil {
		var m map[string]json.RawMessage
		_ = json.Unmarshal(b, &m)
		x, e := oracleExpr(m["array"])
		if e != nil {
			return nil, e
		}
		k, e := oracleExpr(m["index"])
		if e != nil {
			return nil, e
		}
		return &plan.Index{X: x, Key: k}, nil
	}
	return nil, fmt.Errorf("unrecognized expected AST %s", raw)
}

type kqlTruthPair struct{ t, f plan.Expr }

// kqlTruthT is a bounded, independent projection of the authored source AST
// into the KQL two-valued selection predicate required by Filter. It does not
// call the production Truth/TNot/Simplify implementation.
func kqlTruthT(e plan.Expr) (plan.Expr, error) {
	pair, err := kqlTruth(e)
	if err != nil {
		return nil, err
	}
	return pair.t, nil
}

func kqlTruth(e plan.Expr) (kqlTruthPair, error) {
	switch x := e.(type) {
	case *plan.Cmp:
		falseExpr := plan.Expr(&plan.Not{X: x, Strict: x.Op != plan.Eq})
		return kqlTruthPair{t: x, f: falseExpr}, nil
	case *plan.Field:
		return kqlTruthPair{t: x, f: &plan.Not{X: x, Strict: true}}, nil
	case *plan.Not:
		inner, err := kqlTruth(x.X)
		if err != nil {
			return kqlTruthPair{}, err
		}
		return kqlTruthPair{t: inner.f, f: inner.t}, nil
	case *plan.And:
		ts, fs := make([]plan.Expr, len(x.Items)), make([]plan.Expr, len(x.Items))
		for i, item := range x.Items {
			pair, err := kqlTruth(item)
			if err != nil {
				return kqlTruthPair{}, err
			}
			ts[i], fs[i] = pair.t, pair.f
		}
		return kqlTruthPair{t: plan.AndOf(ts...), f: plan.OrOf(fs...)}, nil
	case *plan.Or:
		ts, fs := make([]plan.Expr, len(x.Items)), make([]plan.Expr, len(x.Items))
		for i, item := range x.Items {
			pair, err := kqlTruth(item)
			if err != nil {
				return kqlTruthPair{}, err
			}
			ts[i], fs[i] = pair.t, pair.f
		}
		return kqlTruthPair{t: plan.OrOf(ts...), f: plan.AndOf(fs...)}, nil
	default:
		return kqlTruthPair{}, fmt.Errorf("unsupported authored Boolean node %T (%s)", e, plan.DumpExpr(e))
	}
}

func assertAuthoredPredicateValues(t *testing.T, rows []map[string]any, exprs []plan.Expr, predicate map[string]any, stages map[string][]any) {
	t.Helper()
	if len(predicate) > 0 {
		if len(exprs) != 1 {
			t.Fatalf("predicate_values provided for %d expressions", len(exprs))
		}
		for _, row := range rows {
			id := row["id"].(string)
			want, ok := predicate[id]
			if !ok {
				t.Errorf("authored predicate_values missing row %q", id)
				continue
			}
			if got := sourceResult(evalMode(exprs[0], row, false)); !reflect.DeepEqual(got, want) {
				t.Errorf("authored source predicate for %s = %#v; fixture says %#v", id, got, want)
			}
		}
	}
	if len(stages) > 0 {
		if len(exprs) == 0 {
			t.Fatal("stage_values without authored expressions")
		}
		for _, row := range rows {
			id := row["id"].(string)
			want, ok := stages[id]
			if !ok || len(want) != len(exprs) {
				t.Errorf("authored stage_values for %q missing or has wrong length", id)
				continue
			}
			for i, expr := range exprs {
				if got := sourceResult(evalMode(expr, row, false)); !reflect.DeepEqual(got, want[i]) {
					t.Errorf("authored source stage %d for %s = %#v; fixture says %#v", i, id, got, want[i])
				}
			}
		}
	}
}

func sourceResult(v oracleValue) any {
	if v.unknown {
		return nil
	}
	return v.v
}

// The v3 fixture declares only Flag as a typed KQL bool column. SPL's text
// form encodes present booleans as lowercase strings; all other cells and
// fields retain their authored values for read-back evaluation.
func splTypedBoolRows(rows []map[string]any) []map[string]any {
	out := make([]map[string]any, len(rows))
	for i, row := range rows {
		copy := make(map[string]any, len(row))
		for key, value := range row {
			copy[key] = value
		}
		if value, ok := copy["Flag"].(bool); ok {
			if value {
				copy["Flag"] = "true"
			} else {
				copy["Flag"] = "false"
			}
		}
		out[i] = copy
	}
	return out
}

func eval(e plan.Expr, row map[string]any) oracleValue { return evalMode(e, row, true) }
func evalMode(e plan.Expr, row map[string]any, planLogic bool) oracleValue {
	switch x := e.(type) {
	case *plan.Field:
		v, ok := row[x.Name]
		if !ok || v == nil {
			return unknown()
		}
		return known(v)
	case *plan.Lit:
		if x.Kind == plan.Int {
			var n int64
			_, err := fmt.Sscan(x.Text, &n)
			if err != nil {
				panic(err)
			}
			return known(n)
		}
		if x.Kind == plan.String {
			return known(x.Text)
		}
		if x.Kind == plan.Bool {
			return known(x.Text == "true")
		}
		if x.Kind == plan.Null {
			return unknown()
		}
	case *plan.Cmp:
		l, r := evalMode(x.L, row, planLogic), evalMode(x.R, row, planLogic)
		if l.unknown || r.unknown {
			// Kusto equality to a non-null value is false when either operand
			// is null; two null values and ordered comparisons remain unknown.
			if !planLogic && x.Op == plan.Eq {
				if l.unknown && r.unknown {
					return unknown()
				}
				return known(false)
			}
			return unknown()
		}
		switch x.Op {
		case plan.Eq:
			if isNumeric(l.v) && isNumeric(r.v) {
				return known(number(l.v) == number(r.v))
			}
			return known(reflect.DeepEqual(l.v, r.v))
		case plan.Gt:
			return known(number(l.v) > number(r.v))
		case plan.Ge:
			return known(number(l.v) >= number(r.v))
		case plan.Lt:
			return known(number(l.v) < number(r.v))
		case plan.Le:
			return known(number(l.v) <= number(r.v))
		}
	case *plan.In:
		left := evalMode(x.X, row, planLogic)
		if left.unknown {
			return known(false)
		}
		for _, item := range x.Items {
			right := evalMode(item, row, planLogic)
			if right.unknown {
				continue
			}
			if x.CI {
				_, leftString := left.v.(string)
				_, rightString := right.v.(string)
				if leftString || rightString {
					panic("oracle: case-insensitive string membership is not modeled")
				}
			}
			equal := evalMode(&plan.Cmp{Op: plan.Eq, L: x.X, R: item}, row, planLogic)
			if !equal.unknown && equal.v == true {
				return known(true)
			}
		}
		return known(false)
	case *plan.Arith:
		l, r := evalMode(x.L, row, planLogic), evalMode(x.R, row, planLogic)
		if l.unknown || r.unknown {
			return unknown()
		}
		a, b := number(l.v), number(r.v)
		switch x.Op {
		case "+":
			return known(a + b)
		case "-":
			return known(a - b)
		case "*":
			return known(a * b)
		case "/":
			if b == 0 {
				return unknown()
			}
			return known(a / b)
		case "%":
			if b == 0 {
				return unknown()
			}
			return known(math.Mod(a, b))
		}
	case *plan.And:
		unk := false
		for _, it := range x.Items {
			v := evalMode(it, row, planLogic)
			if !v.unknown && v.v == false {
				return known(false)
			}
			unk = unk || v.unknown
		}
		if unk {
			return unknown()
		}
		return known(true)
	case *plan.Or:
		unk := false
		for _, it := range x.Items {
			v := evalMode(it, row, planLogic)
			if !v.unknown && v.v == true {
				return known(true)
			}
			unk = unk || v.unknown
		}
		if unk {
			return unknown()
		}
		return known(false)
	case *plan.Not:
		v := evalMode(x.X, row, planLogic)
		if v.unknown {
			if x.Strict {
				return known(false)
			}
			if planLogic {
				return known(true)
			}
			return unknown()
		}
		return known(!truth(v.v))
	case *plan.IsNull:
		return known(evalMode(x.X, row, planLogic).unknown)
	case *plan.IsEmpty:
		v := evalMode(x.X, row, planLogic)
		return known(v.unknown || v.v == nil || v.v == "")
	case *plan.Index:
		a, k := evalMode(x.X, row, planLogic), evalMode(x.Key, row, planLogic)
		if a.unknown || k.unknown {
			return unknown()
		}
		arr, ok := a.v.([]string)
		if !ok {
			return unknown()
		}
		i := int(number(k.v))
		if i < 0 || i >= len(arr) {
			return unknown()
		}
		return known(arr[i])
	case *plan.Call:
		args := make([]oracleValue, len(x.Args))
		for i, a := range x.Args {
			args[i] = evalMode(a, row, planLogic)
		}
		switch x.Fn {
		case plan.FnAbs:
			if len(args) != 1 {
				panic("unmodeled absolute-value arity")
			}
			if args[0].unknown {
				return unknown()
			}
			if !isNumeric(args[0].v) {
				panic("unmodeled non-numeric absolute value")
			}
			n := number(args[0].v)
			if math.IsNaN(n) || math.IsInf(n, 0) {
				panic("unmodeled non-finite absolute value")
			}
			return known(math.Abs(n))
		case plan.FnSplit:
			if args[0].unknown || args[1].unknown {
				return unknown()
			}
			return known(strings.Split(args[0].v.(string), args[1].v.(string)))
		case "array_length", plan.FnArrayLen:
			if args[0].unknown {
				return unknown()
			}
			return known(int64(len(args[0].v.([]string))))
		case plan.FnIf:
			if args[0].unknown || !truth(args[0].v) {
				return args[2]
			}
			return args[1]
		case plan.FnCase:
			if len(args) < 3 || len(args)%2 != 1 {
				panic("unmodeled case arity")
			}
			for i := 0; i < len(args)-1; i += 2 {
				if !args[i].unknown && truth(args[i].v) {
					return args[i+1]
				}
			}
			return args[len(args)-1]
		case plan.FnToString:
			if args[0].unknown {
				return known("")
			}
			return known(fmt.Sprint(args[0].v))
		}
	}
	panic(fmt.Sprintf("unimplemented oracle expression %T (%s)", e, plan.DumpExpr(e)))
}
func isNumeric(v any) bool {
	switch v.(type) {
	case int, int64, float64:
		return true
	default:
		return false
	}
}
func number(v any) float64 {
	switch x := v.(type) {
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case float64:
		return x
	}
	panic(fmt.Sprintf("not numeric: %T", v))
}
func dumpExprs(es []plan.Expr) string {
	parts := make([]string, len(es))
	for i, e := range es {
		parts[i] = plan.DumpExpr(e)
	}
	return strings.Join(parts, " ; ")
}
func truth(v any) bool {
	b, ok := v.(bool)
	if !ok {
		panic(fmt.Sprintf("not bool: %T", v))
	}
	return b
}
func keptByPlan(exprs []plan.Expr, rows []map[string]any) []string {
	return keptByMode(exprs, rows, true)
}
func keptByMode(exprs []plan.Expr, rows []map[string]any, planLogic bool) []string {
	var got []string
	for _, row := range rows {
		ok := true
		for _, e := range exprs {
			v := evalMode(e, row, planLogic)
			if v.unknown || !truth(v.v) {
				ok = false
				break
			}
		}
		if ok {
			got = append(got, row["id"].(string))
		}
	}
	return got
}
func exprReads(es []plan.Expr) []string {
	set := map[string]bool{}
	for _, e := range es {
		for _, s := range plan.Reads(e) {
			set[s] = true
		}
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
func assertNoOpaqueOrIdentity(t *testing.T, q *plan.Query, exprs []plan.Expr) {
	t.Helper()
	if q == nil {
		return
	}
	if len(q.Lets) > 0 {
		t.Errorf("local identities remain after InlineLets: %d", len(q.Lets))
	}
	for _, opaque := range plan.Opaques(q) {
		if opaque.Reason.Lossy() && !opaque.Carrier {
			t.Errorf("lossy opaque part leaked anywhere in plan: %s (%s)", opaque.What, opaque.Reason)
		}
	}
	// Walk every expression in every pipeline depth. q.Lets is checked above,
	// but their declaration values (including formal names) are not treated as
	// leaked execution identities.
	var fullExprs []plan.Expr
	for _, pipeline := range plan.Pipelines(q) {
		if pipeline.Source != nil {
			fullExprs = append(fullExprs, pipeline.Source.Args...)
		}
		for _, stage := range pipeline.Stages {
			fullExprs = append(fullExprs, plan.StageExprs(stage)...)
		}
	}
	if len(fullExprs) == 0 {
		fullExprs = exprs
	}
	for _, e := range fullExprs {
		plan.Walk(e, func(x plan.Expr) {
			switch y := x.(type) {
			case *plan.OpaqueExpr:
				t.Errorf("opaque expression leaked: %s", plan.DumpExpr(y))
			case *plan.Call:
				if y.Fn == "" {
					t.Errorf("unresolved call leaked: %s", plan.DumpExpr(y))
				}
				if strings.HasPrefix(strings.ToLower(y.Native), "__local_") {
					t.Errorf("generated identity leaked: %s", y.Native)
				}
			case *plan.Field:
				if strings.HasPrefix(y.Name, "__local_") && y.Name != "__local_0" {
					t.Errorf("generated identity leaked: %s", y.Name)
				}
			}
		})
	}
}

// Mutation witnesses operate on cloned returned IR and must change the finite
// result. They guard against a vacuous mutator or evaluator.
func corruptLiteral(e plan.Expr, from, to string) bool {
	changed := false
	plan.Walk(e, func(x plan.Expr) {
		if l, ok := x.(*plan.Lit); ok && l.Kind == plan.Int && l.Text == from && !changed {
			l.Text = to
			changed = true
		}
	})
	return changed
}
func assertThresholdMutation(t *testing.T, e plan.Expr, rows []map[string]any, want []string) {
	t.Helper()
	copy := plan.Copy(&plan.Query{Lang: plan.KQL, Root: &plan.Pipeline{Source: &plan.Source{}, Stages: []plan.Stage{&plan.Filter{Cond: e}}}})
	x := filterExprs(copy)[0]
	if !corruptLiteral(x, "0", "1") {
		t.Fatal("required actual returned threshold mutation site absent")
	}
	if reflect.DeepEqual(keptByPlan([]plan.Expr{x}, rows), want) {
		t.Fatal("threshold corruption was not rejected by Score=1 witness")
	}
	t.Log("actual-IR threshold mutation 0→1 rejected by Score=1 witness")
}
func assertIndexMutation(t *testing.T, e plan.Expr, rows []map[string]any, want []string) {
	t.Helper()
	copy := plan.Copy(&plan.Query{Lang: plan.KQL, Root: &plan.Pipeline{Source: &plan.Source{}, Stages: []plan.Stage{&plan.Filter{Cond: e}}}})
	x := filterExprs(copy)[0]
	changed := false
	plan.Walk(x, func(e plan.Expr) {
		if i, ok := e.(*plan.Index); ok {
			if corruptLiteral(i.Key, "2", "1") {
				changed = true
			}
		}
	})
	if !changed {
		t.Fatal("required actual returned Index key mutation site absent")
	}
	if reflect.DeepEqual(keptByPlan([]plan.Expr{x}, rows), want) {
		t.Fatal("index corruption was not rejected by two-parts witness")
	}
	t.Log("actual-IR Index-key mutation rejected by two-parts witness")
}
func assertUnguardedNotMutation(t *testing.T, e plan.Expr, rows []map[string]any, want []string) {
	t.Helper()
	copy := plan.Copy(&plan.Query{Lang: plan.KQL, Root: &plan.Pipeline{Source: &plan.Source{}, Stages: []plan.Stage{&plan.Filter{Cond: e}}}})
	x := filterExprs(copy)[0]
	changed := false
	plan.Walk(x, func(e plan.Expr) {
		if n, ok := e.(*plan.Not); ok && n.Strict {
			n.Strict = false
			changed = true
		}
	})
	if !changed {
		t.Fatal("required actual Strict null-guard mutation site absent")
	}
	if reflect.DeepEqual(keptByPlan([]plan.Expr{x}, rows), want) {
		t.Fatal("unguarded NOT corruption was not rejected by null witnesses")
	}
	t.Log("actual-IR strict-null-guard mutation rejected by explicit-null and omitted-cell witnesses")
}
