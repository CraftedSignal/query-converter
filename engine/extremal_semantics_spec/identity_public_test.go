package extremal_semantics_spec_test

import (
	"reflect"
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

func TestIdentityTuplePublicContract(t *testing.T) {
	var cases []publicCase
	readJSON(t, "identity_future.json", &cases)
	if len(cases) != 6 {
		t.Fatalf("got %d identity cases, want 6", len(cases))
	}
	checkPublicContract(t, cases, "IDENTITY_TUPLE_CAPTURE_PATH")
}

// Full conservative envelopes protect the old unsafe lowering boundary. Their
// retained text is integrity evidence, not an execution oracle.
func TestIdentityTupleLegacyBoundary(t *testing.T) {
	var cases []publicCase
	readJSON(t, "identity_integrity.json", &cases)
	if len(cases) != 2 {
		t.Fatalf("got %d legacy controls, want 2", len(cases))
	}
	for _, tc := range cases {
		if tc.Response.Fidelity != "partial" {
			t.Fatalf("legacy boundary %q must stay partial", tc.ID)
		}
	}
	checkPublicContract(t, cases, "IDENTITY_TUPLE_INTEGRITY_CAPTURE_PATH")
}

func TestIdentityTupleReadback(t *testing.T) {
	var cases []publicCase
	readJSON(t, "identity_future.json", &cases)
	if len(cases) != 6 {
		t.Fatalf("got %d complete idioms, want 6", len(cases))
	}
	var captures []readbackCapture
	for _, tc := range cases {
		t.Run(tc.ID, func(t *testing.T) {
			agreement, difference := translate.Agree(plan.KQL, tc.Query, plan.SPL, tc.Response.Output)
			captures = append(captures, readbackCapture{tc.ID, tc.Query, tc.Response.Output, agreement, difference})
			if agreement != translate.Same || difference != "" {
				t.Errorf("agreement=%q difference=%q, want same", agreement, difference)
			}
		})
	}
	writeCapture(t, "IDENTITY_TUPLE_READBACK_CAPTURE_PATH", captures)
}

type identityExprShape struct{ Kind, Field, Op, RightKind, RightValue string }
type identityPlanShape struct {
	KeyNames                                       []string
	Keys                                           []identityExprShape
	CompanionName, CompanionFn, TupleName, TupleFn string
	TupleNames                                     []string
	Selector, Returned                             identityExprShape
}
type identityRelation struct {
	ID, Source, Target, Agreement, BoundaryKind string
	RequireDifference                           bool
	SourceShape, TargetShape                    identityPlanShape
}
type identityRelationCapture struct {
	ID, Source, Target, Agreement, Difference, SourceCanon, TargetCanon, BoundaryKind string
	SourceShape, TargetShape                                                          identityPlanShape
}

// Relations bind the independent alias/value distinction to actual parsed
// Aggregate keys and tuple operands. The collision case is admission-only;
// it makes no claim that the backend accepts the duplicate output schema.
func TestIdentityTupleRelations(t *testing.T) {
	var cases []identityRelation
	readJSON(t, "identity_relations.json", &cases)
	if len(cases) != 5 {
		t.Fatalf("got %d relations, want 5", len(cases))
	}
	var captures []identityRelationCapture
	for _, tc := range cases {
		t.Run(tc.ID, func(t *testing.T) {
			left, right := kql.Read(tc.Source), kql.Read(tc.Target)
			original := snapshot(left, kql.Read(tc.Source))
			other := snapshot(right, kql.Read(tc.Target))
			ls, rs := identityShape(t, left), identityShape(t, right)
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
			agreement, difference := translate.Agree(plan.KQL, tc.Source, plan.KQL, tc.Target)
			captures = append(captures, identityRelationCapture{tc.ID, tc.Source, tc.Target, agreement, difference, lc, rc, tc.BoundaryKind, ls, rs})
			if agreement != tc.Agreement || tc.RequireDifference && difference == "" || !tc.RequireDifference && difference != "" {
				t.Errorf("agreement=%q difference=%q; want %q", agreement, difference, tc.Agreement)
			}
			if (lc == rc) != (tc.Agreement == translate.Same) {
				t.Errorf("canonical identity disagrees with source relation:\n%s\n%s", lc, rc)
			}
		})
	}
	writeCapture(t, "IDENTITY_TUPLE_RELATION_CAPTURE_PATH", captures)
}

func identityShape(t *testing.T, q *plan.Query) identityPlanShape {
	t.Helper()
	var a *plan.Aggregate
	for _, st := range q.Root.Stages {
		if x, ok := st.(*plan.Aggregate); ok {
			if a != nil {
				t.Fatal("multiple aggregates")
			}
			a = x
		}
	}
	if a == nil || a.Scope != plan.PerGroup || len(a.Keys) != 2 || len(a.Aggs) != 2 {
		t.Fatalf("unexpected aggregate: %s", plan.Dump(q))
	}
	shape := identityPlanShape{}
	for _, key := range a.Keys {
		shape.KeyNames = append(shape.KeyNames, key.Name)
		shape.Keys = append(shape.Keys, identityExpr(t, key.Value))
	}
	for _, agg := range a.Aggs {
		switch agg.Fn {
		case plan.AggCount:
			if len(agg.Args) != 0 || agg.Cond != nil {
				t.Fatalf("unexpected count: %s", plan.Dump(q))
			}
			shape.CompanionName, shape.CompanionFn = agg.Name, agg.Fn
		case plan.AggArgMax:
			if len(agg.Args) != 2 || agg.Cond != nil {
				t.Fatalf("unexpected tuple: %s", plan.Dump(q))
			}
			shape.TupleName, shape.TupleFn, shape.TupleNames = agg.Name, agg.Fn, agg.Names
			shape.Selector, shape.Returned = identityExpr(t, agg.Args[0]), identityExpr(t, agg.Args[1])
		default:
			t.Fatalf("unexpected aggregate function %q", agg.Fn)
		}
	}
	return shape
}

func identityExpr(t *testing.T, e plan.Expr) identityExprShape {
	t.Helper()
	if f, ok := e.(*plan.Field); ok {
		return identityExprShape{Kind: "field", Field: f.Name}
	}
	if a, ok := e.(*plan.Arith); ok {
		f, field := a.L.(*plan.Field)
		n, literal := a.R.(*plan.Lit)
		if field && literal && n.Kind == plan.Int {
			return identityExprShape{Kind: "arithmetic", Field: f.Name, Op: a.Op, RightKind: "int", RightValue: n.Text}
		}
	}
	t.Fatalf("unexpected typed expression %T", e)
	return identityExprShape{}
}
