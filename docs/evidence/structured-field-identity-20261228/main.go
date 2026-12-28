// Command public-oracle replays the frozen structured-field expectations
// through the public KQL -> converter -> SPL -> SPL-reader path. Its JSON
// selector evaluator is intentionally limited to the fixture's literal
// member and integer-index selectors.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"

	converter "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

type segment struct {
	Kind  string `json:"kind"`
	Value any    `json:"value"`
}

type selector struct {
	Base     string    `json:"base"`
	Segments []segment `json:"segments"`
}

type control struct {
	Value    json.Number `json:"value"`
	Expected bool        `json:"expected"`
}

type fixtureCase struct {
	ID                string         `json:"id"`
	Record            map[string]any `json:"record"`
	Query             string         `json:"query"`
	Selector          selector       `json:"selector"`
	SelectedValue     json.Number    `json:"selected_value"`
	CollisionSelector selector       `json:"collision_selector"`
	CollisionValue    json.Number    `json:"collision_value"`
	EqualityControls  []control      `json:"equality_controls"`
}

type minimal struct {
	Query    string   `json:"query"`
	Selector selector `json:"selector"`
}

type fixture struct {
	SchemaVersion int           `json:"schema_version"`
	MinimalPair   []minimal     `json:"parse_only_minimal_pair"`
	Cases         []fixtureCase `json:"cases"`
}

type selectionResult struct {
	Selector        selector `json:"selector"`
	Selected        any      `json:"selected"`
	MatchesExpected bool     `json:"matches_expected"`
	Error           string   `json:"error,omitempty"`
}

type caseResult struct {
	ID                    string          `json:"id"`
	Expected              selector        `json:"expected_selector"`
	SourcePlan            []selector      `json:"source_plan_selectors"`
	SourceIdentityMatches bool            `json:"source_identity_matches"`
	SPLText               string          `json:"spl_text"`
	Fidelity              string          `json:"fidelity"`
	Notes                 []string        `json:"notes"`
	Carried               []string        `json:"carried"`
	ReadbackPlan          []selector      `json:"spl_readback_selectors"`
	ReadbackMatches       bool            `json:"spl_readback_identity_matches"`
	IndependentSelection  selectionResult `json:"independent_selection"`
	CollisionSelection    selectionResult `json:"collision_selection"`
	Failures              []string        `json:"failures"`
}

type pairResult struct {
	Query                 string     `json:"query"`
	Expected              selector   `json:"expected_selector"`
	SourcePlan            []selector `json:"source_plan_selectors"`
	SourceIdentityMatches bool       `json:"source_identity_matches"`
	SPLText               string     `json:"spl_text"`
	Fidelity              string     `json:"fidelity"`
	ReadbackPlan          []selector `json:"spl_readback_selectors"`
	ReadbackMatches       bool       `json:"spl_readback_identity_matches"`
	Failures              []string   `json:"failures"`
}

type report struct {
	SchemaVersion int          `json:"schema_version"`
	Cases         []caseResult `json:"cases"`
	MinimalPair   []pairResult `json:"minimal_pair"`
	FailureCount  int          `json:"failure_count"`
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: public-oracle <expectations-v1.json>")
		os.Exit(2)
	}
	data, err := os.ReadFile(os.Args[1])
	fatalIf(err)
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var f fixture
	fatalIf(dec.Decode(&f))
	if f.SchemaVersion != 1 || len(f.Cases) != 7 || len(f.MinimalPair) != 2 {
		fatalIf(fmt.Errorf("unexpected frozen fixture cardinality/schema: schema=%d cases=%d pair=%d", f.SchemaVersion, len(f.Cases), len(f.MinimalPair)))
	}

	r := report{SchemaVersion: 1}
	for _, c := range f.Cases {
		r.Cases = append(r.Cases, replayCase(c))
	}
	for _, m := range f.MinimalPair {
		r.MinimalPair = append(r.MinimalPair, replayPair(m))
	}
	for _, c := range r.Cases {
		r.FailureCount += len(c.Failures)
	}
	for _, p := range r.MinimalPair {
		r.FailureCount += len(p.Failures)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	fatalIf(enc.Encode(r))
	if r.FailureCount > 0 {
		os.Exit(1)
	}
}

func replayCase(c fixtureCase) caseResult {
	result := caseResult{ID: c.ID, Expected: c.Selector}
	actual := translate.Read(plan.KQL, c.Query)
	if actual == nil {
		result.Failures = append(result.Failures, "source reader returned nil plan")
	} else {
		result.SourcePlan = selectors(actual)
		result.SourceIdentityMatches = containsSelector(result.SourcePlan, c.Selector)
		if !result.SourceIdentityMatches {
			result.Failures = append(result.Failures, "source plan does not preserve expected selector identity")
		}
	}
	req := converter.Request{Source: plan.KQL, Target: plan.SPL, Query: c.Query}
	response, outcome := converter.ConvertWith(req, converter.Total)
	if outcome == nil {
		result.Failures = append(result.Failures, "converter returned no total translation outcome")
	} else {
		result.SPLText, result.Fidelity = outcome.Text, outcome.Fidelity
		for _, n := range outcome.Notes {
			result.Notes = append(result.Notes, n.Code+": "+n.Message)
		}
		for _, carried := range outcome.Carried {
			result.Carried = append(result.Carried, string(carried.Reason)+"/"+carried.What+": "+carried.Text)
		}
		back := translate.Read(plan.SPL, outcome.Text)
		result.ReadbackPlan = selectors(back)
		result.ReadbackMatches = containsSelector(result.ReadbackPlan, c.Selector)
		if !result.ReadbackMatches {
			result.Failures = append(result.Failures, "SPL reader plan does not preserve expected selector identity")
		}
	}
	if response.Status == "error" {
		result.Failures = append(result.Failures, "public response status is error")
	}
	result.IndependentSelection = selectAndCompare(c.Record, c.Selector, c.SelectedValue, c.EqualityControls)
	if result.IndependentSelection.Error != "" || !result.IndependentSelection.MatchesExpected {
		result.Failures = append(result.Failures, "independent JSON selection/control mismatch")
	}
	result.CollisionSelection = selectAndCompare(c.Record, c.CollisionSelector, c.CollisionValue, nil)
	if result.CollisionSelection.Error != "" || !result.CollisionSelection.MatchesExpected {
		result.Failures = append(result.Failures, "independent collision value mismatch")
	}
	return result
}

func replayPair(m minimal) pairResult {
	r := pairResult{Query: m.Query, Expected: m.Selector}
	q := translate.Read(plan.KQL, m.Query)
	r.SourcePlan = selectors(q)
	r.SourceIdentityMatches = containsSelector(r.SourcePlan, m.Selector)
	if !r.SourceIdentityMatches {
		r.Failures = append(r.Failures, "source plan does not preserve expected selector identity")
	}
	_, outcome := converter.ConvertWith(converter.Request{Source: plan.KQL, Target: plan.SPL, Query: m.Query}, converter.Total)
	if outcome == nil {
		r.Failures = append(r.Failures, "converter returned no total translation outcome")
		return r
	}
	r.SPLText, r.Fidelity = outcome.Text, outcome.Fidelity
	r.ReadbackPlan = selectors(translate.Read(plan.SPL, outcome.Text))
	r.ReadbackMatches = containsSelector(r.ReadbackPlan, m.Selector)
	if !r.ReadbackMatches {
		r.Failures = append(r.Failures, "SPL reader plan does not preserve expected selector identity")
	}
	return r
}

func selectors(q *plan.Query) []selector {
	if q == nil || q.Root == nil {
		return nil
	}
	var out []selector
	for _, stage := range q.Root.Stages {
		filter, ok := stage.(*plan.Filter)
		if !ok {
			continue
		}
		var visit func(plan.Expr)
		visit = func(e plan.Expr) {
			switch x := e.(type) {
			case *plan.Field:
				out = append(out, selector{Base: x.Name})
			case *plan.Index:
				if s, ok := indexSelector(x); ok {
					out = append(out, s)
					return
				}
				out = append(out, selector{Base: "<unsupported-index-expression>"})
			case *plan.Call:
				if explicitlyTransparentCall(x) && len(x.Args) == 1 {
					visit(x.Args[0])
					return
				}
				for _, child := range plan.Children(x) {
					visit(child)
				}
			default:
				for _, child := range plan.Children(e) {
					visit(child)
				}
			}
		}
		visit(filter.Cond)
	}
	return out
}

func explicitlyTransparentCall(x *plan.Call) bool {
	if x.Fn == plan.FnToInt || x.Fn == plan.FnToString {
		return true
	}
	return x.Fn == plan.FnParseJSON && strings.EqualFold(x.Lang, plan.SPL)
}

func indexSelector(x *plan.Index) (selector, bool) {
	base, keys, ok := indexParts(x)
	if !ok {
		return selector{}, false
	}
	return selector{Base: base, Segments: keys}, true
}

func indexParts(e plan.Expr) (string, []segment, bool) {
	switch x := e.(type) {
	case *plan.Field:
		return x.Name, nil, true
	case *plan.Call:
		if explicitlyTransparentCall(x) && len(x.Args) == 1 {
			return indexParts(x.Args[0])
		}
		return "", nil, false
	case *plan.Index:
		base, keys, ok := indexParts(x.X)
		if !ok {
			return "", nil, false
		}
		lit, ok := x.Key.(*plan.Lit)
		if !ok {
			return "", nil, false
		}
		var key segment
		switch lit.Kind {
		case plan.String:
			key = segment{Kind: "member", Value: lit.Text}
		case plan.Int:
			n, err := strconv.ParseInt(lit.Text, 10, 64)
			if err != nil {
				return "", nil, false
			}
			key = segment{Kind: "index", Value: n}
		default:
			return "", nil, false
		}
		return base, append(keys, key), true
	default:
		return "", nil, false
	}
}

func containsSelector(got []selector, want selector) bool {
	for _, s := range got {
		if selectorEqual(s, want) {
			return true
		}
	}
	return false
}

func selectorEqual(a, b selector) bool {
	return a.Base == b.Base && reflect.DeepEqual(normalizeSegments(a.Segments), normalizeSegments(b.Segments))
}

func normalizeSegments(in []segment) []segment {
	out := make([]segment, len(in))
	for i, s := range in {
		switch v := s.Value.(type) {
		case json.Number:
			if n, err := strconv.ParseInt(v.String(), 10, 64); err == nil {
				s.Value = n
			}
		case float64:
			s.Value = int64(v)
		}
		out[i] = s
	}
	return out
}

func selectAndCompare(record map[string]any, s selector, expected json.Number, controls []control) selectionResult {
	out := selectionResult{Selector: s}
	value, err := selectJSON(record, s)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	out.Selected = value
	selectedNumber, ok := value.(json.Number)
	if !ok {
		out.Error = fmt.Sprintf("selected value has unsupported type %T", value)
		return out
	}
	if selectedNumber != expected {
		out.Error = fmt.Sprintf("selected %s, expected fixture value %s", selectedNumber, expected)
		return out
	}
	out.MatchesExpected = true
	for _, c := range controls {
		got := selectedNumber == c.Value
		if got != c.Expected {
			out.MatchesExpected = false
			out.Error = fmt.Sprintf("equality to %s yielded %t, expected %t", c.Value, got, c.Expected)
			break
		}
	}
	return out
}

func selectJSON(record map[string]any, s selector) (any, error) {
	var current any = record[s.Base]
	if current == nil {
		return nil, fmt.Errorf("base %q missing", s.Base)
	}
	for _, key := range s.Segments {
		switch key.Kind {
		case "member":
			m, ok := current.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("member %q applied to %T", key.Value, current)
			}
			name, ok := key.Value.(string)
			if !ok {
				return nil, fmt.Errorf("member key has type %T", key.Value)
			}
			current = m[name]
			if current == nil {
				return nil, fmt.Errorf("member %q missing", name)
			}
		case "index":
			a, ok := current.([]any)
			if !ok {
				return nil, fmt.Errorf("index applied to %T", current)
			}
			index, ok := integer(key.Value)
			if !ok || index < 0 || index >= int64(len(a)) {
				return nil, fmt.Errorf("unsupported/out-of-range index %v", key.Value)
			}
			current = a[index]
		default:
			return nil, fmt.Errorf("unsupported selector segment kind %q", key.Kind)
		}
	}
	return current, nil
}

func integer(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case json.Number:
		i, err := strconv.ParseInt(n.String(), 10, 64)
		return i, err == nil
	default:
		return 0, false
	}
}

func fatalIf(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
}
