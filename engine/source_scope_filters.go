package converter

import (
	"fmt"
	"strconv"
	"strings"
)

// These are deployment mapping placeholders, never inferred event fields or
// materialized helper columns. A mapped source tag must already be present in
// matching source/target schemas and identify each disjoint physical dataset.
type filterSourceMapping struct {
	field   string
	entries []filterSourceEntry
}
type filterSourceEntry struct{ kind, name, value string }
type sourceFilterArm struct {
	key          string
	predicate    *filter
	cost         int
	operandBytes int
}
type sourceFilterWork struct{ remaining int }

func (w *sourceFilterWork) charge(n int) {
	if n < 0 || n > w.remaining {
		panic(&conversionResourceError{"Source-union filter lowering exceeded its cumulative semantic proof budget."})
	}
	w.remaining -= n
}

func (m *filterSourceMapping) warning() string {
	parts := []string{fmt.Sprintf("Replace source field placeholder %s with an existing non-null scalar string metadata field in matching source and target event schemas; this conversion does not add a field", m.field)}
	for _, entry := range m.entries {
		parts = append(parts, fmt.Sprintf("map %s source %q to the field value placeholder %s", entry.kind, entry.name, entry.value))
	}
	return strings.Join(parts, "; ") + ". Values must be distinct and identify exactly the mapped disjoint physical datasets, covering every event once. All union inputs and mapped target events must have identical complete field schemas, field presence, scalar types and null/empty-string conventions. Normalize heterogeneous inputs before using this filter; a native event predicate does not reproduce KQL outer-union missing-string filling or type-suffixed columns. Preserve every event field. An unmapped source must not match these values."
}

func filterScopeTarget(target string) bool {
	return target == "sigma" || target == "eql" || target == "fql" || target == "leql"
}

// Lower only filter/UNION plans. OR preserves a bag union of disjoint datasets;
// repeated physical datasets additionally require disjoint accepted event sets.
func lowerFilterSourceUnion(p parsedSource, target string) (parsedSource, *filterSourceMapping, error) {
	if !filterScopeTarget(target) || len(p.selector.names) == 0 && !hasPlanBranches(p) {
		return p, nil, nil
	}
	if err := validateKnownFilterTypes(p, target); err != nil {
		return p, nil, err
	}
	if err := validateUnionTypes(p, target); err != nil {
		return p, nil, err
	}
	w := &sourceFilterWork{remaining: limits.SemanticProofNodes}
	m := &filterSourceMapping{}
	slots := map[string]int{}
	usedFields := map[string]bool{}
	var inspect func(*filter) (int, int)
	inspect = func(f *filter) (int, int) {
		if f == nil {
			return 0, 0
		}
		w.charge(1)
		n := 1
		bytes := len(f.field) + len(f.value)
		if f.kind == "number" {
			bytes = len(f.field) + len(numericLiteralFor(f.value, target))
		}
		if f.op == "glob" {
			bytes = len(f.field)
			for _, token := range f.pattern {
				bytes += len(token.text)
			}
		}
		usedFields[f.field] = true
		if f.kind == "field" {
			usedFields[f.value] = true
		}
		for _, c := range f.children {
			count, text := inspect(c)
			n += count
			bytes += text
		}
		return n, bytes
	}
	var collect func(parsedSource) ([]sourceFilterArm, error)
	collect = func(plan parsedSource) ([]sourceFilterArm, error) {
		w.charge(1)
		if !plan.complete || plan.invalid != "" || plan.unsupported != "" || plan.selector.kind != "kql" && plan.selector.kind != "spl" {
			return nil, fmt.Errorf("A source-union branch has no complete owned physical dataset and filter plan.")
		}
		arms := []sourceFilterArm{}
		for _, name := range scopeSourceNames(plan.selector) {
			w.charge(1)
			if name == "" {
				return nil, fmt.Errorf("A source-union branch needs an explicit physical dataset mapping.")
			}
			key := physicalSourceMapKey(plan.selector, name)
			if _, ok := slots[key]; !ok {
				slots[key] = len(m.entries)
				m.entries = append(m.entries, filterSourceEntry{kind: plan.selector.kind, name: name, value: "YOUR_SOURCE_" + strconv.Itoa(len(m.entries)+1)})
			}
			arms = append(arms, sourceFilterArm{key: key, cost: 1})
		}
		for _, stage := range plan.stages {
			w.charge(1)
			if stage.renamePolicy != "" || len(stage.renameUnbound) != 0 {
				return nil, fmt.Errorf("An original source-union RENAME obligation remains unresolved.")
			}
			if reason := structuredFieldMappingReason(stage.fieldAccesses); reason != "" {
				return nil, fmt.Errorf("%s", reason)
			}
			switch stage.kind {
			case "filter":
				if stage.expression == nil {
					return nil, fmt.Errorf("A source-union filter has no complete predicate.")
				}
				if err := validateFilter(lowerFilterTruth(stage.expression, target), target); err != nil {
					return nil, err
				}
				cost, operandBytes := inspect(stage.expression)
				for i := range arms {
					w.charge(cost + 1)
					arms[i].cost += cost + 1
					arms[i].operandBytes += operandBytes
					if arms[i].predicate == nil {
						arms[i].predicate = stage.expression
					} else {
						arms[i].predicate = group("and", arms[i].predicate, stage.expression)
					}
				}
			case "union":
				if len(stage.branches) == 0 {
					return nil, fmt.Errorf("A source-union stage has no owned input branches.")
				}
				for _, branch := range stage.branches {
					more, err := collect(branch)
					if err != nil {
						return nil, err
					}
					w.charge(len(more))
					arms = append(arms, more...)
				}
			default:
				return nil, fmt.Errorf("The %s target cannot preserve the %s stage inside this source union as a native event filter.", target, stage.kind)
			}
		}
		return arms, nil
	}
	arms, err := collect(p)
	if err != nil {
		return p, nil, err
	}
	if len(arms) == 0 {
		return p, nil, fmt.Errorf("The source union has no complete dataset occurrences.")
	}
	m.field = "YOUR_SOURCE_FIELD"
	for n := 2; usedFields[m.field]; n++ {
		w.charge(1)
		m.field = "YOUR_SOURCE_FIELD_" + strconv.Itoa(n)
	}
	// Raw field/string bytes and normalized numeric bytes bound native output.
	// Check repeated common text before BDD keys or emitted copies allocate it.
	// Native output validation still enforces the exact encoded byte ceiling.
	expandedBytes := 0
	for _, arm := range arms {
		bytes := arm.operandBytes + len(m.field) + len(m.entries[slots[arm.key]].value)
		if bytes > SourceByteLimit(target)-expandedBytes {
			panic(&conversionResourceError{"Source-union expanded target text exceeds the target parser's native byte budget."})
		}
		expandedBytes += bytes
	}
	bdd := newTruthBDD()
	accepted := map[string]int{}
	parts := make([]*filter, 0, len(arms))
	for _, arm := range arms {
		w.charge(arm.cost + 1)
		predicate := arm.predicate
		if predicate == nil {
			predicate = &filter{op: "constant", value: "true", kind: "bool"}
		}
		set := bdd.formula(predicate, "", false)
		if previous := accepted[arm.key]; bdd.apply('&', previous, set) != 0 {
			return p, nil, fmt.Errorf("Repeated-source UNION branches need proved disjoint event matches; a single native %s filter cannot preserve repeated matches.", target)
		}
		accepted[arm.key] = bdd.apply('|', accepted[arm.key], set)
		guard := &filter{op: "eq", field: m.field, kind: "string", value: m.entries[slots[arm.key]].value, truthPolicy: "sigma"}
		if arm.predicate == nil {
			parts = append(parts, guard)
		} else {
			parts = append(parts, group("and", guard, arm.predicate))
		}
	}
	expression := parts[0]
	if len(parts) > 1 {
		expression = group("or", parts...)
	}
	p.selector = selector{}
	p.expression = expression
	p.stages = []queryStage{{kind: "filter", expression: expression}}
	return p, m, nil
}
