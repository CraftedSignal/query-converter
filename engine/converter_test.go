package converter

import (
	"context"
	"encoding/json"
	"math/big"
	"strings"
	"testing"
)

// These are authored equivalents over present, non-null scalar fields. Outputs
// are hand-derived, so changing grouping, literal kind or case policy breaks them.
var sourceFixtures = map[string]string{
	"eql":   `any where user == "Alice" and (host == "box" or count == 7)`,
	"kql":   `Events | where user == "Alice" and (host == "box" or count == 7)`,
	"spl":   `| where user = "Alice" AND (host = "box" OR count = 7)`,
	"fql":   `user:['Alice']+(host:['box'],count:7)`,
	"leql":  `where(user = "Alice" AND (host = "box" OR count = 7))`,
	"sigma": "title: Example\nlogsource: {}\ndetection:\n  a:\n    user|cased: Alice\n  b:\n    host|cased: box\n  c:\n    count: 7\n  condition: a and (b or c)\n",
}

func TestConvertsEverySourceToExactEQL(t *testing.T) {
	for source, query := range sourceFixtures {
		t.Run(source, func(t *testing.T) {
			r := convertProven(Request{ID: 41, Source: source, Target: "eql", Query: query})
			want := `any where (user == "Alice" and (host == "box" or count == 7))`
			if source == "eql" {
				want = query
			}
			if r.Status != conversionStatus(source, "eql") || r.Output != want || r.Reportable || r.ID != 41 {
				t.Fatalf("conversion = %+v", r)
			}
			if len(r.Versions) != 6 || (source != "eql" && len(r.Diagnostics) == 0) {
				t.Fatalf("missing provenance/caveat: %+v", r)
			}
		})
	}
}

func TestEmitsEveryTargetSyntax(t *testing.T) {
	wants := map[string]string{
		"eql":   sourceFixtures["eql"],
		"kql":   `Source | where (user == "Alice" and (host == "box" or count == 7))`,
		"spl":   `search index=YOUR_INDEX | where (user = "Alice" AND (host = "box" OR count = 7))`,
		"fql":   `(user:['Alice']+(host:['box'],count:7))`,
		"leql":  `where((user = "Alice" AND (host = "box" OR count = 7)))`,
		"sigma": "title: Converted filter\nlogsource: {}\ndetection:\n  s0:\n    user|cased: \"Alice\"\n  s1:\n    host|cased: \"box\"\n  s2:\n    count: 7\n  condition: (s0 and (s1 or s2))\n",
	}
	for target, want := range wants {
		t.Run(target, func(t *testing.T) {
			r := convertProven(Request{Source: "eql", Target: target, Query: sourceFixtures["eql"]})
			if r.Status != conversionStatus("eql", target) || r.Output != want {
				t.Fatalf("conversion = %+v; want %q", r, want)
			}
		})
	}
}

func TestMappingWarningsDescribeOnlyActualTarget(t *testing.T) {
	for _, fixture := range []struct {
		source, target string
		want, absent   []string
	}{
		{"kql", "spl", []string{"index", "YOUR_INDEX", "Events"}, []string{"Sigma", "KQL output", "logsource", "table Source"}},
		{"eql", "kql", []string{"placeholder", "Source", "table"}, []string{"Sigma", "logsource"}},
		{"kql", "sigma", []string{"empty", "logsource", "data source"}, []string{"KQL output", "placeholder", "table Source"}},
	} {
		t.Run(fixture.source+"-"+fixture.target, func(t *testing.T) {
			response := convertProven(Request{Source: fixture.source, Target: fixture.target, Query: sourceFixtures[fixture.source]})
			if response.Status != "warning" {
				t.Fatalf("conversion: %+v", response)
			}
			messages := map[string]string{}
			for _, d := range response.Diagnostics {
				messages[d.Code] = d.Message
			}
			for _, assumption := range []string{"field names", "scalar types", "Case", "numeric range", "precision"} {
				if !strings.Contains(messages["schema-assumptions"], assumption) {
					t.Fatalf("missing %q assumption: %q", assumption, messages["schema-assumptions"])
				}
			}
			mapping := messages["data-source-mapping"]
			for _, want := range fixture.want {
				if !strings.Contains(mapping, want) {
					t.Fatalf("missing target instruction %q: %q", want, mapping)
				}
			}
			for _, absent := range fixture.absent {
				if strings.Contains(mapping, absent) {
					t.Fatalf("unrelated target instruction %q: %q", absent, mapping)
				}
			}
		})
	}
}

func TestSchemaWarningsDistinguishModeledAndUnverifiedNullProfiles(t *testing.T) {
	for _, source := range []string{"kql", "spl", "sigma", "eql", "fql", "leql"} {
		t.Run(source, func(t *testing.T) {
			r := convertProven(Request{Source: source, Target: "kql", Query: sourceFixtures[source]})
			if source == "kql" {
				return // Native pass-through needs no cross-language assumptions.
			}
			if r.Output == "" {
				t.Fatalf("fixture did not translate: %+v", r)
			}
			message := ""
			for _, d := range r.Diagnostics {
				if d.Code == "schema-assumptions" {
					message = d.Message
				}
			}
			unverified := source == "eql" || source == "fql" || source == "leql"
			if strings.Contains(message, "non-null") != unverified {
				t.Fatalf("null policy warning disagrees with profile %q: %q", source, message)
			}
		})
	}
}

func TestRejectsSemanticLoss(t *testing.T) {
	fixtures := []struct{ source, target, query string }{
		{"eql", "kql", `any where length(user) == 5`},
		{"kql", "eql", `Events | extend user = "Alice" | where user == "Alice"`},
		{"kql", "spl", `Events | where user == "Alice" | summarize dcount(user)`},
		{"spl", "eql", `| where user="Alice" | stats count`},
		{"fql", "eql", `user:~'Alice'`},
		{"fql", "eql", `user:'Ali*'`},
		{"eql", "leql", `any where enabled == true`},
		{"eql", "fql", `any where user == other`},
		{"kql", "spl", `Events | where user == null`},
	}
	for _, f := range fixtures {
		t.Run(f.source+"/"+f.query, func(t *testing.T) {
			r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
			if r.Status != "unsupported" || r.Output != "" || !r.Reportable {
				t.Fatalf("unsafe conversion: %+v", r)
			}
		})
	}
}

func TestIncompleteAndResourcesNeverReport(t *testing.T) {
	for _, f := range []struct{ source, query string }{
		{"eql", `any where user ==`}, {"eql", `any where user == "Alice`},
		{"kql", `Events | where user == "Alice" and`}, {"spl", `| where (user="Alice"`},
		{"fql", `user:`}, {"leql", `where(user = )`},
		{"sigma", "detection:\n  a:\n    user|cased: Alice\n  condition: a and\n"},
	} {
		r := convertProven(Request{Source: f.source, Target: "eql", Query: f.query})
		if r.Status != "incomplete" || r.Reportable || r.Output != "" {
			t.Fatalf("draft uploaded: %s %q %+v", f.source, f.query, r)
		}
		if complete, _ := CheckCompleteness(f.source, f.query); complete {
			t.Fatalf("draft considered complete: %q", f.query)
		}
	}
	for _, query := range []string{"", "  \n", strings.Repeat("é", MaxSourceBytes/2+1), string([]byte{0xff})} {
		r := convertProven(Request{Source: "eql", Target: "kql", Query: query})
		if r.Reportable || r.Output != "" {
			t.Fatalf("resource/empty reportable: %+v", r)
		}
		if complete, _ := CheckCompleteness("eql", query); complete {
			t.Fatal("resource/empty considered complete")
		}
	}
}

func TestCompletenessUsesParserForBalancedGarbageAndAllowsUnsupportedComplete(t *testing.T) {
	for _, source := range []string{"eql", "kql", "spl", "sigma", "fql", "leql", "unknown"} {
		if ok, _ := CheckCompleteness(source, "((((("+strings.Repeat("a", 10)); ok {
			t.Fatalf("%s draft accepted", source)
		}
	}
	for source, query := range sourceFixtures {
		if ok, d := CheckCompleteness(source, query); !ok {
			t.Fatalf("valid %s incomplete: %+v", source, d)
		}
	}
	if ok, _ := CheckCompleteness("eql", `any where user == "Alice" | head 1`); !ok {
		t.Fatal("valid unsupported pipe must be source-complete")
	}
	if ok, _ := CheckCompleteness("eql", `any where user == )`); ok {
		t.Fatal("balanced garbage accepted")
	}
}

func TestSameLanguageStillValidates(t *testing.T) {
	r := convertProven(Request{Source: "eql", Target: "eql", Query: `any where user ==`})
	if r.Status != "incomplete" || r.Output != "" {
		t.Fatalf("unvalidated copy: %+v", r)
	}
}

func TestResponseJSONContract(t *testing.T) {
	b, err := json.Marshal(convertProven(Request{ID: 7, Source: "eql", Target: "fql", Query: `any where user == "Alice"`}))
	if err != nil {
		t.Fatal(err)
	}
	var r map[string]any
	json.Unmarshal(b, &r)
	if r["id"] != float64(7) || r["output"] != "user:['Alice']" || r["reportable"] != false || r["diagnostics"] == nil || r["versions"] == nil {
		t.Fatalf("contract: %s", b)
	}
}

func TestBooleanLiteralStaysNativeAndQuotedBooleanStaysString(t *testing.T) {
	for target, want := range map[string]string{
		"eql":   `any where enabled == true`,
		"kql":   `Source | where enabled == true`,
		"fql":   `enabled:true`,
		"sigma": "title: Converted filter\nlogsource: {}\ndetection:\n  s0:\n    enabled: true\n  condition: s0\n",
	} {
		r := convertProven(Request{Source: "eql", Target: target, Query: `any where enabled == true`})
		if r.Status != conversionStatus("eql", target) || r.Output != want {
			t.Fatalf("bool %s: %+v", target, r)
		}
	}
	for source, query := range map[string]string{
		"eql": `any where enabled == "true"`, "kql": `Events | where enabled == "true"`,
		"fql": `enabled:['true']`, "leql": `where(enabled="true")`, "spl": `| where enabled="true"`,
		"sigma": "detection:\n  s:\n    enabled|cased: 'true'\n  condition: s\n",
	} {
		r := convertProven(Request{Source: source, Target: "eql", Query: query})
		if r.Output != `any where enabled == "true"` {
			t.Fatalf("string bool %s: %+v", source, r)
		}
	}
}

func TestLiteralEscapingAndNumericKinds(t *testing.T) {
	for _, f := range []struct{ query, target, want string }{
		{`any where user == "O'Reilly"`, "fql", `user:['O\'Reilly']`},
		{`any where user == "A\"B"`, "kql", `Source | where user == "A\"B"`},
		{`any where user == "é🙂"`, "leql", `where(user = "é🙂")`},
		{`any where code == "007"`, "sigma", "title: Converted filter\nlogsource: {}\ndetection:\n  s0:\n    code|cased: \"007\"\n  condition: s0\n"},
		{`any where count == -7`, "fql", `count:-7`},
		{`any where count == 9007199254740991`, "fql", `count:9007199254740991`},
	} {
		r := convertProven(Request{Source: "eql", Target: f.target, Query: f.query})
		if r.Status != "warning" || r.Output != f.want {
			t.Fatalf("literal %q: %+v want %q", f.query, r, f.want)
		}
	}
}

// Sigma canonicalizes numeric text, including trailing-zero integers. Keep the
// original published regression inputs while checking the expanded exact-number
// contract and standalone SPL envelope with independently authored expectations.
func TestSigmaRoundIntegersCrossBothWays(t *testing.T) {
	sigma := func(field, value string) string {
		return "title: Converted filter\nlogsource: {}\ndetection:\n  s0:\n    " + field + ": " + value + "\n  condition: s0\n"
	}
	for _, f := range []struct{ source, target, field, value, query, want string }{
		{"sigma", "eql", "EventID", "20", sigma("EventID", "20"), `any where EventID == 2e1`},
		{"sigma", "spl", "LogonType", "10", sigma("LogonType", "10"), `search index=YOUR_INDEX | where LogonType = 10`},
		{"sigma", "fql", "count", "-100", sigma("count", "-100"), `count:-1e2`},
		{"eql", "sigma", "EventID", "4720", `any where EventID == 4720`, sigma("EventID", "4720")},
		{"spl", "sigma", "LogonType", "10", `| where LogonType = 10`, sigma("LogonType", "10")},
		{"eql", "sigma", "count", "9007199254740990", `any where count == 9007199254740990`, sigma("count", "9007199254740990")},
		{"sigma", "eql", "count", "1.5", sigma("count", "1.5"), `any where count == 15e-1`},
		{"sigma", "eql", "count", "1e16", sigma("count", "1e16"), `any where count == 1e16`},
		{"sigma", "eql", "count", "-9007199254740992", sigma("count", "-9007199254740992"), `any where count == -9007199254740992`},
	} {
		t.Run(f.source+"-"+f.target+"-"+f.value, func(t *testing.T) {
			r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
			if r.Status != "warning" || r.Output != f.want || r.Reportable {
				t.Fatalf("%s>%s %q: %+v want %q", f.source, f.target, f.query, r, f.want)
			}
			profileWarning := false
			for _, d := range r.Diagnostics {
				profileWarning = profileWarning || d.Code == "schema-assumptions"
			}
			if !profileWarning {
				t.Fatal("numeric conversion omitted its deployment profile warning")
			}
			parsed := parseSource(context.Background(), f.target, r.Output)
			e := parsed.expression
			if f.target == "spl" {
				if parsed.selector.kind != "spl" || parsed.selector.name != "YOUR_INDEX" || len(parsed.stages) != 1 || parsed.stages[0].kind != "filter" {
					t.Fatalf("target lost its standalone WHERE stage: %+v", parsed)
				}
				e = parsed.stages[0].expression
			}
			if !parsed.complete || e == nil || e.op != "eq" || e.kind != "number" || e.field != f.field {
				t.Fatalf("target lost typed numeric equality: %+v", parsed)
			}
			// math/big is independent of the converter's decimalKey and emitter.
			// Three present, non-null scalar rows have authored truth values.
			sourceValue, ok := new(big.Rat).SetString(f.value)
			if !ok {
				t.Fatal("invalid authored numeric value")
			}
			targetValue, ok := new(big.Rat).SetString(e.value)
			if !ok || sourceValue.Cmp(targetValue) != 0 {
				t.Fatalf("exact value changed: %s to %s", f.value, e.value)
			}
			for i, row := range []string{f.value, "0", "3.25"} {
				cell, ok := new(big.Rat).SetString(row)
				if !ok {
					t.Fatal("invalid authored row")
				}
				want := i == 0
				if (sourceValue.Cmp(cell) == 0) != want || (targetValue.Cmp(cell) == 0) != want {
					t.Fatalf("row %s changed match result; want %t", row, want)
				}
			}
		})
	}
}

func TestPunctuationAndUnicodeSeparatorsStayLiteralAcrossTargets(t *testing.T) {
	for _, value := range []string{"a<b", "a>b", "a&b", "a\u2028b", "a\u2029b"} {
		for _, target := range []string{"eql", "kql", "spl", "fql", "leql", "sigma"} {
			t.Run(target+"/"+value, func(t *testing.T) {
				r := convertProven(Request{Source: "eql", Target: target, Query: `any where user == "` + value + `"`})
				if r.Status != conversionStatus("eql", target) || r.Reportable || r.Output == "" {
					t.Fatalf("ordinary literal became a parser issue: %+v", r)
				}
				// Punctuation belongs verbatim in every target. Unlike query
				// string grammars, YAML also accepts Unicode escape notation.
				if target != "sigma" || strings.ContainsAny(value, "<>&") {
					if !strings.Contains(r.Output, value) {
						t.Fatalf("literal %q was unnecessarily escaped: %q", value, r.Output)
					}
				}
				parsed := parseSource(context.Background(), target, r.Output)
				if len(parsed.stages) == 0 || parsed.stages[0].expression == nil || parsed.stages[0].expression.kind != "string" || parsed.stages[0].expression.value != value {
					t.Fatalf("literal changed: %q -> %+v", value, parsed.expression)
				}
			})
		}
	}
}

func TestDeclaredBackslashAndControlLiteralBoundaries(t *testing.T) {
	quote := convertProven(Request{Source: "eql", Target: "leql", Query: `any where user == "a\"b"`})
	if quote.Status != "warning" || quote.Output != `where(user = 'a"b')` {
		t.Errorf("LEQL quote must use the other delimiter: status %s output %q", quote.Status, quote.Output)
	}
	for _, query := range []string{`any where user == "a'b\"c"`, `any where user == "C:\\"`} {
		r := convertProven(Request{Source: "eql", Target: "leql", Query: query})
		if r.Status != "unsupported" || r.Output != "" {
			t.Errorf("LEQL unsafe quote form should be refused: status %s output %q", r.Status, r.Output)
		}
	}
	for _, target := range []string{"eql", "kql", "spl", "leql"} {
		r := convertProven(Request{Source: "eql", Target: target, Query: `any where user == "C:\\temp"`})
		if r.Status != conversionStatus("eql", target) || r.Reportable {
			t.Errorf("supported backslash %s: %+v", target, r)
			continue
		}
		parsed := parseSource(context.Background(), target, r.Output)
		if len(parsed.stages) == 0 || parsed.stages[0].expression == nil || parsed.stages[0].expression.value != `C:\temp` {
			t.Fatalf("backslash changed for %s: %+v", target, parsed.expression)
		}
	}
	for _, value := range []string{"a\x01b", "a\bb", "a\fb", "a\vb", "a\x1fb", "a\x7fb", "a\u0085b"} {
		for _, target := range []string{"kql", "spl", "fql", "leql", "sigma"} {
			r := convertProven(Request{Source: "eql", Target: target, Query: `any where user == "` + value + `"`})
			if r.Status != "unsupported" || r.Output != "" {
				t.Errorf("control %q for %s escaped declared boundary: %+v", value, target, r)
			}
		}
	}
}

func TestConservativeUnsupportedAndCompleteResources(t *testing.T) {
	for _, f := range []struct{ source, query string }{
		{"fql", `name:['Alice','Bob']`},
		{"kql", `Events | where user matches regex "^Al[ice]+$"`},
		{"sigma", "detection:\n  s:\n    user|cased: Alice\n  timeframe: 5m\n  condition: s\n"},
	} {
		r := convertProven(Request{Source: f.source, Target: "eql", Query: f.query})
		if r.Status != "unsupported" || r.Output != "" || !r.Reportable {
			t.Fatalf("lossy %s %q: %+v", f.source, f.query, r)
		}
	}
	q := `any where ` + strings.Repeat("(", 201) + `user == "Alice"` + strings.Repeat(")", 201)
	r := convertProven(Request{Source: "eql", Target: "fql", Query: q})
	if r.Status != "error" || r.Reportable || len(r.Diagnostics) == 0 || r.Diagnostics[0].Code != "resource-limit" {
		t.Fatalf("nesting: %+v", r)
	}
}

func TestServerCompletenessRefusesSkippedSigmaDocuments(t *testing.T) {
	query := sourceFixtures["sigma"] + "---\ncorrelation:\n  type: event_count\n  rules: [other]\n  timespan: 5m\n  condition: {gte: 5}\n"
	if ok, _ := CheckCompleteness("sigma", query); ok {
		t.Fatal("ignored correlation document made reportable")
	}
	r := convertProven(Request{Source: "sigma", Target: "eql", Query: query})
	if r.Reportable || r.Output != "" {
		t.Fatalf("partial file: %+v", r)
	}
}

func TestJSONBridgeRejectsMalformedRequestsAndPreservesGeneration(t *testing.T) {
	for _, input := range []string{`{`, `{"id":1,"source":"eql","target":"fql","query":2}`, `{"source":"eql","target":"fql","query":"x","extra":true}`, `{} {}`, `{"query":"\ud800"}`, `{"query":"\udfff"}`, strings.Repeat(" ", 128*1024+1)} {
		var r Response
		if err := json.Unmarshal([]byte(ConvertJSON(input)), &r); err != nil {
			t.Fatal(err)
		}
		if r.Status != "error" || r.Reportable || r.Output != "" || r.Diagnostics[0].Code != "invalid-request" {
			t.Fatalf("invalid request: %+v", r)
		}
	}
	var r Response
	json.Unmarshal([]byte(ConvertJSON(`{"id":22,"source":"eql","target":"fql","query":"any where user == \"Alice\""}`)), &r)
	if r.ID != 22 || r.Output != "user:['Alice']" {
		t.Fatalf("bridge: %+v", r)
	}
	json.Unmarshal([]byte(ConvertJSON(`{"id":23,"source":"eql","target":"leql","query":"any where user == \"\ud83d\ude42\""}`)), &r)
	if r.Output != `where(user = "🙂")` {
		t.Fatalf("valid surrogate pair changed: %+v", r)
	}
}

func TestAllLanguagePairsPreserveAuthoredTruthFunction(t *testing.T) {
	for source, query := range sourceFixtures {
		for target := range sourceFixtures {
			r := convertProven(Request{Source: source, Target: target, Query: query})
			if r.Status != conversionStatus(source, target) {
				t.Fatalf("%s -> %s: %+v", source, target, r)
			}
			parsed := parseSource(context.Background(), target, r.Output)
			for bits := 0; bits < 8; bits++ {
				user, host, count := "Other", "other", "8"
				if bits&1 != 0 {
					user = "Alice"
				}
				if bits&2 != 0 {
					host = "box"
				}
				if bits&4 != 0 {
					count = "7"
				}
				// Independently authored truth function over present typed scalars.
				want := user == "Alice" && (host == "box" || count == "7")
				if got := evaluateFilter(t, parsed.stages[0].expression, map[string]string{"user": user, "host": host, "count": count}); got != want {
					t.Fatalf("%s -> %s assignment %03b: got %t want %t", source, target, bits, got, want)
				}
			}
		}
	}
}

func evaluateFilter(t *testing.T, f *filter, event map[string]string) bool {
	t.Helper()
	if f == nil {
		t.Fatal("missing filter")
		return false
	}
	switch f.op {
	case "eq":
		return event[f.field] == f.value
	case "and":
		for _, c := range f.children {
			if !evaluateFilter(t, c, event) {
				return false
			}
		}
		return true
	case "or":
		for _, c := range f.children {
			if evaluateFilter(t, c, event) {
				return true
			}
		}
		return false
	default:
		t.Fatalf("unexpected target operation %q", f.op)
		return false
	}
}

func conversionStatus(source, target string) string {
	if source == target {
		return "success"
	}
	return "warning"
}
