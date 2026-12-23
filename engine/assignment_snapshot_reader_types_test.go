package converter

import "testing"

func TestAssignmentArrayReaderKnownTypesSurviveUnknownValues(t *testing.T) {
	for _, expr := range []string{`x+"wrong"`, `x . 1`, `strcat(x,1)`, `abs(x)+"wrong"`, `abs(x) . y`, `strcat(x,"ok")+y`, `-strcat(x,"ok")`} {
		if _, err := snapshotRowExpression(`json_array(` + expr + `,1)`); err == nil {
			t.Errorf("known type contradiction accepted before rows: %s", expr)
		}
	}
}
func TestAssignmentArrayReaderUnknownValuesRemainUnknown(t *testing.T) {
	for _, tc := range []struct {
		expr string
		row  planRow
		want string
	}{
		{`x+1`, planRow{"x": float64(2)}, `[3,1]`},
		{`x . "ok"`, planRow{"x": "a"}, `["aok",1]`},
		{`strcat(x,"ok")`, planRow{"x": "a"}, `["aok",1]`},
		{`abs(x)+1`, planRow{"x": float64(-2)}, `[3,1]`},
	} {
		x, err := snapshotRowExpression(`json_array(` + tc.expr + `,1)`)
		if err != nil {
			t.Fatal(err)
		}
		if v, err := x.value(tc.row); err != nil || v != tc.want {
			t.Fatalf("valid typed finite row changed: %s -> %v %v", tc.expr, v, err)
		}
	}
}

func TestAssignmentArrayReaderDirectPackShapeSurvivesUnknownValues(t *testing.T) {
	for _, path := range []string{"{2}", "{999}"} {
		if _, err := snapshotRowExpression(`json_extract(json_array(x,1),"` + path + `")`); err == nil {
			t.Errorf("known pack arity lost beside unknown member: %s", path)
		}
	}
}
func TestAssignmentArrayReaderValidUnknownSelectionRemainsUnknown(t *testing.T) {
	for _, tc := range []struct {
		path string
		want any
	}{{"{0}", "001"}, {"{1}", float64(1)}} {
		x, err := snapshotRowExpression(`json_extract(json_array(x,1),"` + tc.path + `")`)
		if err != nil {
			t.Fatal(err)
		}
		if _, known, err := snapshotRowKnown(x); err != nil || known {
			t.Fatalf("unknown pack member became known: %v %v", known, err)
		}
		if v, err := x.value(planRow{"x": "001"}); err != nil || v != tc.want {
			t.Fatalf("valid index changed: %v %v", v, err)
		}
	}
}
