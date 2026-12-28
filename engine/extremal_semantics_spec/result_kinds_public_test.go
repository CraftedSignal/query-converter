package extremal_semantics_spec_test

import (
	"reflect"
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

func TestResultKindsPublicContract(t *testing.T) {
	var cases []publicCase
	readJSON(t, "result_kinds_future.json", &cases)
	if len(cases) != 6 {
		t.Fatalf("got %d result-kind cases, want 6", len(cases))
	}
	checkPublicContract(t, cases, "RESULT_KINDS_CAPTURE_PATH")
}

type resultKindPlanShape struct {
	PrefixSequential                                          bool
	NumericName                                               string
	NumericInput                                              identityExprShape
	ResultName, Fn, ConditionField, ConditionOp, ConditionInt string
	BranchKind, Then, Else                                    string
	Aggregate                                                 identityPlanShape
	SortField, SortNative                                     string
	Desc, NullsLast                                           bool
}

type resultKindBoundary struct {
	ID, Source, Target, Agreement string
	RequireDifference             bool
	SourceShape, TargetShape      resultKindPlanShape
}

type resultKindBoundaryCapture struct {
	ID, Source, Target, Agreement, Difference, SourceCanon, TargetCanon string
	SourceShape, TargetShape                                            resultKindPlanShape
}

// Actual parsed operands bind the source facts to the complete returned alias.
// Native auto remains a different operation on the independent digit-string rows.
func TestResultKindsTypedBoundaries(t *testing.T) {
	var cases []resultKindBoundary
	readJSON(t, "result_kinds_boundaries.json", &cases)
	if len(cases) != 7 {
		t.Fatalf("got %d typed boundaries, want 7", len(cases))
	}
	var captures []resultKindBoundaryCapture
	for _, tc := range cases {
		t.Run(tc.ID, func(t *testing.T) {
			left, right := kql.Read(tc.Source), spl.Read(tc.Target)
			original := snapshot(left, kql.Read(tc.Source))
			other := snapshot(right, spl.Read(tc.Target))
			ls, rs := resultKindShape(t, left), resultKindShape(t, right)
			if !reflect.DeepEqual(ls, tc.SourceShape) || !reflect.DeepEqual(rs, tc.TargetShape) {
				t.Fatalf("typed operands: source=%+v target=%+v; want source=%+v target=%+v", ls, rs, tc.SourceShape, tc.TargetShape)
			}
			for _, q := range []*plan.Query{left, right} {
				if err := plan.Coverage(q); err != nil {
					t.Errorf("coverage: %v", err)
				}
			}
			lc, rc := plan.Canon(left, plan.Loose{}), plan.Canon(right, plan.Loose{})
			original.check(t)
			other.check(t)
			agreement, difference := translate.Agree(plan.KQL, tc.Source, plan.SPL, tc.Target)
			captures = append(captures, resultKindBoundaryCapture{tc.ID, tc.Source, tc.Target, agreement, difference, lc, rc, ls, rs})
			if agreement != tc.Agreement || tc.RequireDifference && difference == "" || !tc.RequireDifference && difference != "" {
				t.Errorf("agreement=%q difference=%q; want %q", agreement, difference, tc.Agreement)
			}
			if (lc == rc) != (tc.Agreement == translate.Same) {
				t.Errorf("canonical boundary disagrees with source relation:\n%s\n%s", lc, rc)
			}
		})
	}
	writeCapture(t, "RESULT_KINDS_BOUNDARY_CAPTURE_PATH", captures)
}

func resultKindShape(t *testing.T, q *plan.Query) resultKindPlanShape {
	t.Helper()
	shape := resultKindPlanShape{}
	extends, aggregates, sorts := 0, 0, 0
	for _, st := range q.Root.Stages {
		switch x := st.(type) {
		case *plan.Extend:
			extends++
			if len(x.Sets) != 2 {
				t.Fatalf("unexpected prefix: %s", plan.Dump(q))
			}
			shape.PrefixSequential = x.Sequential
			shape.NumericName, shape.NumericInput = x.Sets[0].Name, identityExpr(t, x.Sets[0].Value)
			shape.ResultName = x.Sets[1].Name
			call, ok := x.Sets[1].Value.(*plan.Call)
			if !ok || call.Fn != plan.FnIf || len(call.Args) != 3 {
				t.Fatalf("unexpected conditional prefix: %s", plan.Dump(q))
			}
			shape.Fn = call.Fn
			condition, ok := call.Args[0].(*plan.Cmp)
			if !ok || condition.CI {
				t.Fatalf("unexpected condition: %s", plan.Dump(q))
			}
			field, fieldOK := condition.L.(*plan.Field)
			n, intOK := condition.R.(*plan.Lit)
			if !fieldOK || !intOK || n.Kind != plan.Int {
				t.Fatalf("unexpected conditional operands: %s", plan.Dump(q))
			}
			shape.ConditionField, shape.ConditionOp, shape.ConditionInt = field.Name, string(condition.Op), n.Text
			then, thenOK := call.Args[1].(*plan.Lit)
			otherwise, elseOK := call.Args[2].(*plan.Lit)
			if !thenOK || !elseOK || then.Kind != otherwise.Kind {
				t.Fatalf("unexpected branch operands: %s", plan.Dump(q))
			}
			switch then.Kind {
			case plan.String:
				shape.BranchKind = "string"
			case plan.Int:
				shape.BranchKind = "int"
			default:
				t.Fatalf("unexpected branch kind: %s", plan.Dump(q))
			}
			shape.Then, shape.Else = then.Text, otherwise.Text
		case *plan.Aggregate:
			aggregates++
			if x.Scope != plan.PerGroup || len(x.Keys) != 2 || len(x.Aggs) != 2 {
				t.Fatalf("unexpected aggregate: %s", plan.Dump(q))
			}
			for _, key := range x.Keys {
				shape.Aggregate.KeyNames = append(shape.Aggregate.KeyNames, key.Name)
				shape.Aggregate.Keys = append(shape.Aggregate.Keys, identityExpr(t, key.Value))
			}
			for _, agg := range x.Aggs {
				switch agg.Fn {
				case plan.AggCount:
					if len(agg.Args) != 0 || agg.Cond != nil {
						t.Fatalf("unexpected count: %s", plan.Dump(q))
					}
					shape.Aggregate.CompanionName, shape.Aggregate.CompanionFn = agg.Name, agg.Fn
				case plan.AggArgMax, plan.AggArgMin:
					if len(agg.Args) != 2 || agg.Cond != nil {
						t.Fatalf("unexpected tuple: %s", plan.Dump(q))
					}
					shape.Aggregate.TupleName, shape.Aggregate.TupleFn, shape.Aggregate.TupleNames = agg.Name, agg.Fn, agg.Names
					shape.Aggregate.Selector, shape.Aggregate.Returned = identityExpr(t, agg.Args[0]), identityExpr(t, agg.Args[1])
				default:
					t.Fatalf("unexpected aggregate kind: %s", plan.Dump(q))
				}
			}
		case *plan.Sort:
			sorts++
			if len(x.Keys) != 1 {
				t.Fatalf("unexpected final sort: %s", plan.Dump(q))
			}
			key := x.Keys[0]
			shape.Desc, shape.NullsLast = key.Desc, key.Nulls == plan.NullsLast
			expression := key.Value
			if call, ok := expression.(*plan.Call); ok {
				if call.Fn != "" || call.Lang != plan.SPL || len(call.Args) != 1 {
					t.Fatalf("unexpected sort wrapper: %s", plan.Dump(q))
				}
				shape.SortNative, expression = call.Native, call.Args[0]
			}
			field, ok := expression.(*plan.Field)
			if !ok {
				t.Fatalf("unexpected final sort operand: %s", plan.Dump(q))
			}
			shape.SortField = field.Name
		}
	}
	if extends != 1 || aggregates != 1 || sorts != 1 {
		t.Fatalf("unexpected stages: %s", plan.Dump(q))
	}
	return shape
}
