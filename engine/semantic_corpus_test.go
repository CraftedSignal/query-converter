package converter

// This corpus is a finite, authored contract, not a claim about entire vendor
// languages. Its expected query templates do not call the converter's parsers,
// IR, numeric normalization, matching helpers, or emitters. Parameters exercise
// literal values, types, grouping, matching policies and ordered operations.

import (
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"testing"
)

const corpusTotal = 21 * 65536
const corpusSeed uint64 = 0x63726166746564

var corpusLanguages = [...]string{"eql", "kql", "spl", "fql", "leql", "sigma"}
var corpusFamilies = [...]string{
	"integer-comparisons", "decimal-exponent-comparisons", "typed-exact-strings", "native-booleans",
	"and-or-grouping", "or-and-grouping", "independent-negation", "membership",
	"case-folded-equality", "string-patterns", "explicit-null-tests", "field-references",
	"ordered-filter-sort-limit", "projection-filter-order", "multi-source-pipelines", "capability-boundaries",
	"assignment-evaluation-order", "aggregate-null-defaults", "branch-local-union-bags", "lexical-let-bindings", "bounded-join-multiplicity",
}

type corpusTexts [6]string
type corpusFixture struct {
	source, want          corpusTexts
	alternative           corpusTexts
	refusal               map[int]string
	profileRefusal        map[int]bool
	variant               string
	rowOrder              bool
	nullDomain            *corpusNullDomain
	pairWant              map[[2]int]string
	sourcePolicies        map[int]string
	gap                   map[int]string
	physicalSources       map[int][]string
	unusedPhysicalSources map[int][]string
}
type corpusCase struct {
	Index, Family         int
	Variant               string
	Request               Request
	Want                  string
	Alternatives          []string
	Refusal               string
	RowOrder              bool
	RefusalKind           string
	NullDomain            *corpusNullDomain
	NullProfile           string
	SourcePolicy          string
	Gap                   string
	PhysicalSources       []string
	UnusedPhysicalSources []string
}

// SplitMix64 is only a deterministic parameter permutation. Each pair's field
// identifier also contains the specimen number, guaranteeing distinct queries
// even when the small literal/operator domains happen to repeat.
func corpusMix(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// The six wrappers are independently authored syntax fixtures. Sigma entries
// contain their complete document because selection names and conditions are
// part of the concrete expected result.
func corpusFilters(expressions corpusTexts, variant string) corpusFixture {
	f := corpusFixture{variant: variant}
	for i, expression := range expressions {
		if expression == "" {
			continue
		}
		switch i {
		case 0:
			f.source[i], f.want[i] = "any where "+expression, "any where "+expression
		case 1:
			f.source[i], f.want[i] = "CorpusEvents | where "+expression, "Source | where "+expression
		case 2:
			f.source[i], f.want[i] = "search index=corpus_events | where "+expression, "search index=YOUR_INDEX | where "+expression
		case 3:
			f.source[i], f.want[i] = expression, expression
		case 4:
			f.source[i], f.want[i] = "where("+expression+")", "where("+expression+")"
		case 5:
			f.source[i] = "title: Corpus source\nlogsource: {}\ndetection:\n" + expression
			f.want[i] = "title: Converted filter\nlogsource: {}\ndetection:\n" + expression
		}
	}
	return f
}

func corpusScalar(field, value string, operator int, variant string) corpusFixture {
	// These are a finite five-row grammar table, not a general expression emitter.
	ops := [...]struct{ ordinary, fql, sigma string }{
		{"==", ":", ""}, {">", ":>", "|gt"}, {">=", ":>=", "|gte"}, {"<", ":<", "|lt"}, {"<=", ":<=", "|lte"},
	}
	op := ops[operator]
	equality := op.ordinary
	if operator == 0 {
		equality = "="
	}
	return corpusFilters(corpusTexts{
		field + " " + op.ordinary + " " + value,
		field + " " + op.ordinary + " " + value,
		field + " " + equality + " " + value,
		field + op.fql + value,
		field + " " + equality + " " + value,
		fmt.Sprintf("  s0:\n    %s%s: %s\n  condition: s0\n", field, op.sigma, value),
	}, variant+"/"+op.ordinary)
}

func corpusFixtureAt(family, specimen int, seed uint64) corpusFixture {
	mixed := corpusMix(seed ^ uint64(family)<<48 ^ uint64(specimen))
	x := fmt.Sprintf("c%d_%d_x", family, specimen)
	y := fmt.Sprintf("c%d_%d_y", family, specimen)
	z := fmt.Sprintf("c%d_%d_z", family, specimen)
	n := int(mixed%1999) - 999
	a, b, c := strconv.Itoa(n), strconv.Itoa(n+2), strconv.Itoa(n+4)
	sigma := func(selections, condition string) string { return selections + "  condition: " + condition + "\n" }
	switch family {
	case 0:
		return corpusScalar(x, a, int(mixed/1999%5), "signed-integer")
	case 1:
		forms := []string{fmt.Sprintf("%d.25", n), fmt.Sprintf("%de2", n), fmt.Sprintf("%d.125e-2", n), fmt.Sprintf("%d.5E+1", n)}
		value, operator := forms[mixed%4], int(mixed/4%5)
		f := corpusScalar(x, value, operator, fmt.Sprintf("numeric-spelling-%d", mixed%4))
		// SPL's documented numeric token is decimal, not scientific notation.
		// The generated rational denominators divide 10^6 exactly; arithmetic
		// independently supplies its concrete native source/target spelling.
		rational, ok := new(big.Rat).SetString(value)
		if !ok {
			panic("invalid authored decimal")
		}
		plain := rational.FloatString(6)
		spl := x + " " + [...]string{"=", ">", ">=", "<", "<="}[operator] + " " + plain
		f.source[2], f.want[2] = "search index=corpus_events | where "+spl, "search index=YOUR_INDEX | where "+spl
		return f
	case 2:
		// Quoted Boolean/numeric/null spellings must remain strings. Literal
		// punctuation and Unicode also occur without regex/wildcard semantics.
		values := []string{"true", "false", "007", "null", "Alice", "é🙂", "a<b&>"}
		value := values[mixed%uint64(len(values))]
		q := `"` + value + `"`
		return corpusFilters(corpusTexts{x + " == " + q, x + " == " + q, x + " = " + q, x + ":['" + value + "']", x + " = " + q,
			sigma(fmt.Sprintf("  s0:\n    %s|cased: %s\n", x, q), "s0")}, "quoted-"+value)
	case 3:
		value := []string{"false", "true"}[mixed%2]
		f := corpusFilters(corpusTexts{x + " == " + value, x + " == " + value, x + " = " + value + "()", x + ":" + value, "",
			sigma(fmt.Sprintf("  s0:\n    %s: %s\n", x, value), "s0")}, "native-"+value)
		f.refusal = map[int]string{4: "LEQL comparisons have no native Boolean literal operand"}
		return f
	case 4, 5, 6:
		// The pinned SPL SEARCH grammar does not accept negative comparison
		// bounds in this grouped source form. Keep this finite null-policy
		// family inside that parser boundary; signed literals remain covered by
		// the other comparison families, and the domain still checks absent,
		// null, below, equal and above values independently.
		if family == 6 && n < 0 {
			n = -n
			a, b, c = strconv.Itoa(n), strconv.Itoa(n+2), strconv.Itoa(n+4)
		}
		selections := fmt.Sprintf("  s0:\n    %s|gte: %s\n  s1:\n    %s|lt: %s\n  s2:\n    %s: %s\n", x, a, y, b, z, c)
		if family == 4 {
			return corpusFilters(corpusTexts{
				fmt.Sprintf("(%s >= %s and (%s < %s or %s == %s))", x, a, y, b, z, c),
				fmt.Sprintf("(%s >= %s and (%s < %s or %s == %s))", x, a, y, b, z, c),
				fmt.Sprintf("(%s >= %s AND (%s < %s OR %s = %s))", x, a, y, b, z, c),
				fmt.Sprintf("(%s:>=%s+(%s:<%s,%s:%s))", x, a, y, b, z, c),
				fmt.Sprintf("(%s >= %s AND (%s < %s OR %s = %s))", x, a, y, b, z, c),
				sigma(selections, "(s0 and (s1 or s2))"),
			}, "A-and-(B-or-C)")
		}
		if family == 5 {
			return corpusFilters(corpusTexts{
				fmt.Sprintf("(%s >= %s or (%s < %s and %s == %s))", x, a, y, b, z, c),
				fmt.Sprintf("(%s >= %s or (%s < %s and %s == %s))", x, a, y, b, z, c),
				fmt.Sprintf("(%s >= %s OR (%s < %s AND %s = %s))", x, a, y, b, z, c),
				fmt.Sprintf("(%s:>=%s,(%s:<%s+%s:%s))", x, a, y, b, z, c),
				fmt.Sprintf("(%s >= %s OR (%s < %s AND %s = %s))", x, a, y, b, z, c),
				sigma(selections, "(s0 or (s1 and s2))"),
			}, "A-or-(B-and-C)")
		}
		f := corpusFilters(corpusTexts{
			fmt.Sprintf("not ((%s >= %s or (%s < %s and %s == %s)))", x, a, y, b, z, c),
			fmt.Sprintf("not ((%s >= %s or (%s < %s and %s == %s)))", x, a, y, b, z, c),
			fmt.Sprintf("NOT ((%s >= %s OR (%s < %s AND %s = %s)))", x, a, y, b, z, c),
			fmt.Sprintf("not ((%s:>=%s,(%s:<%s+%s:%s)))", x, a, y, b, z, c),
			fmt.Sprintf("NOT ((%s >= %s OR (%s < %s AND %s = %s)))", x, a, y, b, z, c),
			sigma(selections, "not ((s0 or (s1 and s2)))"),
		}, "not-(A-or-(B-and-C))")
		// Independently authored De Morgan dual: !(A || (B && C)) is
		// !A && (!B || !C). Both concrete spellings are valid over the
		// explicit present/non-null scalar domain of this family.
		f.alternative = corpusFilters(corpusTexts{
			fmt.Sprintf("(not (%s >= %s) and (not (%s < %s) or not (%s == %s)))", x, a, y, b, z, c),
			fmt.Sprintf("(not (%s >= %s) and (not (%s < %s) or not (%s == %s)))", x, a, y, b, z, c),
			fmt.Sprintf("(NOT (%s >= %s) AND (NOT (%s < %s) OR NOT (%s = %s)))", x, a, y, b, z, c),
			fmt.Sprintf("(not (%s:>=%s)+(not (%s:<%s),not (%s:%s)))", x, a, y, b, z, c),
			fmt.Sprintf("(NOT (%s >= %s) AND (NOT (%s < %s) OR NOT (%s = %s)))", x, a, y, b, z, c),
			sigma(selections, "(not (s0) and (not (s1) or not (s2)))"),
		}, "De-Morgan-dual").want
		// SEARCH is an event-match predicate; WHERE is a three-valued scalar
		// predicate. Both spellings occur, with independently declared policies.
		if mixed>>12&1 == 1 {
			f.source[2] = fmt.Sprintf("search index=corpus_events NOT (%s >= %s OR (%s < %s AND %s = %s))", x, a, y, b, z, c)
		}
		f.nullDomain = &corpusNullDomain{Fields: [3]string{x, y, z}, Thresholds: [3]int64{int64(n), int64(n + 2), int64(n + 4)}}
		return f
	case 7:
		f := corpusFilters(corpusTexts{
			fmt.Sprintf("(%s == %s or %s == %s or %s == %s)", x, a, x, b, x, c),
			fmt.Sprintf("(%s == %s or %s == %s or %s == %s)", x, a, x, b, x, c),
			fmt.Sprintf("(%s = %s OR %s = %s OR %s = %s)", x, a, x, b, x, c),
			fmt.Sprintf("(%s:%s,%s:%s,%s:%s)", x, a, x, b, x, c),
			fmt.Sprintf("(%s = %s OR %s = %s OR %s = %s)", x, a, x, b, x, c),
			sigma(fmt.Sprintf("  s0:\n    %s: %s\n  s1:\n    %s: %s\n  s2:\n    %s: %s\n", x, a, x, b, x, c), "(s0 or s1 or s2)"),
		}, "three-value-membership")
		f.source = corpusTexts{fmt.Sprintf("any where %s in (%s, %s, %s)", x, a, b, c), fmt.Sprintf("CorpusEvents | where %s in (%s, %s, %s)", x, a, b, c), "", "", "", "title: Membership\ndetection:\n  values:\n    " + x + ": [" + a + ", " + b + ", " + c + "]\n  condition: values\n"}
		return f
	case 8:
		value := fmt.Sprintf("AbC%d", mixed%97)
		f := corpusFilters(corpusTexts{x + ` in~ ("` + value + `")`, x + ` =~ "` + value + `"`, x + ` = "` + value + `"`, "", x + ` = nocase("` + value + `")`,
			sigma(fmt.Sprintf("  s0:\n    %s: \"%s\"\n", x, value), "s0")}, "case-folded-exact")
		f.source[2] = "search index=corpus_events " + x + `="` + value + `"`
		f.want[2] = `search index=YOUR_INDEX | where match(` + x + `, "(?is)\\A` + value + `\\z")`
		f.refusal = map[int]string{3: "classic FQL endpoint-dependent text matching has no verified portable case-folded exact policy"}
		f.profileRefusal = map[int]bool{3: true}
		return f
	case 9:
		value := fmt.Sprintf("Ab%d", mixed%97)
		patterns := []struct{ glob, regex, kql string }{
			{value + "*", value + ".*", "startswith"}, {"*" + value + "*", ".*" + value + ".*", "contains"}, {"*" + value, ".*" + value, "endswith"}, {value + "?*", value + ".", ""},
		}
		p := patterns[mixed%4]
		if mixed%4 == 3 {
			p.regex = value + "." + ".*" // One arbitrary character, then zero or more.
		}
		ci := mixed/4%2 == 1
		flags, eqlOp, kqlOp, sigmaModifier := "(?s)", "like", p.kql+"_cs", ""
		if ci {
			flags, eqlOp, kqlOp = "(?is)", "like~", p.kql
		}
		regex := flags + `\A` + p.regex + `\z`
		quotedRegex := `"` + strings.ReplaceAll(regex, `\`, `\\`) + `"`
		f := corpusFilters(corpusTexts{
			x + " " + eqlOp + ` "` + p.glob + `"`, x + " matches regex " + quotedRegex,
			"match(" + x + ", " + quotedRegex + ")", "", x + " =~ /" + regex + "/",
			sigma(fmt.Sprintf("  s0:\n    %s|re%s: %s\n", x, sigmaModifier, quotedRegex), "s0"),
		}, fmt.Sprintf("pattern-%d/case-fold-%t", mixed%4, ci))
		if p.kql != "" {
			f.source[1] = "CorpusEvents | where " + x + " " + kqlOp + ` "` + value + `"`
		}
		f.refusal = map[int]string{3: "classic FQL wildcard matching depends on unverified endpoint-specific token semantics"}
		f.profileRefusal = map[int]bool{3: true}
		return f
	case 10:
		f := corpusFilters(corpusTexts{"?" + x + " == null", "isnull(" + x + ")", "isnull(" + x + ")", "", "",
			sigma(fmt.Sprintf("  s0:\n    %s: null\n", x), "s0")}, "explicit-null-missing-policy")
		f.refusal = map[int]string{3: "classic FQL has no verified equivalent source null/missing predicate", 4: "LEQL has no verified equivalent source null/missing predicate"}
		f.profileRefusal = map[int]bool{3: true, 4: true}
		return f
	case 11:
		f := corpusFilters(corpusTexts{x + " == " + y, x + " == " + y, x + " = " + y, "", x + " == " + y,
			sigma(fmt.Sprintf("  s0:\n    %s|fieldref: \"%s\"\n", x, y), "s0")}, "typed-field-reference")
		f.refusal = map[int]string{0: "modern Elastic EQL cannot compare one field to another field", 3: "classic FQL has no field-to-field comparison operand"}
		return f
	case 12, 13, 14:
		return corpusPipeline(family, specimen, mixed, x, y, z, a)
	case 15:
		// No general current 'unsupported' result is blessed here: these three
		// explicit target capability boundaries also have positive siblings in
		// the other families.
		f := corpusFixture{refusal: map[int]string{}}
		switch mixed % 3 {
		case 0:
			f.source[1] = "CorpusEvents | where " + x + " == true"
			f.refusal[4], f.variant = "LEQL comparisons have no native Boolean literal operand", "LEQL-native-bool"
		case 1:
			f.source[1] = "CorpusEvents | where " + x + " == " + y
			f.refusal[3], f.variant = "classic FQL has no field-to-field comparison operand", "FQL-field-reference"
		case 2:
			f.source[1] = "CorpusEvents | project " + x + ", " + y
			f.refusal[5], f.variant = "a Sigma detection filter cannot encode a tabular result projection", "Sigma-projection"
		}
		return f
	case 16, 17, 18, 19, 20:
		return corpusRichFixture(family, specimen, mixed, x, y, z, a, b)
	}
	panic("invalid corpus family")
}

func corpusPipeline(family, specimen int, mixed uint64, x, y, z, value string) corpusFixture {
	limit := strconv.Itoa(1 + int(mixed%97))
	f := corpusFixture{refusal: map[int]string{}, rowOrder: family != 13}
	direction, splDirection, eqlDirection := "asc", "+", ""
	if mixed/97%2 == 1 {
		direction, splDirection, eqlDirection = "desc", "-", "-"
	}
	kqlSort := " | sort by " + y + " " + direction + ", " + z + " asc"
	splSort := " | sort 0 " + splDirection + y + ", +" + z
	eqlSort := " | sort " + eqlDirection + y + ", " + z
	before := mixed/194%2 == 0
	if family == 12 {
		kql, spl, eql := kqlSort+" | take "+limit, splSort+" | head "+limit, eqlSort+" | head "+limit
		if before {
			kql, spl, eql = " | where "+x+" >= "+value+kql, " | where "+x+" >= "+value+spl, x+" >= "+value+eql
		} else {
			kql, spl, eql = kql+" | where "+x+" >= "+value, spl+" | where "+x+" >= "+value, "true"+eql+" | filter "+x+" >= "+value
		}
		f.source[1], f.source[2] = "CorpusEvents"+kql, "search index=corpus_events"+spl
		f.want[0], f.want[1], f.want[2] = "any where "+eql, "Source"+kql, "search index=YOUR_INDEX"+spl
		f.variant = fmt.Sprintf("filter-before-limit-%t/first-key-%s", before, direction)
		f.refusal[0] = "modern Elastic EQL provides head/tail pipes, not explicit sort or later filter pipes"
		for _, target := range []int{3, 4, 5} {
			f.refusal[target] = "this target cannot preserve the explicit ordered sort and row-limit stages"
		}
		return corpusSortNullExpectations(f, direction, kqlSort, splSort, y, z)
	}
	if family == 13 {
		projectionKQL, projectionSPL := " | project "+x+", "+y+", "+z, " | table "+x+" "+y+" "+z
		filterKQL, filterSPL := " | where "+x+" >= "+value, " | where "+x+" >= "+value
		kql, spl := projectionKQL+filterKQL, projectionSPL+filterSPL
		if before {
			kql, spl = filterKQL+projectionKQL, filterSPL+projectionSPL
		}
		f.source[1], f.source[2] = "CorpusEvents"+kql, "search index=corpus_events"+spl
		f.want[1], f.want[2] = "Source"+kql, "search index=YOUR_INDEX"+spl
		f.variant = fmt.Sprintf("filter-before-projection-%t", before)
		for _, target := range []int{0, 3, 4, 5} {
			f.refusal[target] = "this target cannot encode a tabular field projection at the authored stage"
		}
		// LEQL select() precedes WHERE. Here the predicate uses only retained
		// fields, so that native order is equivalent for both source orders.
		delete(f.refusal, 4)
		f.want[4] = "select(" + x + ", " + y + ", " + z + ") where(" + x + " >= " + value + ")"
		return f
	}
	kql := kqlSort + " | take " + limit + " | where " + x + " >= " + value
	spl := splSort + " | head " + limit + " | where " + x + " >= " + value
	if before {
		kql, spl = " | where "+x+" >= "+value+kqlSort+" | take "+limit, " | where "+x+" >= "+value+splSort+" | head "+limit
	}
	a, b := fmt.Sprintf("Dataset%dA", specimen), fmt.Sprintf("Dataset%dB", specimen)
	f.source[1], f.source[2] = "union "+a+", "+b+kql, "search (index="+a+" OR index="+b+")"+spl
	f.want[1], f.want[2] = "union Source_1, Source_2"+kql, "search (index=YOUR_INDEX_1 OR index=YOUR_INDEX_2)"+spl
	f.variant = fmt.Sprintf("two-sources/filter-before-limit-%t/first-key-%s", before, direction)
	for _, target := range []int{0, 3, 4, 5} {
		f.refusal[target] = "this target cannot carry the explicit union of physical source datasets and ordered result stages"
	}
	return corpusSortNullExpectations(f, direction, kqlSort, splSort, y, z)
}

func corpusSortNullExpectations(f corpusFixture, direction, kqlSort, splSort, y, z string) corpusFixture {
	// These concrete templates independently specify native null placement.
	// KQL defaults ASC to FIRST, while SPL places missing values LAST in both
	// directions. The source inputs stay unchanged; native pass-through is exact.
	kqlLast := " | sort by " + y + " " + direction
	if direction == "asc" {
		kqlLast += " nulls last"
	}
	kqlLast += ", " + z + " asc nulls last"
	f.want[1] = strings.Replace(f.want[1], kqlSort, kqlLast, 1)
	if direction == "asc" {
		first := " | sort 0 -" + y + ", -" + z + " | reverse"
		f.want[2] = strings.Replace(f.want[2], splSort, first, 1)
	} else {
		// These fixtures retain an open event schema. A mixed nullable-key
		// policy needs a schema before temporary ranks can be allocated without
		// overwriting an unmentioned column. Closed-schema helpers have separate
		// independently authored output and row tests.
		f.refusal[2] = "mixed first/last null ordering requires a closed input schema for lossless temporary sort ranks"
		f.profileRefusal = map[int]bool{2: true}
	}
	return f
}

func corpusCaseAt(index int, seed uint64) corpusCase {
	family := index % len(corpusFamilies)
	local := index / len(corpusFamilies)
	// Build the fixture once to enumerate its finite valid source/target pairs.
	// The specimen is local, so every global query has an independent identifier.
	f := corpusFixtureAt(family, local, seed)
	pairs := make([][2]int, 0, 36)
	for source, text := range f.source {
		if text == "" {
			continue
		}
		for target := range corpusLanguages {
			if f.want[target] != "" || f.refusal[target] != "" || f.gap[target] != "" {
				pairs = append(pairs, [2]int{source, target})
			}
		}
	}
	pair := pairs[local%len(pairs)]
	source, target := pair[0], pair[1]
	want, refusal, gap := f.want[target], f.refusal[target], f.gap[target]
	if specific, ok := f.pairWant[[2]int{source, target}]; ok {
		want = specific
	}
	if source == target {
		want, refusal, gap = f.source[source], "", ""
	}
	var alternatives []string
	if source != target && f.alternative[target] != "" {
		alternatives = []string{f.alternative[target]}
	}
	refusalKind, nullProfile := "capability", ""
	if refusal != "" && f.profileRefusal[target] {
		refusalKind = "profile"
	}
	var nullDomain *corpusNullDomain
	if f.nullDomain != nil {
		domain := *f.nullDomain
		domain.SourcePolicy = corpusDeclaredNullPolicy(source, f.source[source])
		f.variant += "/null-policy-" + domain.SourcePolicy
		nullDomain = &domain
		if !corpusVerifiedNullDialect(source) || !corpusVerifiedNullDialect(target) {
			nullProfile = "legacy EQL/FQL/LEQL scalar-null truth is an unverified backend-profile assumption"
		}
		if source != target {
			want, alternatives, refusal = corpusNegationExpected(f, domain, target)
			if refusal != "" {
				refusalKind = "profile"
			}
		}
	}
	return corpusCase{Index: index, Family: family, Variant: f.variant, SourcePolicy: f.sourcePolicies[source], Gap: gap, PhysicalSources: f.physicalSources[source], UnusedPhysicalSources: f.unusedPhysicalSources[source],
		Request: Request{ID: int64(index + 1), Source: corpusLanguages[source], Target: corpusLanguages[target], Query: f.source[source]},
		Want:    want, Alternatives: alternatives, Refusal: refusal, RefusalKind: refusalKind,
		NullDomain: nullDomain, NullProfile: nullProfile, RowOrder: f.rowOrder && source != target && refusal == ""}
}

func TestSemanticCorpusShapeAndIndependentSentinels(t *testing.T) {
	if len(corpusFamilies) != 21 || corpusTotal/len(corpusFamilies) != 65536 || corpusTotal != 1376256 {
		t.Fatal("the declared corpus must contain twenty-one families of 65,536 distinct cases")
	}
	// Literal sentinels keep the test oracle honest independently of Convert.
	f := corpusFixtureAt(4, 0, corpusSeed)
	if !strings.Contains(f.want[2], " AND (") || !strings.Contains(f.want[5], "(s0 and (s1 or s2))") {
		t.Fatal("grouping oracle lost its authored nesting")
	}
	seen, pairs := map[string]bool{}, map[string]bool{}
	for index := 0; index < 4096; index++ {
		c := corpusCaseAt(index, corpusSeed)
		key := c.Request.Source + "\x00" + c.Request.Target + "\x00" + c.Request.Query
		if seen[key] || c.Request.Query == "" || (c.Want == "" && c.Refusal == "" && c.Gap == "") {
			t.Fatalf("duplicate or unspecified case %d", index)
		}
		seen[key], pairs[c.Request.Source+"/"+c.Request.Target] = true, true
	}
	if len(pairs) != 36 {
		t.Fatalf("corpus sample does not span all 36 language pairs: %d", len(pairs))
	}
}

func TestCorpusSortExpectedNullPoliciesAreAuthoredIndependently(t *testing.T) {
	f := corpusPipeline(12, 0, 0, "x", "y", "z", "1")
	if f.want[1] != `Source | where x >= 1 | sort by y asc nulls last, z asc nulls last | take 1` || f.want[2] != `search index=YOUR_INDEX | where x >= 1 | sort 0 -y, -z | reverse | head 1` {
		t.Fatalf("native null-order expectations changed: %+v", f.want)
	}
	mixed := corpusPipeline(12, 0, 97, "x", "y", "z", "1")
	if mixed.refusal[2] == "" || !mixed.profileRefusal[2] || mixed.source[1] != `CorpusEvents | where x >= 1 | sort by y desc, z asc | take 1` {
		t.Fatal("an open-schema mixed-null order needs a separately counted schema profile")
	}
}
