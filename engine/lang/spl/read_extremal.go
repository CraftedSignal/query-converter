package spl

import (
	"reflect"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// globalExtremals recognizes the complete row-selection/default-row spelling.
// A bare sort/head remains a limit: it has no row for empty input. The branch
// must be the current pipeline followed by an unqualified global count, a zero
// guard and cleanup, and a closed projection must be repeated after it.
func globalExtremals(text string, source *plan.Source, stages []plan.Stage) []plan.Stage {
	for at := 0; at < len(stages); at++ {
		u, ok := stages[at].(*plan.Union)
		if !ok || len(u.Branches) != 1 || u.SourceColumn != "" || u.AllTables || u.Start < 0 || u.End > len(text) || !strings.HasPrefix(strings.TrimSpace(text[u.Start:u.End]), "appendpipe ") {
			continue
		}
		branch := u.Branches[0]
		if !reflect.DeepEqual(branch.Source, source) || len(branch.Stages) < at+3 || len(branch.Stages) > at+4 || !reflect.DeepEqual(branch.Stages[:at], stages[:at]) {
			continue
		}
		helper, seeds, ok := emptyRow(branch.Stages[at:])
		if !ok || namesHelper(source, stages[:at], helper) {
			continue
		}
		if start, aggregate, consumed, ok := readMixedGlobal(source, stages[:at], stages[at+1:], seeds); ok {
			end := at + 1 + consumed
			aggregate.Span = plan.Span{Start: stages[start].Pos().Start, End: stages[end-1].Pos().End}
			stages = append(append(append([]plan.Stage(nil), stages[:start]...), aggregate), stages[end:]...)
			at = start
			continue
		}
		if len(seeds) != 0 {
			continue
		}
		start, aggregate, outputs, ok := selectedGlobal(stages[:at])
		if !ok {
			continue
		}
		end := at + 1
		if outputs != nil {
			if end >= len(stages) || !sameOutputTable(stages[end], outputs) {
				continue
			}
			end++
		}
		aggregate.Span = plan.Span{Start: stages[start].Pos().Start, End: stages[end-1].Pos().End}
		stages = append(append(append([]plan.Stage(nil), stages[:start]...), aggregate), stages[end:]...)
		at = start
	}
	return stages
}

// emptyRow adds only explicit integer-zero scalar seeds to the existing
// count-zero guard. The complete mixed recognizer proves their exact owners.
func emptyRow(stages []plan.Stage) (string, map[string]bool, bool) {
	seeds := map[string]bool{}
	plain := stages
	if len(stages) == 4 {
		set, ok := stages[2].(*plan.Extend)
		if !ok || len(set.Sets) == 0 {
			return "", nil, false
		}
		for _, a := range set.Sets {
			if a.Name == "" || seeds[a.Name] || !mixedZero(a.Value) {
				return "", nil, false
			}
			seeds[a.Name] = true
		}
		plain = []plan.Stage{stages[0], stages[1], stages[3]}
	}
	helper, ok := emptyCount(plain)
	return helper, seeds, ok && !seeds[helper]
}

func mixedZero(e plan.Expr) bool {
	zero, ok := e.(*plan.Lit)
	return ok && zero.Kind == plan.Int && zero.Text == "0"
}

// readMixedGlobal proves the complete companion/selection/default/publication
// spelling. Neither an isolated eventstats nor a bare head implies a summary.
func readMixedGlobal(source *plan.Source, before, after []plan.Stage, seeds map[string]bool) (int, *plan.Aggregate, int, bool) {
	selection, picked, outputs, ok := selectedGlobal(before)
	if !ok || outputs == nil || len(after) < 3 || !sameOutputTable(after[0], outputs) {
		return 0, nil, 0, false
	}
	at := selection - 1
	for at >= 0 {
		if _, ok := before[at].(*plan.Extend); !ok {
			break
		}
		at--
	}
	if at < 0 {
		return 0, nil, 0, false
	}
	event, ok := before[at].(*plan.Aggregate)
	if !ok || event.Scope != plan.PerRow || len(event.Keys) != 0 || len(event.Aggs) == 0 || event.Window != "" || event.SkipCurrent || event.AcrossKeys {
		return 0, nil, 0, false
	}
	companions, ok := mixedCompanions(source, before[:at], event, before[at+1:selection], seeds)
	if !ok {
		return 0, nil, 0, false
	}
	row, ok := mixedMembers(picked.Aggs[0], companions)
	if !ok {
		return 0, nil, 0, false
	}
	// Publication may copy private scalar results, but may not evaluate a
	// selected expression on the synthesized empty-input row.
	end := 1
	for end < len(after) {
		if _, ok := after[end].(*plan.Extend); !ok {
			break
		}
		end++
	}
	if end >= len(after) {
		return 0, nil, 0, false
	}
	publication, ok := plan.ComposeProjection(after[1 : end+1])
	if !ok {
		return 0, nil, 0, false
	}
	aggs, ok := mixedPublication(row, companions, publication.Cols)
	if !ok {
		return 0, nil, 0, false
	}
	return at, &plan.Aggregate{Aggs: aggs}, end + 1, true
}

// mixedCompanions proves fresh scalar results, direct result copies and exact
// sum normalization. Global callers additionally prove their zero-row seeds.
func mixedCompanions(source *plan.Source, prefix []plan.Stage, event *plan.Aggregate, between []plan.Stage, seeds map[string]bool) (map[string]plan.Agg, bool) {
	fresh := func(name string) bool {
		return name != "" && !strings.Contains(name, "*") && !namesHelper(source, prefix, name) && !reads(event, name)
	}
	companions := map[string]plan.Agg{}
	for _, a := range event.Aggs {
		if _, ok := mixedScalar(a); !ok || !fresh(a.Name) || companions[a.Name].Name != "" {
			return nil, false
		}
		companions[a.Name] = a
	}
	normalized := map[string]bool{}
	normalizing := false
	for _, stage := range between {
		x := stage.(*plan.Extend)
		if len(x.Sets) == 0 {
			return nil, false
		}
		for _, set := range x.Sets {
			if name, field := fieldName(set.Value); field && !normalizing && companions[name].Name != "" && companions[set.Name].Name == "" && fresh(set.Name) {
				copy := companions[name]
				copy.Name = set.Name
				companions[set.Name] = copy
				continue
			}
			c, call := set.Value.(*plan.Call)
			if !call || c.Fn != plan.FnCoalesce || len(c.Args) != 2 || !sameField(c.Args[0], set.Name) || !mixedZero(c.Args[1]) || companions[set.Name].Fn != plan.AggSum || normalized[set.Name] {
				return nil, false
			}
			normalizing = true
			normalized[set.Name] = true
		}
	}
	zeroCount := 0
	for name, a := range companions {
		zero, _ := mixedScalar(a)
		if seeds != nil && zero != seeds[name] || (a.Fn == plan.AggSum) != normalized[name] {
			return nil, false
		}
		if zero {
			zeroCount++
		}
	}
	if seeds != nil && zeroCount != len(seeds) {
		return nil, false
	}
	return companions, true
}

// mixedMembers separates original selected-row expressions from the complete
// identity suffix that carries every private companion across selection.
func mixedMembers(augmented plan.Agg, companions map[string]plan.Agg) (plan.Agg, bool) {
	// The augmented tuple returns each private result by identity, after all
	// real selected-row members. None of those real expressions may read it.
	row := augmented
	row.Args, row.Names = nil, nil
	survived := map[string]bool{}
	private := false
	for i, arg := range augmented.Args {
		name := augmented.Names[i]
		if companions[name].Name != "" {
			if !sameField(arg, name) || survived[name] {
				return plan.Agg{}, false
			}
			private = true
			survived[name] = true
			continue
		}
		if private {
			return plan.Agg{}, false
		}
		for _, read := range plan.Reads(arg) {
			for helper := range companions {
				if plan.Under(read, helper) {
					return plan.Agg{}, false
				}
			}
		}
		row.Args = append(row.Args, arg)
		row.Names = append(row.Names, name)
	}
	if len(survived) != len(companions) || len(row.Names) < 2 {
		return plan.Agg{}, false
	}
	row.Name = row.Names[0]
	if _, ok := plan.RowProjection(row, nil); !ok {
		return plan.Agg{}, false
	}
	return row, true
}

// mixedPublication proves source aggregate order and a bijective final mapping
// from the already evaluated row members and private companion values.
func mixedPublication(row plan.Agg, companions map[string]plan.Agg, cols []plan.Col) ([]plan.Agg, bool) {
	var aggs []plan.Agg
	used := map[string]bool{}
	member := 0
	for _, col := range cols {
		value := col.From
		if value == nil {
			value = &plan.Field{Name: col.Name}
		}
		name, field := fieldName(value)
		if !field || companions[col.Name].Name != "" {
			return nil, false
		}
		if a := companions[name]; a.Name != "" {
			if used[name] || member > 0 && member < len(row.Names) {
				return nil, false
			}
			used[name] = true
			a.Name = col.Name
			aggs = append(aggs, a)
		} else {
			if name != col.Name || member >= len(row.Names) || col.Name != row.Names[member] {
				return nil, false
			}
			if member == 0 {
				aggs = append(aggs, row)
			}
			member++
		}
	}
	if member != len(row.Names) || len(used) != len(companions) {
		return nil, false
	}
	return aggs, true
}

func emptyCount(stages []plan.Stage) (string, bool) {
	if len(stages) != 3 {
		return "", false
	}
	a, ok := stages[0].(*plan.Aggregate)
	if !ok || a.Scope != plan.PerGroup || len(a.Keys) != 0 || len(a.Aggs) != 1 {
		return "", false
	}
	c := a.Aggs[0]
	if c.Fn != plan.AggCount || len(c.Args) != 0 || c.Cond != nil || c.Name == "" {
		return "", false
	}
	f, ok := stages[1].(*plan.Filter)
	if !ok {
		return "", false
	}
	cmp, ok := f.Cond.(*plan.Cmp)
	if !ok || cmp.Op != plan.Eq || cmp.CI {
		return "", false
	}
	name, field := cmp.L.(*plan.Field)
	zero, literal := cmp.R.(*plan.Lit)
	if !field || name.Name != c.Name || !literal || zero.Kind != plan.Int || zero.Text != "0" {
		return "", false
	}
	drop, ok := stages[2].(*plan.Project)
	if !ok || drop.Mode != plan.Drop || len(drop.Cols) != 1 || drop.Cols[0].Name != c.Name || drop.Cols[0].Glob || drop.Cols[0].From != nil {
		return "", false
	}
	return c.Name, true
}

func namesHelper(source *plan.Source, stages []plan.Stage, helper string) bool {
	if source != nil && source.Kind == plan.SourceRows {
		for _, name := range source.Names {
			if name == helper {
				return true
			}
		}
	}
	for _, st := range stages {
		names, _ := plan.Defines(st)
		names = append(names, plan.StageReads(st)...)
		for _, name := range names {
			if name == helper {
				return true
			}
		}
	}
	return false
}

func selectedGlobal(stages []plan.Stage) (int, *plan.Aggregate, []plan.Col, bool) {
	for head := len(stages) - 1; head >= 0; head-- {
		var key plan.SortKey
		start := head
		switch x := stages[head].(type) {
		case *plan.Limit:
			if x.N != "1" || x.Tail || head == 0 {
				continue
			}
			sort, ok := stages[head-1].(*plan.Sort)
			if !ok || len(sort.Keys) != 1 {
				continue
			}
			key, start = sort.Keys[0], head-1
		case *plan.Top:
			if x.N != "1" || len(x.Keys) != 1 {
				continue
			}
			key = x.Keys[0]
		default:
			continue
		}
		if key.Nulls != plan.NullsLast {
			continue
		}
		fn, native := plan.AggArgMin, "arg_min"
		if key.Desc {
			fn, native = plan.AggArgMax, "arg_max"
		}
		agg := plan.Agg{Fn: fn, Native: native}
		var outputs []plan.Col
		if head == len(stages)-1 {
			name, ok := fieldName(key.Value)
			if !ok {
				continue
			}
			agg.Name, agg.Args = name, []plan.Expr{key.Value, &plan.Star{}}
		} else {
			projection, ok := plan.ComposeProjection(stages[head+1:])
			if !ok || len(projection.Cols) < 2 {
				continue
			}
			for _, col := range projection.Cols {
				value := col.From
				if value == nil {
					value = &plan.Field{Name: col.Name}
				}
				agg.Names = append(agg.Names, col.Name)
				agg.Args = append(agg.Args, value)
				outputs = append(outputs, plan.Col{Name: col.Name})
			}
			if plan.DumpExpr(agg.Args[0]) != plan.DumpExpr(key.Value) {
				continue
			}
			agg.Name = agg.Names[0]
			if _, ok := plan.RowProjection(agg, nil); !ok {
				continue
			}
		}
		return start, &plan.Aggregate{Aggs: []plan.Agg{agg}}, outputs, true
	}
	return 0, nil, nil, false
}

func sameOutputTable(st plan.Stage, outputs []plan.Col) bool {
	p, ok := st.(*plan.Project)
	if !ok || p.Mode != plan.Keep || len(p.Cols) != len(outputs) {
		return false
	}
	for i, col := range p.Cols {
		if col.Name != outputs[i].Name || col.From != nil || col.Glob {
			return false
		}
	}
	return true
}

// groupedExtremals recognizes only the complete private partition, companion,
// selection and publication spelling. A malformed body stays an ordinary
// eventstats/dedup pipeline, with its original structure and scope intact.
func groupedExtremals(source *plan.Source, stages []plan.Stage) []plan.Stage {
	for start := 0; start < len(stages); start++ {
		aggregate, end, ok := readMixedGrouped(source, stages, start)
		if !ok {
			continue
		}
		aggregate.Span = plan.Span{Start: stages[start].Pos().Start, End: stages[end-1].Pos().End}
		stages = append(append(append([]plan.Stage(nil), stages[:start]...), aggregate), stages[end:]...)
	}
	return stages
}

type groupPair struct {
	value, missing string
	original       plan.Expr
}

// groupedPairs admits the original expression using prefix facts, before either
// private constructor can obscure a known container kind.
func groupedPairs(source *plan.Source, prefix []plan.Stage, constructor *plan.Extend) ([]groupPair, bool) {
	if len(constructor.Sets) == 0 || len(constructor.Sets)%2 != 0 {
		return nil, false
	}
	facts := kindsAfter(source, prefix)
	private := map[string]bool{}
	var pairs []groupPair
	for i := 0; i < len(constructor.Sets); i += 2 {
		value, missing := constructor.Sets[i], constructor.Sets[i+1]
		for _, name := range []string{value.Name, missing.Name} {
			if name == "" || strings.Contains(name, "*") || private[name] || namesHelper(source, prefix, name) {
				return nil, false
			}
			private[name] = true
		}
		coalesce, a := value.Value.(*plan.Call)
		bit, b := missing.Value.(*plan.Call)
		if !a || coalesce.Fn != plan.FnCoalesce || len(coalesce.Args) != 2 || !mixedZero(coalesce.Args[1]) || !b || bit.Fn != plan.FnIf || len(bit.Args) != 3 || !mixedOne(bit.Args[1]) || !mixedZero(bit.Args[2]) {
			return nil, false
		}
		null, ok := bit.Args[0].(*plan.IsNull)
		if !ok || plan.DumpExpr(null.X) != plan.DumpExpr(coalesce.Args[0]) || !facts.rowKey(coalesce.Args[0]) {
			return nil, false
		}
		pairs = append(pairs, groupPair{value.Name, missing.Name, coalesce.Args[0]})
	}
	for _, pair := range pairs {
		if readsPrivate(pair.original, private) {
			return nil, false
		}
	}
	return pairs, true
}

func mixedOne(e plan.Expr) bool {
	one, ok := e.(*plan.Lit)
	return ok && one.Kind == plan.Int && one.Text == "1"
}

func readsPrivate(e plan.Expr, private map[string]bool) bool {
	for _, read := range plan.Reads(e) {
		for name := range private {
			if plan.Under(read, name) {
				return true
			}
		}
	}
	return false
}

func readMixedGrouped(source *plan.Source, stages []plan.Stage, start int) (*plan.Aggregate, int, bool) {
	constructor, ok := stages[start].(*plan.Extend)
	if !ok || start+1 >= len(stages) {
		return nil, 0, false
	}
	pairs, ok := groupedPairs(source, stages[:start], constructor)
	if !ok {
		return nil, 0, false
	}
	var privateKeys []string
	private := map[string]bool{}
	for _, pair := range pairs {
		privateKeys = append(privateKeys, pair.value, pair.missing)
		private[pair.value], private[pair.missing] = true, true
	}
	event, ok := stages[start+1].(*plan.Aggregate)
	if !ok || event.Scope != plan.PerRow || len(event.Aggs) == 0 || len(event.Keys) != len(privateKeys) || event.Window != "" || event.SkipCurrent || event.AcrossKeys {
		return nil, 0, false
	}
	for i, key := range event.Keys {
		if key.Name != privateKeys[i] || key.Value != nil && !sameField(key.Value, key.Name) {
			return nil, 0, false
		}
	}
	for _, a := range event.Aggs {
		for _, arg := range append(append([]plan.Expr(nil), a.Args...), a.Cond) {
			if readsPrivate(arg, private) {
				return nil, 0, false
			}
		}
	}
	selection := start + 2
	for selection < len(stages) {
		if _, ok := stages[selection].(*plan.Extend); !ok {
			break
		}
		selection++
	}
	if selection+1 >= len(stages) {
		return nil, 0, false
	}
	sort, a := stages[selection].(*plan.Sort)
	dedup, b := stages[selection+1].(*plan.Dedup)
	if !a || len(sort.Keys) != 1 || sort.Keys[0].Nulls != plan.NullsLast || !b || dedup.N != "" && dedup.N != "1" || dedup.KeepMissing || len(dedup.Keys) != len(privateKeys) {
		return nil, 0, false
	}
	for i, key := range dedup.Keys {
		if !sameField(key, privateKeys[i]) {
			return nil, 0, false
		}
	}
	companions, ok := mixedCompanions(source, stages[:start+1], event, stages[start+2:selection], nil)
	if !ok {
		return nil, 0, false
	}
	// The first closed table owns selected-row evaluation and private survival.
	table := selection + 2
	for table < len(stages) {
		if _, ok := stages[table].(*plan.Extend); !ok {
			break
		}
		table++
	}
	if table >= len(stages) {
		return nil, 0, false
	}
	projection, ok := plan.ComposeProjection(stages[selection+2 : table+1])
	if !ok || len(projection.Cols) < len(privateKeys)+2 {
		return nil, 0, false
	}
	for i, name := range privateKeys {
		col := projection.Cols[i]
		if col.Name != name || col.From != nil && !sameField(col.From, name) {
			return nil, 0, false
		}
	}
	key := sort.Keys[0]
	fn, native := plan.AggArgMin, "arg_min"
	if key.Desc {
		fn, native = plan.AggArgMax, "arg_max"
	}
	augmented := plan.Agg{Fn: fn, Native: native}
	for _, col := range projection.Cols[len(privateKeys):] {
		value := col.From
		if value == nil {
			value = &plan.Field{Name: col.Name}
		}
		augmented.Names = append(augmented.Names, col.Name)
		augmented.Args = append(augmented.Args, value)
	}
	augmented.Name = augmented.Names[0]
	if plan.DumpExpr(augmented.Args[0]) != plan.DumpExpr(key.Value) {
		return nil, 0, false
	}
	row, ok := mixedMembers(augmented, companions)
	if !ok {
		return nil, 0, false
	}
	for _, arg := range row.Args {
		if readsPrivate(arg, private) {
			return nil, 0, false
		}
	}
	// The second closed table owns delayed key/scalar alias publication.
	end := table + 1
	for end < len(stages) {
		if _, ok := stages[end].(*plan.Extend); !ok {
			break
		}
		end++
	}
	if end >= len(stages) {
		return nil, 0, false
	}
	publication, ok := plan.ComposeProjection(stages[table+1 : end+1])
	if !ok || len(publication.Cols) <= len(pairs) {
		return nil, 0, false
	}
	var keys []plan.Key
	seen := map[string]bool{}
	for i, pair := range pairs {
		col := publication.Cols[i]
		if private[col.Name] || companions[col.Name].Name != "" || seen[col.Name] || !decodedGroup(col.From, pair) {
			return nil, 0, false
		}
		seen[col.Name] = true
		value := pair.original
		if sameField(value, col.Name) {
			value = nil
		}
		keys = append(keys, plan.Key{Name: col.Name, Value: value})
	}
	aggs, ok := mixedPublication(row, companions, publication.Cols[len(pairs):])
	if !ok {
		return nil, 0, false
	}
	for _, col := range publication.Cols[len(pairs):] {
		if seen[col.Name] || private[col.Name] {
			return nil, 0, false
		}
		seen[col.Name] = true
	}
	// A complete identity field list is the implicit field-return spelling.
	// Reconstruct that form directly: the legacy cross-key overwrite guard may
	// correctly prevent a later RowProjection-based name normalization.
	for i, agg := range aggs {
		if agg.Fn != plan.AggArgMax && agg.Fn != plan.AggArgMin {
			continue
		}
		identity := true
		for j, arg := range agg.Args {
			field, ok := arg.(*plan.Field)
			identity = identity && ok && field.Name == agg.Names[j]
		}
		if identity {
			aggs[i].Names = nil
		}
	}
	return &plan.Aggregate{Keys: keys, Aggs: aggs, KeepMissing: true}, end + 1, true
}

func decodedGroup(e plan.Expr, pair groupPair) bool {
	call, ok := e.(*plan.Call)
	if !ok || call.Fn != plan.FnIf || len(call.Args) != 3 || !isNull(call.Args[1]) || !sameField(call.Args[2], pair.value) {
		return false
	}
	test, ok := call.Args[0].(*plan.Cmp)
	return ok && test.Op == plan.Eq && !test.CI && sameField(test.L, pair.missing) && mixedOne(test.R)
}
