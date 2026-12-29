package converter

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestNativeCompleteSameLanguageQueriesPreserveExactSource(t *testing.T) {
	fixtures := map[string]string{
		"kql":   "SecurityEvent\n| where score >= 1.5\n| take 7",
		"spl":   `search index=security user="Alice" | stats count by host`,
		"eql":   `process where score >= 1.5 | head 7`,
		"fql":   `score:>=1.5+user:['Alice','Bob']`,
		"leql":  `where(name CONTAINS "cmd") limit(7)`,
		"sigma": "detection:\n  a:\n    name|contains: cmd\n  condition: a\n",
	}
	for language, query := range fixtures {
		r := convertProven(Request{Source: language, Target: language, Query: query})
		if r.Status != "success" || r.Output != query || r.Reportable {
			t.Fatalf("native %s was needlessly rewritten/refused: %+v", language, r)
		}
	}
}

func TestRichFiltersHaveIndependentExpectedSPLQueries(t *testing.T) {
	for _, f := range []struct{ source, query, want string }{
		{"kql", `T | where score >= 1.5 and user in ("Alice","Bob")`, `search index=YOUR_INDEX | where (score >= 1.5 AND (user = "Alice" OR user = "Bob"))`},
		{"eql", `any where not (score >= 1.5 or score < 2e3)`, `search index=YOUR_INDEX | where NOT ((score >= 1.5 OR score < 2000))`},
		{"leql", `where(score < 1.5 OR user != "Alice")`, `search index=YOUR_INDEX | where (score < 1.5 OR user != "Alice")`},
		{"fql", `score:>=1.5+score:<2e3`, `search index=YOUR_INDEX | where (score >= 1.5 AND score < 2000)`},
		{"sigma", "detection:\n  a:\n    name|contains: cmd\n  condition: a\n", `search index=YOUR_INDEX | where match(name, "(?is)\\A.*cmd.*\\z")`},
		{"kql", `T | where left == right`, `search index=YOUR_INDEX | where left = right`},
	} {
		r := convertProven(Request{Source: f.source, Target: "spl", Query: f.query})
		if r.Status != "warning" || r.Output != f.want || r.Reportable {
			t.Fatalf("%s %q: status=%s output=%q diagnostics=%+v want=%q", f.source, f.query, r.Status, r.Output, r.Diagnostics, f.want)
		}
		messages := ""
		for _, d := range r.Diagnostics {
			messages += d.Message + " "
		}
		if !strings.Contains(messages, "YOUR_INDEX") {
			t.Fatalf("missing explicit index-mapping instruction: %q", messages)
		}
	}
}

func TestOrderedCommonPipelinesDoNotMoveFiltersAcrossLimits(t *testing.T) {
	for _, f := range []struct{ query, want string }{
		{`T | where score > 1.5 | sort by record_id asc | take 7`, `search index=YOUR_INDEX | where score > 1.5 | sort 0 -record_id | reverse | head 7`},
		{`T | sort by record_id asc | take 7 | where score > 1.5`, `search index=YOUR_INDEX | sort 0 -record_id | reverse | head 7 | where score > 1.5`},
		{`T | where score > 1.5 | sort by score desc | project user, score`, `search index=YOUR_INDEX | where score > 1.5 | sort 0 -score | table user score`},
	} {
		r := convertProven(Request{Source: "kql", Target: "spl", Query: f.query})
		if r.Status != "warning" || r.Output != f.want {
			t.Fatalf("ordered pipeline: status=%s output=%q diagnostics=%+v want=%q", r.Status, r.Output, r.Diagnostics, f.want)
		}
	}
	r := convertProven(Request{Source: "kql", Target: "leql", Query: `T | take 7 | where score > 1.5`})
	if r.Status != "unsupported" || r.Output != "" {
		t.Fatalf("LEQL cannot move filter before earlier limit: %+v", r)
	}
}

func TestSPLSearchConstraintsAreCapturedRatherThanIgnored(t *testing.T) {
	r := convertProven(Request{Source: "spl", Target: "kql", Query: `search index=security | where score >= 1.5`})
	if r.Status != "warning" || r.Output != `Source | where score >= 1.5` {
		t.Fatalf("index envelope: %+v", r)
	}
	messages := ""
	for _, d := range r.Diagnostics {
		messages += d.Message + " "
	}
	if !strings.Contains(messages, "security") || !strings.Contains(messages, "Source") {
		t.Fatalf("lost index scope mapping: %q", messages)
	}
	bad := convertProven(Request{Source: "spl", Target: "kql", Query: `search index=security user="Alice" | where score >= 1.5`})
	if bad.Status == "warning" && !strings.Contains(bad.Output, "Alice") {
		t.Fatalf("source SEARCH filter disappeared: %+v", bad)
	}
}

func TestNullComparisonNeverBecomesANullTest(t *testing.T) {
	for _, query := range []string{`T | where x == null`, `T | where x != null`} {
		r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
		// Kusto scalar comparison with null is not isnull/isnotnull. This
		// refusal deliberately avoids guessing the target field's null model.
		if r.Status != "unsupported" || r.Output != "" {
			t.Fatalf("scalar null comparison changed semantics: %+v", r)
		}
	}
	for _, f := range []struct{ source, query string }{
		{"kql", `T | where isnull(x)`},
		{"eql", `any where ?x == null`},
		{"sigma", "detection:\n  a:\n    x: null\n  condition: a\n"},
	} {
		r := convertProven(Request{Source: f.source, Target: "spl", Query: f.query})
		if r.Status != "warning" || r.Output != `search index=YOUR_INDEX | where isnull(x)` {
			t.Fatalf("explicit null test: %+v", r)
		}
	}
}

func TestFQLDoesNotInventEndpointMatchingSemantics(t *testing.T) {
	for _, query := range []string{`name:~'two words'`, `name:*'a*'`, `name:'Alice'`, `name:['Alice','Bob']`} {
		r := convertProven(Request{Source: "fql", Target: "eql", Query: query})
		if r.Status != "unsupported" || r.Output != "" {
			t.Fatalf("endpoint-dependent FQL meaning invented: %s %+v", query, r)
		}
	}
	r := convertProven(Request{Source: "eql", Target: "fql", Query: `any where name == "a*b"`})
	if r.Status != "warning" || r.Output != `name:['a*b']` {
		t.Fatalf("exact FQL spelling: %+v", r)
	}
	r = convertProven(Request{Source: "fql", Target: "spl", Query: `name:['Alice']`})
	if r.Status != "warning" || r.Output != `search index=YOUR_INDEX | where name = "Alice"` {
		t.Fatalf("documented exact input: %+v", r)
	}
}

func TestCaseInsensitiveEqualityUsesAnExplicitMatchingOperation(t *testing.T) {
	for target, want := range map[string]string{
		"spl":   `search index=YOUR_INDEX | where match(user, "(?is)\\Aalice\\z")`,
		"eql":   `any where user in~ ("alice")`,
		"sigma": "title: Converted filter\nlogsource: {}\ndetection:\n  s0:\n    user: \"alice\"\n  condition: s0\n",
	} {
		r := convertProven(Request{Source: "kql", Target: target, Query: `T | where user =~ "alice"`})
		if r.Status != "warning" || r.Output != want {
			t.Fatalf("case-folded %s: %+v want %q", target, r, want)
		}
	}
}

func TestPortableFiltersRemainOrderedAroundNativeLimits(t *testing.T) {
	for _, f := range []struct{ source, target, query, want string }{
		{"kql", "eql", `T | where score > 1 | where score < 3`, `any where (score > 1 and score < 3)`},
		{"kql", "eql", `T | sort by record_id asc | take 7`, ""},
		{"kql", "eql", `T | sort by record_id asc | take 7 | where score > 1`, ""},
		{"spl", "kql", `search index=security | search user="Alice" | sort 0 record_id | head 7`, `Source | where user =~ "Alice" | sort by record_id asc nulls last | take 7`},
	} {
		r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
		if f.want == "" {
			if r.Status != "unsupported" || r.Output != "" {
				t.Fatalf("modern EQL cannot execute this legacy pipe: %+v", r)
			}
			continue
		}
		if r.Status != "warning" || r.Output != f.want {
			t.Fatalf("ordered filter fixture %s: %+v want %q", f.query, r, f.want)
		}
		if strings.Contains(f.query, "7") {
			var order string
			for _, d := range r.Diagnostics {
				if d.Code == "row-order" {
					order = d.Message
				}
			}
			if !strings.Contains(order, "total order") || !strings.Contains(order, "tiebreakers") {
				t.Fatalf("missing total-order assumption: %+v", r.Diagnostics)
			}
		}
		if f.source == "spl" {
			var mapping string
			for _, d := range r.Diagnostics {
				if d.Code == "data-source-mapping" {
					mapping = d.Message
				}
			}
			if !strings.Contains(mapping, "security") {
				t.Fatalf("initial scope lost: %q", mapping)
			}
		}
	}
	for _, query := range []string{`search index=security | sort 0 record_id | head 7 | search index=other`, `search index=security | sort 0 record_id | head 7 | search index=security`} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: query})
		if r.Status != "unsupported" || r.Output != "" {
			t.Fatalf("later index selector moved before limit: %+v", r)
		}
	}
}

// Exhaust a small authored domain independently of any source-to-target
// round trip. The expected predicate is written as ordinary event logic.
func TestRichOperatorsPreserveAuthoredFiniteTruthFunction(t *testing.T) {
	query := `T | where not (score < 1.5 or score >= 3e0) and user in ("Alice", "Bob") and name startswith "cmd"`
	for _, target := range []string{"eql", "spl", "leql", "sigma"} {
		r := convertProven(Request{Source: "kql", Target: target, Query: query})
		if r.Status != "warning" {
			t.Fatalf("rich %s: %+v", target, r)
		}
		parsed := parseSource(context.Background(), target, r.Output)
		if len(parsed.stages) != 1 {
			t.Fatalf("unexpected result stages: %+v", parsed.stages)
		}
		for _, score := range []float64{-2, 1.49, 1.5, 2, 2.999, 3, 2000} {
			for _, user := range []string{"Alice", "Bob", "ALICE", "Other"} {
				for _, name := range []string{"cmd", "CMD.exe", "cmd\nmore", "xcmd", "powershell", ""} {
					event := map[string]string{"score": strconv.FormatFloat(score, 'g', -1, 64), "user": user, "name": name}
					want := score >= 1.5 && score < 3 && (user == "Alice" || user == "Bob") && strings.HasPrefix(strings.ToLower(name), "cmd")
					if got := evaluateRichFilter(t, parsed.stages[0].expression, event); got != want {
						t.Fatalf("%s event%v: got%t want%t output%q", target, event, got, want, r.Output)
					}
				}
			}
		}
	}
}

func evaluateRichFilter(t *testing.T, f *filter, event map[string]string) bool {
	t.Helper()
	switch f.op {
	case "and":
		for _, c := range f.children {
			if !evaluateRichFilter(t, c, event) {
				return false
			}
		}
		return true
	case "or":
		for _, c := range f.children {
			if evaluateRichFilter(t, c, event) {
				return true
			}
		}
		return false
	case "not":
		return !evaluateRichFilter(t, f.children[0], event)
	case "isnull":
		_, present := event[f.field]
		return !present
	case "glob":
		var regex strings.Builder
		regex.WriteString("(?s)^")
		if f.ci {
			regex.WriteString("(?i)")
		}
		for _, p := range f.pattern {
			switch p.kind {
			case "star":
				regex.WriteString(".*")
			case "any":
				regex.WriteString(".")
			default:
				regex.WriteString(regexp.QuoteMeta(p.text))
			}
		}
		regex.WriteString("$")
		return regexp.MustCompile(regex.String()).MatchString(event[f.field])
	case "eq", "ne", "lt", "le", "gt", "ge":
		x, y := event[f.field], f.value
		cmp := strings.Compare(x, y)
		if f.kind == "number" {
			a, e1 := strconv.ParseFloat(x, 64)
			b, e2 := strconv.ParseFloat(y, 64)
			if e1 != nil || e2 != nil {
				t.Fatalf("bad authored number %q %q", x, y)
			}
			cmp = 0
			if a < b {
				cmp = -1
			}
			if a > b {
				cmp = 1
			}
		}
		if f.ci {
			cmp = strings.Compare(strings.ToLower(x), strings.ToLower(y))
		}
		switch f.op {
		case "eq":
			return cmp == 0
		case "ne":
			return cmp != 0
		case "lt":
			return cmp < 0
		case "le":
			return cmp <= 0
		case "gt":
			return cmp > 0
		case "ge":
			return cmp >= 0
		}
	}
	t.Fatalf("unmodeled rich test predicate %+v", f)
	return false
}

func TestPresenceIsNotSubstitutedForNullComparison(t *testing.T) {
	r := convertProven(Request{Source: "sigma", Target: "eql", Query: "detection:\n  a:\n    x|exists: true\n  condition: a\n"})
	if r.Status != "unsupported" || r.Output != "" {
		t.Fatalf("presence was changed to a null/value test: %+v", r)
	}
}

func TestQuotedFieldsPreserveTheirTypedNames(t *testing.T) {
	for _, f := range []struct{ source, target, query, want string }{
		{"kql", "spl", `T | where ['user name'] == "Alice"`, `search index=YOUR_INDEX | where 'user name' = "Alice"`},
		{"spl", "kql", `| where 'user name' = "Alice"`, `Source | where ["user name"] == "Alice"`},
	} {
		r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
		if r.Status != "warning" || r.Output != f.want {
			t.Fatalf("quoted field: %+v want %q", r, f.want)
		}
	}
}

func TestOpaqueEQLQuotedFieldsAreNotGuessedFromScalarText(t *testing.T) {
	for _, f := range []struct{ source, target, query string }{
		{"eql", "spl", "any where `user name` == \"Alice\""},
		{"kql", "eql", `T | where ['user name'] == "Alice"`},
	} {
		r := convertProven(Request{Source: f.source, Target: f.target, Query: f.query})
		if r.Status != "unsupported" || r.Output != "" {
			t.Fatalf("opaque EQL field representation became guessed output or false parser bug: %+v", r)
		}
	}
}

func TestNegativeSearchWildcardNeverBecomesAPositiveMatch(t *testing.T) {
	for _, query := range []string{`search index=security user!="Ali*"`, `search index=security user>"Ali*"`} {
		r := convertProven(Request{Source: "spl", Target: "eql", Query: query})
		if r.Status != "unsupported" || r.Output != "" {
			t.Fatalf("wildcard lost its operator/missing-value behavior: %+v", r)
		}
	}
}

func TestSPLSortGlobalDescendingReversesEachAuthoredDirection(t *testing.T) {
	for _, f := range []struct{ query, want string }{
		{`search index=x | sort 0 score desc`, `Source | sort by score desc`},
		{`search index=x | sort 0 score, user desc`, `Source | sort by score desc, user desc`},
		{`search index=x | sort 0 -score, +user desc`, `Source | sort by score asc nulls last, user desc`},
		{`search index=x | sort 0 +score, -user d`, `Source | sort by score desc, user asc nulls last`},
		{`search index=x | sort score desc`, `Source | sort by score desc | take 10000`},
		{`search index=x | sort limit=7 score desc`, `Source | sort by score desc | take 7`},
	} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: f.query})
		if r.Status != "warning" || r.Output != f.want {
			t.Fatalf("global sort direction changed: %s %+v want%q", f.query, r, f.want)
		}
	}
	for _, query := range []string{`search index=x | sort 0 score reverse=true`, `search index=x | sort 0 score desc junk`, `search index=x | sort 0 num(score) desc`} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: query})
		if (r.Status != "unsupported" && r.Status != "incomplete") || r.Output != "" {
			t.Fatalf("unknown sort arguments were ignored: %s %+v", query, r)
		}
	}
}

func TestEmptyStringPatternRetainsItsMatchingMeaning(t *testing.T) {
	for _, op := range []string{"contains_cs", "startswith_cs", "endswith_cs"} {
		r := convertProven(Request{Source: "kql", Target: "spl", Query: `T | where user ` + op + ` ""`})
		if r.Status != "warning" || r.Output != `search index=YOUR_INDEX | where match(user, "(?s)\\A.*\\z")` {
			t.Fatalf("empty string pattern became a false parser issue: %+v", r)
		}
	}
}

func TestCrossLanguageLimitsRequireAnExplicitPriorSort(t *testing.T) {
	for _, f := range []struct{ source, query string }{
		{"kql", `T | where score > 1 | take 7`},
		{"eql", `any where score > 1 | head 7`},
		{"spl", `search index=x | where score > 1 | head 7`},
		{"leql", `where(score > 1) limit(7)`},
	} {
		target := "spl"
		if f.source == target {
			target = "kql"
		}
		r := convertProven(Request{Source: f.source, Target: target, Query: f.query})
		if r.Status != "unsupported" || r.Output != "" || !strings.Contains(r.Diagnostics[0].Message, "ordering") {
			t.Fatalf("implicit ordering was silently invented: %+v", r)
		}
	}
}

func TestLEQLCalculationsNeverDisappearFromCrossLanguageOutput(t *testing.T) {
	for _, calculation := range []string{"count", "sum:bytes", "min:bytes", "max:bytes", "percentile(95):bytes", "bytes"} {
		query := `where(x = 1) calculate(` + calculation + `)`
		if ok, d := CheckCompleteness("leql", query); !ok {
			t.Fatalf("authored native calculation fixture incomplete: %s %+v", query, d)
		}
		r := convertProven(Request{Source: "leql", Target: "kql", Query: query})
		if r.Status != "unsupported" || r.Output != "" {
			t.Fatalf("calculation was discarded: %s %+v", query, r)
		}
		native := convertProven(Request{Source: "leql", Target: "leql", Query: query})
		if native.Status != "success" || native.Output != query {
			t.Fatalf("native calculation was needlessly rewritten: %+v", native)
		}
	}
}

func TestSPLSortCommaIntroducesAFieldRatherThanGlobalDirection(t *testing.T) {
	for _, f := range []struct{ query, want string }{
		{`search index=x | sort 0 score, d`, `Source | sort by score asc nulls last, d asc nulls last`},
		{`search index=x | sort 0 score,d`, `Source | sort by score asc nulls last, d asc nulls last`},
		{`search index=x | sort 0 d`, `Source | sort by d asc nulls last`},
	} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: f.query})
		if r.Status != "warning" || r.Output != f.want {
			t.Fatalf("sort field mistaken for flag: %s %+v want%q", f.query, r, f.want)
		}
	}
}

func TestSPLSearchUsesOnlyItsNativeStarWildcard(t *testing.T) {
	r := convertProven(Request{Source: "spl", Target: "kql", Query: `search index=x user="Ali?e"`})
	if r.Status != "warning" || r.Output != `Source | where user =~ "Ali?e"` {
		t.Fatalf("literal question mark became a wildcard: %+v", r)
	}
	parsed := parseSource(context.Background(), "kql", r.Output)
	for _, user := range []string{"Alice", "Ali?e", "ali?e"} {
		want := user != "Alice"
		if got := evaluateRichFilter(t, parsed.stages[0].expression, map[string]string{"user": user}); got != want {
			t.Fatalf("literal ? matched %q: got%t want%t", user, got, want)
		}
	}
	r = convertProven(Request{Source: "spl", Target: "kql", Query: `search index=x user="Ali*?"`})
	if r.Status != "warning" || r.Output != `Source | where user matches regex "(?is)\\AAli.*\\?\\z"` {
		t.Fatalf("mixed star/literal question mark: %+v", r)
	}
	for _, query := range []string{`search index=x user="Ali\\*e"`, `search index=x user="C:\\Windows\\*"`} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: query})
		if r.Status != "unsupported" || r.Output != "" {
			t.Fatalf("SEARCH wildcard backslash semantics guessed: %s %+v", query, r)
		}
	}
}

func TestSPLSearchMembershipPreservesItemMatchingPolicies(t *testing.T) {
	for _, f := range []struct{ query, want string }{
		{`search index=x user IN ("Alice")`, `Source | where user =~ "Alice"`},
		{`search index=x user IN ("Ali*", "Bob")`, `Source | where (user matches regex "(?is)\\AAli.*\\z" or user =~ "Bob")`},
		{`search index=x NOT user IN ("Ali*", "Bob")`, `Source | where ((isnull(user) or not (user matches regex "(?is)\\AAli.*\\z")) and not (user =~ "Bob"))`},
	} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: f.query})
		if r.Status != "warning" || r.Output != f.want {
			t.Fatalf("SEARCH list matching changed: %s %+v want%q", f.query, r, f.want)
		}
	}
	for _, query := range []string{`search index=x ip="10.10.10.0/24"`, `search index=x ip IN ("Alice","10.10.10.0/24")`, `search index=x ip="2001:db8::/32"`} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: query})
		if r.Status != "unsupported" || r.Output != "" {
			t.Fatalf("CIDR network membership became text equality: %s %+v", query, r)
		}
	}
	r := convertProven(Request{Source: "spl", Target: "kql", Query: `search index=x | where ip="10.10.10.0/24"`})
	if r.Status != "warning" || r.Output != `Source | where ip == "10.10.10.0/24"` {
		t.Fatalf("WHERE literal incorrectly acquired SEARCH semantics: %+v", r)
	}
}

func TestEQLPatternListsRetainEveryPatternAndWholeGroupNegation(t *testing.T) {
	for _, f := range []struct{ query, want string }{
		{`any where user like ("Ali*", "Bob*")`, `Source | where (user matches regex "(?s)\\AAli.*\\z" or user matches regex "(?s)\\ABob.*\\z")`},
		{`any where user : ("Ali*", "Bob*")`, `Source | where (user matches regex "(?is)\\AAli.*\\z" or user matches regex "(?is)\\ABob.*\\z")`},
		{`any where user like~ ("Ali*", "")`, `Source | where (user matches regex "(?is)\\AAli.*\\z" or user =~ "")`},
		{`any where not (user like ("Ali*", "Bob*"))`, `Source | where not ((user matches regex "(?s)\\AAli.*\\z" or user matches regex "(?s)\\ABob.*\\z"))`},
		{`any where user like ("Ali*")`, `Source | where user matches regex "(?s)\\AAli.*\\z"`},
	} {
		r := convertProven(Request{Source: "eql", Target: "kql", Query: f.query})
		if r.Status != "warning" || r.Output != f.want {
			t.Fatalf("EQL pattern list changed: %s %+v want%q", f.query, r, f.want)
		}
	}
}

func TestKQLDynamicPatternOperandsAreNotLiteralized(t *testing.T) {
	for _, op := range []string{"contains", "startswith_cs", "endswith"} {
		query := `T | where user ` + op + ` other`
		r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
		// With user=Alice and other=Ali, a dynamic prefix/substring matches;
		// the invented literal "other" does not. No literal output is safe.
		if r.Status != "unsupported" || r.Output != "" {
			t.Fatalf("dynamic pattern became literal text: %+v", r)
		}
		native := convertProven(Request{Source: "kql", Target: "kql", Query: query})
		if native.Status != "success" || native.Output != query {
			t.Fatalf("native dynamic pattern changed: %+v", native)
		}
	}
}

func TestSPLLikeKeepsOnlyVerifiedPercentAndUnderscorePatterns(t *testing.T) {
	r := convertProven(Request{Source: "spl", Target: "kql", Query: `search index=x | where like(user,"Ali_e%")`})
	if r.Status != "warning" || r.Output != `Source | where user matches regex "(?s)\\AAli.e.*\\z"` {
		t.Fatalf("ordinary LIKE pattern: %+v", r)
	}
	query := `search index=x | where like(path,"C:\\Windows%")`
	r = convertProven(Request{Source: "spl", Target: "kql", Query: query})
	if r.Status != "unsupported" || r.Output != "" {
		t.Fatalf("LIKE backslash/escape semantics guessed: %+v", r)
	}
	native := convertProven(Request{Source: "spl", Target: "spl", Query: query})
	if native.Status != "success" || native.Output != query {
		t.Fatalf("native LIKE rewritten: %+v", native)
	}
}

func TestAuthoredKQLScalarRegexListsRemainParserIncomplete(t *testing.T) {
	query := `T | where user matches regex ("Ali*", "Bob*")`
	if complete, _ := CheckCompleteness("kql", query); complete {
		t.Fatal("authored scalar regex list mistaken for parser-derived OR list")
	}
	r := convertProven(Request{Source: "kql", Target: "eql", Query: query})
	if r.Status != "incomplete" || r.Output != "" || r.Reportable {
		t.Fatalf("invalid authored regex list translated/reported: %+v", r)
	}
}
