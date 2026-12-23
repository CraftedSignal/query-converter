package converter

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	spl "github.com/craftedsignal/spl-parser"
)

const splSnapshotUnsupportedPrefix = "SPL assignment snapshot: "

func snapshotRegionFailure() error {
	return fmt.Errorf("%sthe complete owned literal-key pack/extract region is required; generic JSON expressions need an explicit scalar profile.", splSnapshotUnsupportedPrefix)
}

type splSnapshotRegion struct {
	stage queryStage
	count int
}
type snapshotOwnedBinding struct {
	valueBinding
	stage string
}
type snapshotOwnedScope struct {
	scalarScope
	pipeline int
}
type splSnapshotRegionsWork struct {
	coverage      *splSearchCoverageWork
	bindings      map[string]snapshotOwnedBinding
	stages        map[string]int
	scopes        map[string]snapshotOwnedScope
	bindingCounts map[string]int
}

func (w *splSnapshotRegionsWork) spend(n int, texts ...string) error {
	if err := w.coverage.contextErr(); err != nil {
		return err
	}
	for i := 0; i < n; i++ {
		if err := w.coverage.spend(); err != nil {
			return err
		}
	}
	for _, s := range texts {
		if err := w.coverage.contextErr(); err != nil {
			return err
		}
		if err := w.coverage.chargeBytes(len(s)); err != nil {
			return err
		}
	}
	return w.coverage.contextErr()
}

// Inspect the whole original public model before any caller reparses isolated
// EVAL stages. Only complete contiguous regions can acquire snapshot semantics.
func splAssignmentSnapshotRegions(ctx context.Context, q *spl.SemanticQuery) (map[int]splSnapshotRegion, error) {
	w := splSnapshotRegionsWork{coverage: newSPLSearchCoverage(ctx), bindings: map[string]snapshotOwnedBinding{}, stages: map[string]int{}, scopes: map[string]snapshotOwnedScope{}, bindingCounts: map[string]int{}}
	regions := map[int]splSnapshotRegion{}
	if q == nil || q.Dataflow == nil {
		return regions, nil
	}
	// Most queries need no snapshot proof. Discovery still accounts for every
	// inspected edge and byte, and only recognizes an actual call token.
	candidateIDs := map[string]bool{}
	for _, b := range q.Dataflow.Bindings {
		if err := w.spend(1); err != nil {
			return nil, err
		}
		// Prefix discovery allocates no normalized source copy. Complete token
		// and ownership proofs below are mandatory before consuming any stage.
		text := strings.TrimSpace(b.Expression)
		if (len(text) < len("json_object") || !strings.EqualFold(text[:len("json_object")], "json_object")) && (len(text) < len("json_array") || !strings.EqualFold(text[:len("json_array")], "json_array")) {
			continue
		}
		ts, err := w.coverage.lexExact(b.Expression)
		if err != nil {
			return nil, err
		}
		if len(ts) > 1 && (strings.EqualFold(ts[0].text, "json_object") || strings.EqualFold(ts[0].text, "json_array")) && ts[1].kind == "LPAREN" {
			if err := w.spend(1, b.StageID); err != nil {
				return nil, err
			}
			candidateIDs[b.StageID] = true
		}
	}
	candidates := map[int]bool{}
	for i, s := range q.Dataflow.Stages {
		if err := w.spend(1); err != nil {
			return nil, err
		}
		if candidateIDs[s.ID] {
			candidates[i] = true
		}
	}
	if len(candidates) == 0 {
		if len(candidateIDs) != 0 {
			return nil, snapshotRegionFailure()
		}
		return regions, w.coverage.contextErr()
	}
	if err := w.spend(len(q.Dataflow.Stages) + len(q.Dataflow.Bindings) + len(q.Dataflow.Scopes)); err != nil {
		return nil, err
	}
	for i, s := range q.Dataflow.Stages {
		if err := w.spend(1, s.ID); err != nil {
			return nil, err
		}
		if s.ID == "" {
			return nil, snapshotRegionFailure()
		}
		if _, ok := w.stages[s.ID]; ok {
			return nil, snapshotRegionFailure()
		}
		w.stages[s.ID] = i
	}
	for id := range candidateIDs {
		index, exists := w.stages[id]
		if !exists || q.Dataflow.Stages[index].Command != "eval" {
			return nil, snapshotRegionFailure()
		}
	}
	for _, b := range q.Dataflow.Bindings {
		if err := w.spend(1, b.ID, b.StageID, b.Expression, b.Field, b.InputScopeID); err != nil {
			return nil, err
		}
		if b.ID == "" {
			return nil, snapshotRegionFailure()
		}
		if _, ok := w.bindings[b.ID]; ok {
			return nil, snapshotRegionFailure()
		}
		w.bindings[b.ID] = snapshotOwnedBinding{valueBinding{b.ID, b.Field, b.Kind, b.Expression, b.Ordinal, b.InputScopeID}, b.StageID}
		w.bindingCounts[b.StageID]++
	}
	for _, s := range q.Dataflow.Scopes {
		if err := w.spend(1+len(s.BindingIDs)+len(s.RemovedFields), s.ID, s.ParentID); err != nil {
			return nil, err
		}
		if s.ID == "" {
			return nil, snapshotRegionFailure()
		}
		if _, ok := w.scopes[s.ID]; ok {
			return nil, snapshotRegionFailure()
		}
		w.scopes[s.ID] = snapshotOwnedScope{scalarScope{s.Mode, s.ParentID, s.BindingIDs, s.RemovedFields}, s.Pipeline}
	}
	for i := 0; i < len(q.Dataflow.Stages); i++ {
		if !candidates[i] {
			continue
		}
		region, err := w.region(q.Dataflow.Stages, i)
		if err != nil {
			return nil, err
		}
		regions[i] = region
		i += region.count - 1
	}
	return regions, w.coverage.contextErr()
}

func snapshotTokensSource(ts []splSearchCoverageToken) string {
	var b strings.Builder
	for i, t := range ts {
		if i != 0 {
			b.WriteByte(' ')
		}
		b.WriteString(t.text)
	}
	return b.String()
}
func (w *splSnapshotRegionsWork) source(ts []splSearchCoverageToken) (string, error) {
	n := 0
	for _, t := range ts {
		if err := w.spend(1); err != nil {
			return "", err
		}
		if len(t.text) > limits.MaxSourceBytes-n-1 {
			return "", splSearchCoverageResource()
		}
		n += len(t.text) + 1
	}
	if err := w.coverage.chargeBytes(n); err != nil {
		return "", err
	}
	return snapshotTokensSource(ts), nil
}
func (w *splSnapshotRegionsWork) owned(s spl.DataflowStage) (valueBinding, []splSearchCoverageToken, error) {
	fail := func() (valueBinding, []splSearchCoverageToken, error) {
		return valueBinding{}, nil, snapshotRegionFailure()
	}
	if s.ID == "" || s.Command != "eval" || s.Effect != "assign" || s.Pipeline != 0 || len(s.BindingIDs) != 1 || len(s.Inputs) != 1 || s.Inputs[0].QueryPath != "" || s.Inputs[0].ScopeID == "" || s.OutputScopeID == "" || s.OutputScopeID == s.Inputs[0].ScopeID {
		return fail()
	}
	b, ok := w.bindings[s.BindingIDs[0]]
	if !ok || b.stage != s.ID || w.bindingCounts[s.ID] != 1 || b.kind != "assignment" || b.ordinal != 0 || b.inputScope != s.Inputs[0].ScopeID || !fieldName.MatchString(b.field) {
		return fail()
	}
	input, ok := w.scopes[b.inputScope]
	if !ok || input.pipeline != 0 {
		return fail()
	}
	output, ok := w.scopes[s.OutputScopeID]
	if !ok || output.pipeline != 0 || output.mode != "inherit" || output.parent != b.inputScope || len(output.bindings) != 1 || output.bindings[0] != b.id || len(output.removed) != 0 {
		return fail()
	}
	ts, err := w.coverage.lexExact(s.Source)
	if err != nil {
		return valueBinding{}, nil, err
	}
	eq := -1
	for i, t := range ts {
		if err := w.spend(1); err != nil {
			return valueBinding{}, nil, err
		}
		if t.kind == "EQ" {
			eq = i
			break
		}
	}
	if eq < 2 || len(ts) <= eq+1 || ts[0].kind != "EVAL" {
		return fail()
	}
	field, err := w.destination(ts[1:eq])
	if err != nil {
		return valueBinding{}, nil, err
	}
	if field != b.field {
		return fail()
	}
	bt, err := w.coverage.lexExact(b.expression)
	if err != nil {
		return valueBinding{}, nil, err
	}
	a, err := w.coverage.tokenKey(ts[eq+1:])
	if err != nil {
		return valueBinding{}, nil, err
	}
	bb, err := w.coverage.tokenKey(bt)
	if err != nil {
		return valueBinding{}, nil, err
	}
	if a != bb {
		return fail()
	}
	return b.valueBinding, bt, nil
}
func (w *splSnapshotRegionsWork) call(ts []splSearchCoverageToken, name string) ([][]splSearchCoverageToken, error) {
	if len(ts) < 3 || !strings.EqualFold(ts[0].text, name) || ts[1].kind != "LPAREN" || ts[len(ts)-1].kind != "RPAREN" {
		return nil, snapshotRegionFailure()
	}
	if err := w.spend(len(ts)); err != nil {
		return nil, err
	}
	args := [][]splSearchCoverageToken{}
	start, depth := 2, 0
	for i := 2; i < len(ts)-1; i++ {
		switch ts[i].kind {
		case "LPAREN":
			depth++
			if depth > 128 {
				return nil, splSearchCoverageResource()
			}
		case "RPAREN":
			depth--
			if depth < 0 {
				return nil, snapshotRegionFailure()
			}
		case "COMMA":
			if depth == 0 {
				if i == start {
					return nil, snapshotRegionFailure()
				}
				if err := w.spend(1); err != nil {
					return nil, err
				}
				args = append(args, ts[start:i])
				start = i + 1
			}
		}
	}
	if depth != 0 || start == len(ts)-1 {
		return nil, snapshotRegionFailure()
	}
	if err := w.spend(1); err != nil {
		return nil, err
	}
	args = append(args, ts[start:len(ts)-1])
	return args, nil
}
func (w *splSnapshotRegionsWork) scalar(ts []splSearchCoverageToken) (*scalarExpr, error) {
	source, err := w.source(ts)
	if err != nil {
		return nil, err
	}
	p := scalarParser{text: source, language: "spl", maxDepth: 128}
	p.next()
	x := p.expression(0)
	if p.resource {
		return nil, splSearchCoverageResource()
	}
	if p.failed || p.token != "" || x == nil {
		return nil, snapshotRegionFailure()
	}
	if err := w.scalarDepth(x, 0); err != nil {
		return nil, err
	}
	inferScalar(x, "spl", nil)
	x = normalizeScalar(x)
	if !portableScalar(x) {
		return nil, snapshotRegionFailure()
	}
	return x, nil
}
func (w *splSnapshotRegionsWork) scalarDepth(x *scalarExpr, depth int) error {
	if !scalarOwnedArity(x) {
		return snapshotRegionFailure()
	}
	if err := w.spend(1+len(x.args), x.text); err != nil {
		return err
	}
	if depth > 128 {
		return splSearchCoverageResource()
	}
	for _, arg := range x.args {
		if err := w.scalarDepth(arg, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// EVAL destinations have their own native field role. Contextual words such
// as WHERE/AND can be bare destination tokens; a WHERE-predicate identifier
// allowlist is not their grammar. The caller also matches native Binding.Field.
func (w *splSnapshotRegionsWork) destination(ts []splSearchCoverageToken) (string, error) {
	if len(ts) == 1 && fieldName.MatchString(ts[0].text) {
		return ts[0].text, nil
	}
	x, err := w.scalar(ts)
	if err != nil {
		return "", err
	}
	if x.kind != "field" || !fieldName.MatchString(x.text) {
		return "", snapshotRegionFailure()
	}
	return x.text, nil
}

func (w *splSnapshotRegionsWork) literal(ts []splSearchCoverageToken) (string, error) {
	// A key is exactly one string token, never an expression or field reference.
	if len(ts) != 1 || ts[0].kind != "QUOTED_STRING" {
		return "", snapshotRegionFailure()
	}
	x, err := w.scalar(ts)
	if err != nil {
		return "", err
	}
	if x.kind != "string" {
		return "", snapshotRegionFailure()
	}
	return x.text, nil
}
func (w *splSnapshotRegionsWork) region(stages []spl.DataflowStage, start int) (splSnapshotRegion, error) {
	fail := func() (splSnapshotRegion, error) { return splSnapshotRegion{}, snapshotRegionFailure() }
	b, ts, err := w.owned(stages[start])
	if err != nil {
		return splSnapshotRegion{}, err
	}
	if start > 0 {
		prior, pack := stages[start-1], stages[start]
		// Native PipeStage includes commands inside the preceding owned
		// rowset subquery. The original stage sequence and exact output edge
		// remain adjacent; commands inside a UNION/JOIN/APPEND own the gap.
		ordinal := pack.PipeStage == prior.PipeStage+1
		if prior.Command == "union" || prior.Command == "join" || prior.Command == "append" {
			ordinal = pack.PipeStage > prior.PipeStage
		}
		if prior.Pipeline != pack.Pipeline || !ordinal || b.inputScope != prior.OutputScopeID {
			return fail()
		}
	} else {
		input := w.scopes[b.inputScope]
		if input.mode != "input" || input.parent != "" || len(input.bindings) != 0 || len(input.removed) != 0 {
			return fail()
		}
	}
	packName := "json_object"
	if len(ts) > 0 && strings.EqualFold(ts[0].text, "json_array") {
		packName = "json_array"
	}
	args, err := w.call(ts, packName)
	if err != nil {
		return splSnapshotRegion{}, err
	}
	if len(args) < 2 || packName == "json_object" && (len(args) < 4 || len(args)%2 != 0) {
		return fail()
	}
	n := len(args)
	if packName == "json_object" {
		n /= 2
	}
	if n > len(stages)-start-1 {
		return fail()
	}
	if err := w.spend(4 * n); err != nil {
		return splSnapshotRegion{}, err
	}
	keys := make([]string, n)
	values := make([]*scalarExpr, n)
	keyIndex := map[string]int{}

	for i := 0; i < n; i++ {
		valueSource := args[i]
		if packName == "json_object" {
			key, err := w.literal(args[2*i])
			if err != nil {
				return splSnapshotRegion{}, err
			}
			if _, ok := keyIndex[key]; ok {
				return fail()
			}
			keys[i] = key
			keyIndex[key] = i
			valueSource = args[2*i+1]
		}
		values[i], err = w.scalar(valueSource)
		if err != nil {
			return splSnapshotRegion{}, err
		}
	}

	assignments := make([]fieldAssignment, n)
	destinations := map[string]bool{}
	used := map[string]bool{}
	previous := stages[start]
	for j := 1; j <= n; j++ {
		stage := stages[start+j]
		out, ts, err := w.owned(stage)
		if err != nil {
			return splSnapshotRegion{}, err
		}
		if stage.PipeStage != previous.PipeStage+1 || out.inputScope != previous.OutputScopeID {
			return fail()
		}
		extractName := "json_extract_exact"
		if packName == "json_array" {
			extractName = "json_extract"
		}
		a, err := w.call(ts, extractName)
		if err != nil {
			return splSnapshotRegion{}, err
		}
		if len(a) != 2 {
			return fail()
		}
		holder, err := w.scalar(a[0])
		if err != nil {
			return splSnapshotRegion{}, err
		}
		if holder.kind != "field" || holder.text != b.field {
			return fail()
		}
		key, err := w.literal(a[1])
		if err != nil {
			return splSnapshotRegion{}, err
		}
		index, ok := keyIndex[key]
		if packName == "json_array" {
			index, ok = snapshotArrayIndex(key, n)
			expected := j
			if j == n {
				expected = 0
			}
			ok = ok && index == expected
		}
		if !ok || used[key] || destinations[out.field] || ((out.field == b.field) != (j == n)) {
			return fail()
		}
		used[key] = true
		destinations[out.field] = true
		assignments[index] = fieldAssignment{out.field, values[index]}
		previous = stage
	}
	if len(used) != n || len(destinations) != n {
		return fail()
	}
	return splSnapshotRegion{queryStage{kind: "assign", assignmentPolicy: assignmentSnapshot, assignments: assignments}, n + 1}, nil
}

// Only one canonical literal brace index belongs to the private array format;
// no general JSONPath, missing-value or multi-path semantics are inferred.
func snapshotArrayIndex(path string, n int) (int, bool) {
	if len(path) < 3 || path[0] != '{' || path[len(path)-1] != '}' {
		return 0, false
	}
	text := path[1 : len(path)-1]
	value, err := strconv.Atoi(text)
	return value, err == nil && value >= 0 && value < n && strconv.Itoa(value) == text
}
