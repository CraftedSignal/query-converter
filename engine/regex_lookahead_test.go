package converter

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

const lookaheadSourcePrefix = "// DATA SOURCE (spl): replace the placeholder with your data source.\n// > index=x\nSource\n"

// Authored before production: complete target text, status, notes and carried
// selector are fixed by the same-start law. Unicode is data, not a pattern mode.
var lookaheadPublicFixtures = []struct{ name, source, native string }{
	{"counterexample", `search index=x | eval strong=if(match(password,"^(?=x.*[a-z])"),"Yes","No")`, `| extend strong = iff(password matches regex "^x.*[a-z]", "Yes", "No")`},
	{"conjunction", `search index=x | eval strong=if(match(password,"^(?=.*[a-z])(?=.*[A-Z])"),"Yes","No")`, `| extend strong = iff(password matches regex "^.*[a-z]" and password matches regex "^.*[A-Z]", "Yes", "No")`},
	{"literal", `search index=x | eval strong=if(match(password,"^(?=xab)"),"Yes","No")`, `| extend strong = iff(password matches regex "^xab", "Yes", "No")`},
	{"class", `search index=x | eval strong=if(match(password,"^(?=[a-z])"),"Yes","No")`, `| extend strong = iff(password matches regex "^[a-z]", "Yes", "No")`},
	{"prefix-class", `search index=x | eval strong=if(match(password,"^(?=x[()])"),"Yes","No")`, `| extend strong = iff(password matches regex "^x[()]", "Yes", "No")`},
	{"class-delimiters", `search index=x | eval strong=if(match(password,"^(?=.*[()|])"),"Yes","No")`, `| extend strong = iff(password matches regex "^.*[()|]", "Yes", "No")`},
	{"absolute", `search index=x | eval strong=if(match(password,"\A(?=x.*[a-z])"),"Yes","No")`, `| extend strong = iff(password matches regex "\\Ax.*[a-z]", "Yes", "No")`},
	{"filter", `search index=x | where match(password,"^(?=x.*[a-z])")`, `| where password matches regex "^x.*[a-z]"`},
	{"case", `search index=x | eval strong=case(match(password,"^(?=x.*[a-z])"),"Yes",true(),"No")`, `| extend strong = case(password matches regex "^x.*[a-z]", "Yes", "No")`},
	{"and", `search index=x | where match(password,"^(?=x.*[a-z])") AND match(password,"[0-9]")`, `| where password matches regex "^x.*[a-z]" and password matches regex "[0-9]"`},
	{"or", `search index=x | where match(password,"^(?=x.*[a-z])") OR match(password,"[0-9]")`, `| where password matches regex "^x.*[a-z]" or password matches regex "[0-9]"`},
	{"strict-negation", `search index=x | where NOT match(password,"^(?=x.*[a-z])")`, `| where isnotempty(password) and not(password matches regex "^x.*[a-z]")`},
}

func TestRegexLookaheadPublic(t *testing.T) {
	var captures []map[string]any
	for _, tc := range lookaheadPublicFixtures {
		t.Run(tc.name, func(t *testing.T) {
			req := Request{Source: "spl", Target: "kql", Query: tc.source}
			r := Convert(req)
			captures = append(captures, map[string]any{"case": tc.name, "request": req, "response": r})
			wantDiagnostics := []Diagnostic{{Severity: "warning", Code: "data-source-mapping", Message: "Replace the placeholder table Source with the matching target table."}}
			if r.Output != lookaheadSourcePrefix+tc.native || r.Status != "success" || r.Fidelity != "exact" || len(r.Notes) != 0 || !reflect.DeepEqual(r.Diagnostics, wantDiagnostics) || r.Reportable || r.Tier != 2 || r.Beside != "" {
				t.Errorf("public response differs from complete authored expectation: %+v\nwant output %q", r, lookaheadSourcePrefix+tc.native)
			}
			wantCarried := []CarriedPart{{Language: "spl", Text: "index=x", Reason: "source", Why: "replace the placeholder with your data source.", Start: 0, End: 14, Place: &Place{Start: 0, End: 81}}}
			if !reflect.DeepEqual(r.Carried, wantCarried) {
				t.Errorf("source inventory changed: %+v", r.Carried)
			}
		})
	}
	if path := os.Getenv("REGEX_LOOKAHEAD_PARITY_JSONL"); path != "" {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		for _, row := range captures {
			if err := json.NewEncoder(f).Encode(row); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestRegexLookaheadPublicRows(t *testing.T) {
	// Independent PCRE source values for the original counterexample. These
	// include arbitrary Unicode strings and a successful prefix with an LF tail.
	rows := []struct {
		value string
		yes   bool
	}{
		{"ab", false}, {"xab", true}, {"xab\ntrailing", true}, {"xAB", false}, {"\nxab", false}, {"x\nab", false}, {"", false}, {"xéa", true}, {"x😀a", true}, {"x\u0301a", true}, {"x\u200ca", true}, {"x١", false},
	}
	for _, name := range []string{"counterexample", "filter", "case"} {
		for _, fixture := range lookaheadPublicFixtures {
			if fixture.name != name {
				continue
			}
			r := Convert(Request{Source: "spl", Target: "kql", Query: fixture.source})
			q := translate.Read(plan.KQL, r.Output)
			if q.Draft {
				t.Fatalf("unread target: %s", r.Output)
			}
			for _, o := range plan.Opaques(q) {
				if o.Reason.Lossy() {
					t.Fatalf("opaque target: %s", r.Output)
				}
			}
			for _, row := range rows {
				value := any(nil)
				for _, stage := range q.Root.Stages {
					switch s := stage.(type) {
					case *plan.Filter:
						value = lookaheadTargetValue(t, s.Cond, map[string]any{"password": row.value})
					case *plan.Extend:
						value = lookaheadTargetValue(t, s.Sets[0].Value, map[string]any{"password": row.value})
					}
				}
				want := any(row.yes)
				if name != "filter" {
					want = "No"
					if row.yes {
						want = "Yes"
					}
				}
				if !reflect.DeepEqual(value, want) {
					t.Errorf("%s input %q: target=%v want independent source=%v", name, row.value, value, want)
				}
			}
		}
	}
}

func lookaheadTargetValue(t *testing.T, e plan.Expr, row map[string]any) any {
	t.Helper()
	truth := func(e plan.Expr) bool { b, _ := lookaheadTargetValue(t, e, row).(bool); return b }
	switch x := e.(type) {
	case *plan.Field:
		return row[x.Name]
	case *plan.Lit:
		if x.Kind == plan.Bool {
			return x.Text == "true"
		}
		return x.Text
	case *plan.Match:
		v, ok := lookaheadTargetValue(t, x.X, row).(string)
		if !ok {
			return false
		}
		p, ok := x.Pattern.(*plan.Lit)
		if !ok || x.Kind != plan.Regex || x.CI || x.Full {
			t.Fatalf("unsupported target regex: %+v", x)
		}
		re, err := regexp.Compile(p.Text)
		if err != nil {
			t.Fatal(err)
		}
		return re.MatchString(v)
	case *plan.And:
		for _, n := range x.Items {
			if !truth(n) {
				return false
			}
		}
		return true
	case *plan.Or:
		for _, n := range x.Items {
			if truth(n) {
				return true
			}
		}
		return false
	case *plan.Not:
		return !truth(x.X)
	case *plan.IsNull:
		return lookaheadTargetValue(t, x.X, row) == nil
	case *plan.IsEmpty:
		v := lookaheadTargetValue(t, x.X, row)
		return v == nil || v == ""
	case *plan.Call:
		if x.Fn == plan.FnIf {
			if truth(x.Args[0]) {
				return lookaheadTargetValue(t, x.Args[1], row)
			}
			return lookaheadTargetValue(t, x.Args[2], row)
		}
		if x.Fn == plan.FnCase {
			for i := 0; i+1 < len(x.Args); i += 2 {
				if truth(x.Args[i]) {
					return lookaheadTargetValue(t, x.Args[i+1], row)
				}
			}
			return lookaheadTargetValue(t, x.Args[len(x.Args)-1], row)
		}
	}
	t.Fatalf("outside frozen target evaluator: %T %s", e, plan.DumpExpr(e))
	return nil
}

func TestRegexLookaheadPublicRefusals(t *testing.T) {
	for _, pattern := range []string{`^(?=.*[\W])(?=.{10,})`, `^(?=.{10,})`, `^(?=.*[^a])`, `^(?=.*[a&&b])`, `^(?=.*[a~~b])`, `^(?=.*[a[b]])`, `^(?=.*[\w])`, `^(?=.*[é])`, `^(?=(a))\1`, `(?m)^(?=.*[a-z])`, `^(?=.*[a-z])tail`, strings.Repeat(`(?=.*[a-z])`, 33)} {
		source := `search index=x | eval strong=if(match(password,"` + pattern + `"),"Yes","No")`
		if strings.HasPrefix(pattern, "(?=") {
			source = `search index=x | eval strong=if(match(password,"^` + pattern + `"),"Yes","No")`
		}
		r := Convert(Request{Source: "spl", Target: "kql", Query: source})
		if r.Status != "error" || r.Output != "" || r.Fidelity != "partial" || len(r.Notes) != 0 || len(r.Carried) != 2 || r.Carried[1].What != "regex" || r.Carried[1].Reason != "no-equivalent" || r.Carried[1].Text != strings.TrimPrefix(source, "search index=x | ") || r.Carried[1].Place != nil {
			t.Errorf("unsupported regex did not return an error with source-local carried text: %q %+v", pattern, r)
		}
	}
}
