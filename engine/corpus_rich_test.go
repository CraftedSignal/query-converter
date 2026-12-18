package converter

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

func corpusRichFixture(family, specimen int, mixed uint64, x, y, z, a, b string) corpusFixture {
	f := corpusFixture{refusal: map[int]string{}, pairWant: map[[2]int]string{}, sourcePolicies: map[int]string{}, physicalSources: map[int][]string{1: {"CorpusEvents"}, 2: {"corpus_events"}}, unusedPhysicalSources: map[int][]string{}}
	native := func(kql, spl, kqlFromSPL, splFromKQL string) {
		f.source[1], f.source[2] = kql, spl
		f.want[1], f.want[2] = kqlFromSPL, splFromKQL
		f.pairWant[[2]int{1, 2}], f.pairWant[[2]int{2, 1}] = splFromKQL, kqlFromSPL
	}
	switch family {
	case 16:
		first, next, kqlRHS, splRHS, kqlOutput, splOutput := a, b, x+"+1", x+"+1", "("+x+" + 1)", "("+x+" + 1)"
		f.variant = "numeric-parallel-versus-sequential"
		if mixed%3 == 1 {
			first, next = `"Ab`+a+`"`, `"Next`+b+`"`
			kqlRHS, splRHS, kqlOutput, splOutput = `strcat(`+x+`, "!")`, x+`+"!"`, `strcat(`+x+`, "!")`, `(`+x+` . "!")`
			f.variant = "known-string-parallel-versus-sequential"
		} else if mixed%3 == 2 {
			first, next = a+".25", b+".5"
			f.variant = "decimal-parallel-versus-sequential"
		}
		firstOutput, nextOutput := first, next
		if strings.HasPrefix(first, "-") {
			firstOutput = "(" + first + ")"
		}
		if strings.HasPrefix(next, "-") {
			nextOutput = "(" + next + ")"
		}
		native("CorpusEvents | extend "+x+"="+first+" | extend "+x+"="+next+", "+y+"="+kqlRHS+" | project "+x+","+y,
			"search index=corpus_events | eval "+x+"="+first+" | eval "+x+"="+next+", "+y+"="+splRHS+" | table "+x+" "+y,
			"Source | extend "+x+"="+firstOutput+" | extend "+x+"="+nextOutput+" | extend "+y+"="+kqlOutput+" | project "+x+", "+y,
			"search index=YOUR_INDEX | eval "+x+"="+firstOutput+" | eval "+y+"="+splOutput+" | eval "+x+"="+nextOutput+" | table "+x+" "+y)
		f.sourcePolicies[1] = "KQL extend assignments read the common input row; known numeric/string bindings are nonnull"
		f.sourcePolicies[2] = "SPL eval assignments read preceding comma assignments; known numeric/string bindings are nonnull"
	case 17:
		group := fmt.Sprintf("c17_%d_group", specimen)
		threshold := strconv.Itoa(int(mixed % 5))
		kql := "CorpusEvents | summarize " + y + "=count(), " + z + "=sum(" + x + ")"
		spl := "search index=corpus_events | stats count AS " + y + " sum(" + x + ") AS " + z
		wantKQL := "Source | summarize " + y + "=count(), " + z + "=iff(countif(isnotnull(" + x + ")) == 0, real(null), sum(" + x + "))"
		wantSPL := "search index=YOUR_INDEX | stats count AS " + y + " sum(" + x + ") AS " + z + " | eval " + z + "=coalesce(" + z + ", 0)"
		projectKQL, projectSPL := y+", "+z, y+" "+z
		f.variant = "global-count-and-sum-empty-defaults"
		f.sourcePolicies[1] = "global KQL count(empty)=0 and sum(empty/all-null)=0; one output row before HAVING"
		f.sourcePolicies[2] = "global SPL count(empty)=0 and sum(empty/all-null)=null; one output row before HAVING"
		if mixed/5%2 == 1 {
			kql += " by " + group
			spl += " by " + group
			wantKQL = "Source | where isnotnull(" + group + ") | summarize " + y + "=count(), " + z + "=iff(countif(isnotnull(" + x + ")) == 0, real(null), sum(" + x + ")) by " + group
			wantSPL = "search index=YOUR_INDEX | eval __qc_group_null_1=if(isnull(" + group + "), 1, 0), __qc_group_key_1=coalesce(" + group + `, "") | stats count AS ` + y + " sum(" + x + ") AS " + z + " by __qc_group_null_1, __qc_group_key_1 | eval " + z + "=coalesce(" + z + ", 0) | eval " + group + "=if(__qc_group_null_1 == 1, null(), __qc_group_key_1) | fields - __qc_group_null_1 __qc_group_key_1"
			projectKQL, projectSPL = group+", "+projectKQL, group+" "+projectSPL
			f.variant = "grouped-count-sum-null-key-and-all-null-defaults"
			f.sourcePolicies[1] = "KQL retains null groups; grouped empty input has zero rows; sum(all-null)=0"
			f.sourcePolicies[2] = "SPL drops missing/null group keys; grouped empty input has zero rows; sum(all-null)=null"
		}
		native(kql+" | where "+y+">"+threshold+" | project "+projectKQL, spl+" | where "+y+">"+threshold+" | table "+projectSPL,
			wantKQL+" | where "+y+" > "+threshold+" | project "+projectKQL, wantSPL+" | where "+y+" > "+threshold+" | table "+projectSPL)
	case 18:
		left, right := "CorpusLeft", "CorpusRight"
		leftValue, rightValue := a, b
		if mixed%3 == 1 {
			right, rightValue = left, leftValue
			f.variant = "same-source-duplicate-branch-bag"
		} else {
			f.variant = "independent-source-branch-computation-and-postfilter"
		}
		leftKQL, rightKQL := left+" | where "+x+"=="+leftValue+" | extend "+y+"="+x+"+1", right+" | where "+x+"=="+rightValue+" | extend "+y+"="+x+"*2"
		leftSPL, rightSPL := "search index="+left+" | where "+x+"="+leftValue+" | eval "+y+"="+x+"+1", "search index="+right+" | where "+x+"="+rightValue+" | eval "+y+"="+x+"*2"
		if mixed%3 == 1 {
			rightKQL, rightSPL = leftKQL, leftSPL
		}
		index1, index2, source1, source2 := "YOUR_INDEX_1", "YOUR_INDEX_2", "Source_1", "Source_2"
		if left == right {
			index1, index2, source1, source2 = "YOUR_INDEX", "YOUR_INDEX", "Source", "Source"
		}
		f.physicalSources[1], f.physicalSources[2] = []string{left}, []string{left}
		if left != right {
			f.physicalSources[1], f.physicalSources[2] = []string{left, right}, []string{left, right}
		}
		wantKQL := source1 + " | where " + x + " == " + leftValue + " | extend " + y + "=(" + x + " + 1) | union (" + source2 + " | where " + x + " == " + rightValue + " | extend " + y + "=(" + x + " * 2))"
		wantSPL := "search index=" + index1 + " | where " + x + " = " + leftValue + " | eval " + y + "=(" + x + " + 1) | union [ search index=" + index2 + " | where " + x + " = " + rightValue + " | eval " + y + "=(" + x + " * 2) ]"
		if left == right {
			wantKQL, wantSPL = strings.Replace(wantKQL, " * 2", " + 1", 1), strings.Replace(wantSPL, " * 2", " + 1", 1)
		}
		post := strconv.Itoa(int(mixed / 3 % 13))
		native("union ("+leftKQL+"),("+rightKQL+") | where "+y+">"+post,
			"| union ["+leftSPL+"] ["+rightSPL+"] | where "+y+">"+post,
			wantKQL+" | where "+y+" > "+post, wantSPL+" | where "+y+" > "+post)
		f.sourcePolicies[1], f.sourcePolicies[2] = "KQL UNION is a bag; branch predicates/assignments precede the shared postfilter; null comparisons do not match", "streaming SPL UNION is a bag; branch predicates/assignments precede the shared WHERE; null comparisons do not match"
	case 19:
		binding := fmt.Sprintf("data%d", specimen)
		root, value := "CorpusEvents", a
		prefix, suffix := "", ""
		switch mixed % 4 {
		case 0:
			first, selected := fmt.Sprintf("thresholdFirst%d", specimen), fmt.Sprintf("thresholdSelected%d", specimen)
			prefix = "let " + first + "=" + a + "; let " + selected + "=" + b + "; "
			value, suffix = b, " | where "+x+"=="+selected
			f.variant = "distinct-scalar-names-explicit-selected-value"
		case 1:
			root, value = "CorpusRight", b
			f.unusedPhysicalSources[1] = []string{"CorpusLeft"}
			unused := fmt.Sprintf("unused%d", specimen)
			prefix = "let " + unused + "=CorpusLeft | where " + x + "==" + a + "; let " + binding + "=CorpusRight | where " + x + "==" + b + "; "
			f.variant = "selected-tabular-source-with-unused-other-binding"
		case 2:
			root = "CorpusLeft"
			f.unusedPhysicalSources[1] = []string{"CorpusRight"}
			captured, unused := fmt.Sprintf("captured%d", specimen), fmt.Sprintf("unused%d", specimen)
			prefix = "let " + binding + "=CorpusLeft | where " + x + "==" + a + "; let " + captured + "=" + binding + "; let " + unused + "=CorpusRight | where " + x + "==" + b + "; "
			binding = captured
			f.variant = "captured-distinct-tabular-chain-with-unused-later-binding"
		case 3:
			next := fmt.Sprintf("next%d", specimen)
			prefix = "let " + binding + "=CorpusEvents | where " + x + "==" + a + "; let " + next + "=" + binding + " | extend " + y + "=" + x + "+1; "
			binding = next
			f.variant = "chained-ordered-binding-calculation"
		}
		kql := prefix + binding
		if mixed%4 == 0 {
			kql = prefix + root + suffix
		}
		if mixed%4 != 3 {
			kql += " | extend " + y + "=" + x + "+1"
		}
		kql += " | project " + y
		f.physicalSources[1], f.physicalSources[2] = []string{root}, []string{root}
		native(kql, "search index="+root+" | where "+x+"="+value+" | eval "+y+"="+x+"+1 | table "+y,
			"Source | where "+x+" == "+value+" | extend "+y+"=("+x+" + 1) | project "+y,
			"search index=YOUR_INDEX | where "+x+" = "+value+" | eval "+y+"=("+x+" + 1) | table "+y)
		f.sourcePolicies[1], f.sourcePolicies[2] = "KQL distinct-name LET declarations bind a per-occurrence computation in its captured lexical environment; same-scope duplicate names are invalid; numeric equality excludes nulls", "SPL ordered equivalent executes the selected physical-source predicate before calculation and projection; numeric equality excludes nulls"
	case 20:
		key := fmt.Sprintf("c20_%d_key", specimen)
		limit := strconv.Itoa(1 + int(mixed%97))
		kindKQL, kindSPL := "inner", "inner"
		postKQL, postSPL := " | where "+x+"=="+z, " | where "+x+"="+z
		if mixed/97%2 == 1 {
			kindKQL, kindSPL, postKQL, postSPL = "leftouter", "left", "", ""
		}
		kqlRight := "CorpusRight | sort by record_id asc nulls last | take " + limit + " | project " + key + "," + z
		splRight := "search index=CorpusRight | sort 0 +record_id | head " + limit + " | table " + key + " " + z
		native("CorpusLeft | project "+key+","+x+" | join kind="+kindKQL+" ("+kqlRight+") on "+key+postKQL,
			"search index=CorpusLeft | table "+key+" "+x+" | join type="+kindSPL+" max=0 "+key+" ["+splRight+"]"+postSPL,
			"Source_1 | project "+key+", "+x+" | join kind="+kindKQL+" (Source_2 | sort by record_id asc nulls last | take "+limit+" | project "+key+", "+z+") on "+key+" | project-away "+key+"1"+strings.Replace(postKQL, "==", " == ", 1),
			"search index=YOUR_INDEX_1 | table "+key+" "+x+" | join type="+kindSPL+" max=0 "+key+" [ search index=YOUR_INDEX_2 | sort 0 +record_id | head "+limit+" | table "+key+" "+z+" | eval "+key+"1="+key+" ]"+strings.Replace(postSPL, "=", " = ", 1))
		f.variant, f.rowOrder = "bounded-"+kindKQL+"-all-match-multiplicity", true
		f.physicalSources[1], f.physicalSources[2] = []string{"CorpusLeft", "CorpusRight"}, []string{"CorpusLeft", "CorpusRight"}
		f.sourcePolicies[1], f.sourcePolicies[2] = "KQL explicit inner/leftouter retains every matched pair and a suffixed RHS key; projected inputs have disjoint payload fields; nullable sort keys last", "SPL max=0 retains every matched pair and coalesces the join key; projected inputs have disjoint payload fields; nullable sort keys last"
	default:
		panic("invalid rich corpus family")
	}
	for _, target := range []int{0, 3, 4, 5} {
		language := map[int]string{0: "modern Elastic EQL event-query", 3: "classic FQL filter", 4: "LEQL", 5: "Sigma detection filter"}[target]
		switch family {
		case 16, 19:
			f.refusal[target] = language + " has no runtime assignment of these calculated output columns"
		case 17:
			f.refusal[target] = language + " cannot return this independently aliased count-and-sum result projection"
			if target == 4 {
				f.refusal[target] = "LEQL select cannot be combined with calculate/groupby to retain this aggregate result projection and aliases"
			}
		case 18:
			f.refusal[target] = language + " has no branch-owned bag UNION with independent row calculations"
		case 20:
			f.refusal[target] = language + " has no relational inner/leftouter rowset join with this all-match multiplicity and output schema"
		}
	}
	return f
}

func TestCorpusRichTemplatesHaveIndependentSourcePolicies(t *testing.T) {
	f := corpusRichFixture(16, 0, 0, "x", "y", "z", "5", "7")
	if f.source[1] != `CorpusEvents | extend x=5 | extend x=7, y=x+1 | project x,y` || f.pairWant[[2]int{1, 2}] != `search index=YOUR_INDEX | eval x=5 | eval y=(x + 1) | eval x=7 | table x y` || f.pairWant[[2]int{2, 1}] != `Source | extend x=5 | extend x=7 | extend y=(x + 1) | project x, y` {
		t.Fatal("simultaneous/sequential source contracts need separate concrete answers")
	}
	for family := 16; family <= 20; family++ {
		f := corpusRichFixture(family, 0, 0, "x", "y", "z", "5", "7")
		if f.source[1] == "" || f.source[2] == "" || f.pairWant[[2]int{1, 2}] == "" || f.pairWant[[2]int{2, 1}] == "" || f.sourcePolicies[1] == "" || f.sourcePolicies[2] == "" {
			t.Fatalf("family %d lacks source-owned native contracts", family)
		}
		for _, target := range []int{0, 3, 4, 5} {
			if f.refusal[target] == "" || f.profileRefusal[target] {
				t.Fatalf("family %d target %s has no genuine authored pipeline boundary", family, corpusLanguages[target])
			}
		}
	}
}

func TestCorpusRichSmokeSpansEveryAuthoredPair(t *testing.T) {
	pairs := map[int]map[string]bool{}
	for index := 0; index < 72*len(corpusFamilies); index++ {
		c := corpusCaseAt(index, corpusSeed)
		if c.Family < 16 {
			continue
		}
		if pairs[c.Family] == nil {
			pairs[c.Family] = map[string]bool{}
		}
		pairs[c.Family][c.Request.Source+"->"+c.Request.Target] = true
		if c.SourcePolicy == "" || len(c.PhysicalSources) == 0 {
			t.Fatalf("rich case %d lacks source policy/ownership", index)
		}
		if (c.Request.Target == "kql" || c.Request.Target == "spl") && (c.Refusal != "" || c.Want == "" || c.Gap != "") {
			t.Fatalf("native rich translation withheld as refusal/gap: %+v", c)
		}
	}
	for family := 16; family < 21; family++ {
		if len(pairs[family]) != 12 {
			t.Fatalf("family %s spans %d/12 pairs", corpusFamilies[family], len(pairs[family]))
		}
	}
}

func TestCorpusRichOracleRejectsSemanticMutations(t *testing.T) {
	for _, f := range []struct {
		family        int
		mixed         uint64
		before, after string
	}{
		{16, 0, `eval y=(x + 1) | eval x=7`, `eval x=7 | eval y=(x + 1)`},
		{16, 0, `table x y`, `table x z`},
		{17, 0, `coalesce(z, 0)`, `coalesce(z, 1)`},
		{17, 5, `by __qc_group_null_1, __qc_group_key_1`, `by __qc_group_key_1`},
		{18, 0, `index=YOUR_INDEX_2`, `index=YOUR_INDEX_1`},
		{18, 0, `where x = 7`, `where x = 5`},
		{19, 2, `where x = 5`, `where x = 7`},
		{20, 0, `max=0`, `max=1`},
		{20, 0, `eval c20_0_key1=c20_0_key`, `eval c20_0_key1=z`},
	} {
		fixture := corpusRichFixture(f.family, 0, f.mixed, "x", "y", "z", "5", "7")
		want := fixture.pairWant[[2]int{1, 2}]
		c := corpusCase{Request: Request{Source: "kql", Target: "spl"}, Want: want}
		changed := strings.Replace(want, f.before, f.after, 1)
		if changed == want || !corpusExpectedOutput(c, want) || corpusExpectedOutput(c, changed) {
			t.Fatalf("family %d oracle admitted stage/alias/default/source/multiplicity mutation: %q", f.family, changed)
		}
	}
	// This source row distinguishes parallel KQL extend from sequential SPL
	// eval, while preserving the same final x value. No production IR is used.
	oldX, replacement := 5, 7
	parallelY, sequentialY := oldX+1, replacement+1
	if parallelY != 6 || sequentialY != 8 || parallelY == sequentialY {
		t.Fatal("authored assignment truth sentinel is invalid")
	}
}

func TestCorpusRichClassificationsCannotCountGapsAsTranslations(t *testing.T) {
	c := corpusCase{Request: Request{Source: "kql", Target: "leql"}, Gap: "a supported native feature has no authored adapter result yet"}
	for _, response := range []Response{{Status: "unsupported", Reportable: true}, {Status: "warning", Output: "some output"}} {
		kind := corpusClassify(c, response)
		counts := corpusCounts{}
		counts.add(kind, false)
		if kind != "implementation_gap" || counts.ImplementationGaps != 1 || counts.Translations != 0 || counts.CapabilityRefusals != 0 || counts.ProfileRefusals != 0 {
			t.Fatalf("gap was misclassified: %s %+v", kind, counts)
		}
	}
	projection := corpusPipeline(13, 0, 0, "x", "y", "z", "5")
	if projection.refusal[4] != "" || projection.want[4] != `select(x, y, z) where(x >= 5)` {
		t.Fatal("LEQL SELECT must not masquerade as an unavailable language capability")
	}
}

func TestCorpusRichSmallBagContracts(t *testing.T) {
	// Identical independently evaluated branches produce two copies. Replacing
	// UNION by a deduplicating set or global AND loses this authored bag.
	input := []int{5, 7, 9}
	bag := []int{}
	for branch := 0; branch < 2; branch++ {
		for _, x := range input {
			if x == 5 {
				bag = append(bag, x+1)
			}
		}
	}
	if len(bag) != 2 || bag[0] != 6 || bag[1] != 6 {
		t.Fatal("authored duplicate-branch bag contract changed")
	}
	// Each of two left rows with key 1 matches both right rows with key 1.
	// LEFT additionally preserves the unmatched left key 2 exactly once.
	left, right := []int{1, 1, 2}, []int{1, 1, 3}
	inner, outer := 0, 0
	for _, key := range left {
		matches := 0
		for _, other := range right {
			if key == other {
				matches++
			}
		}
		inner += matches
		if matches == 0 {
			matches = 1
		}
		outer += matches
	}
	if inner != 4 || outer != 5 {
		t.Fatalf("authored max=0 inner/left multiplicity changed: %d/%d", inner, outer)
	}
}
