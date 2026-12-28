package spl_test

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/langtest"
	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// TestWriteSelfCheck translates every write expectation as the engine does,
// which reads the written text back and writes it again.
func TestWriteSelfCheck(t *testing.T) {
	cases := langtest.Cases(t, "testdata/write.txt")
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			if out := translate.Translate(plan.KQL, plan.SPL, c.Input, nil); out.SelfCheck != "" {
				t.Errorf("testdata/write.txt:%d self-check %s\n query:\n%s", c.Line, out.SelfCheck, c.Input)
			}
		})
	}
}

// TestOwnTextStable checks that SPL with a truth value or an item of a list
// is written again as it stands.
func TestOwnTextStable(t *testing.T) {
	for _, q := range []string{
		`index=a | eval o=json_object("k", true(), "l", json_array(false()))`,
		`index=a | eval o=json_set(j, "k", true())`,
		`index=a | eval u=mvindex(json_array_to_mv(x), i)`,
		`index=a | eval u=mvindex(json_array_to_mv(x), 0)`,
		`index=a | eval u=mvindex(x, i)`,
		`index=a | eval u=mvindex(json_extract(x, "a"), i)`,
		`index=a | eval u=json_extract_exact(x, k)`,
	} {
		text := spl.Write(spl.Read(q)).Text
		_, command, _ := strings.Cut(q, "| ")
		if !strings.Contains(text, command) {
			t.Errorf("%s\n written:\n%s", q, text)
		}
	}
}

// stageCases has, for every stage of the plan, the stage as it stands after a
// column f that holds a truth value. A place that needs a number follows it,
// or is in it.
func stageCases() map[string][]struct {
	stage plan.Stage
	// after is what reads the truth column behind the stage; nil when the
	// column is gone or the stage holds the place itself.
	after plan.Expr
	// want is text that the writing must hold.
	want string
} {
	field := func(name string) plan.Expr { return &plan.Field{Name: name} }
	number := func(name string) plan.Expr { return &plan.Call{Fn: plan.FnToInt, Args: []plan.Expr{field(name)}} }
	truth := &plan.Cmp{Op: plan.Eq, L: field("a"), R: plan.Str("x")}
	right := &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNamed, Names: []string{"U"}},
		Stages: []plan.Stage{&plan.Extend{Sets: []plan.Assign{{Name: "g", Value: truth}}}}}
	type one = struct {
		stage plan.Stage
		after plan.Expr
		want  string
	}
	z := func(name string) string { return strings.Replace(flag(name), "n=", "z=", 1) }
	maybe := func(name string) string { return strings.Replace(maybeFlag(name), "n=", "z=", 1) }
	return map[string][]one{
		"Filter": {{&plan.Filter{Cond: &plan.Cmp{Op: plan.Gt, L: number("f"), R: &plan.Lit{Kind: plan.Int, Text: "0"}}}, number("f"), z("f")}},
		"Extend": {{&plan.Extend{Sets: []plan.Assign{{Name: "h", Value: field("f")}}}, number("h"), z("h")}},
		"Project": {
			{&plan.Project{Mode: plan.Keep, Cols: []plan.Col{{Name: "n", From: number("f")}, {Name: "m", From: &plan.Arith{Op: "+", L: field("f"), R: &plan.Lit{Kind: plan.Int, Text: "1"}}}}}, nil, flag("f")},
			{&plan.Project{Mode: plan.Rename, Cols: []plan.Col{{Name: "h", From: field("f")}}}, number("h"), z("h")},
			{&plan.Project{Mode: plan.Keep, Cols: []plan.Col{{Name: "f"}}}, number("f"), z("f")},
		},
		"Aggregate": {
			{&plan.Aggregate{Keys: []plan.Key{{Name: "g"}}, Aggs: []plan.Agg{{Name: "t", Fn: plan.AggArgMax, Native: "arg_max", Args: []plan.Expr{field("t"), field("f")}}}}, number("f"), z("f")},
			{&plan.Aggregate{Keys: []plan.Key{{Name: "f"}}, Aggs: []plan.Agg{{Name: "c", Fn: plan.AggCount, Native: "count"}}}, number("f"), z("f")},
			{&plan.Aggregate{Aggs: []plan.Agg{{Name: "m", Fn: plan.AggMax, Native: "max", Args: []plan.Expr{field("f")}}}}, number("m"), z("m")},
		},
		"Sort":  {{&plan.Sort{Keys: []plan.SortKey{{Value: number("f")}}}, number("f"), z("f")}},
		"Top":   {{&plan.Top{N: "5", Keys: []plan.SortKey{{Value: number("f")}}}, number("f"), z("f")}},
		"Limit": {{&plan.Limit{N: "5"}, number("f"), z("f")}},
		"Dedup": {{&plan.Dedup{Keys: []plan.Expr{field("f")}}, number("f"), z("f")}},
		"Join": {
			{&plan.Join{Kind: plan.JoinInner, Keys: []plan.JoinKey{{Left: "k", Right: "k"}}, Right: right}, number("f"), z("f")},
			{&plan.Join{Kind: plan.JoinInner, Keys: []plan.JoinKey{{Left: "k", Right: "k"}}, Right: right}, number("g"), maybe("g")},
		},
		"Union": {{&plan.Union{Branches: []*plan.Pipeline{right}}, number("g"), z("g")}, {&plan.Union{Branches: []*plan.Pipeline{right}}, number("f"), z("f")}},
		"Lookup": {
			{&plan.Lookup{Right: right, Keys: []plan.JoinKey{{Left: "k", Right: "k"}}}, number("f"), z("f")},
			{&plan.Lookup{Right: right, Keys: []plan.JoinKey{{Left: "k", Right: "k"}}}, number("g"), maybe("g")},
		},
		"Extract": {{&plan.Extract{From: field("c"), Regex: "(?<x>a)", Names: []string{"x"}}, number("f"), z("f")}},
		"Expand": {
			{&plan.Expand{Field: "f"}, number("f"), z("f")},
			// l is made a list of truth values in front of this stage.
			{&plan.Expand{Field: "l"}, number("l"), z("l")},
		},
		// A sequence gives other rows; its tests are written as tests.
		"Sequence": {{&plan.Sequence{By: []string{"k"}, Steps: []plan.SeqStep{{Cond: truth}, {Cond: truth}}}, nil, ""}},
		// The stages the SPL writer does not write yet are carried as text.
		"Pivot":            {{&plan.Pivot{Keys: []plan.Key{{Name: "g"}}, Split: []plan.Key{{Name: "s"}}, Aggs: []plan.Agg{{Name: "t", Fn: plan.AggCount, Native: "count"}}}, nil, "chart count AS t over g by s"}},
		"Totals":           {{&plan.Totals{Row: true}, nil, "addtotals"}},
		"Transaction":      {{&plan.Transaction{By: []string{"k"}}, nil, "transaction k"}},
		"BagUnpack":        {{&plan.BagUnpack{Column: "f"}, nil, "spath input=f"}},
		"MakeSeries":       {{&plan.MakeSeries{TimeColumn: "t", Aggs: []plan.Agg{{Name: "c", Fn: plan.AggCount, Native: "count"}}}, nil, "stats count AS c BY _time"}},
		"MvApply":          {{&plan.MvApply{Name: "f", Value: field("f"), Sub: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: []plan.Stage{&plan.Filter{Cond: truth}}}}, nil, "mvexpand f"}},
		"TopNested":        {{&plan.TopNested{Levels: []plan.TopLevel{{N: "5", Of: []string{"f"}, By: []plan.Agg{{Name: "c", Fn: plan.AggCount, Native: "count"}}}}}, nil, "stats count AS c BY f"}},
		"MapSearch":        {{&plan.MapSearch{Search: "search index=a x=$f$", Fields: []string{"f"}, MaxSearches: "10"}, nil, `map search="search index=a x=$f$" maxsearches=10`}},
		"AnomalyDetection": {{&plan.AnomalyDetection{Fields: []string{"f"}, Method: "zscore", Threshold: "3"}, nil, "anomalydetection f method=zscore threshold=3"}},
		"Transpose":        {{&plan.Transpose{Limit: "0", ColumnName: "status", HeaderField: "category"}, nil, "transpose 0 column_name=status header_field=category"}},
		"FillNull":         {{&plan.FillNull{Value: &plan.Lit{Kind: plan.String, Text: "-"}}, nil, `fillnull value="-"`}},
		"Tstats":           {{&plan.Tstats{Datamodel: "Endpoint.Processes", Aggs: []plan.Agg{{Name: "count", Fn: plan.AggCount, Native: "count"}}}, nil, "tstats count from datamodel=Endpoint.Processes"}},
		"TopValues":        {{&plan.TopValues{N: "10", Fields: []string{"uri"}, By: []string{"status"}, CountField: "requests", PercentField: "percent", ShowCount: true, ShowPercent: false, OtherStr: "OTHER"}, nil, "top limit=10 useother=t countfield=requests showperc=f uri by status"}},
		"Makemv":           {{&plan.Makemv{Field: "f", Tokenizer: "([^,]+),?"}, nil, `makemv tokenizer="([^,]+),?" f`}},
		"Bucket":           {{&plan.Bucket{Field: "f", Bins: "10"}, nil, "bucket f bins=10"}},
		"Untable":          {{&plan.Untable{Key: "host", NameColumn: "metric", ValueColumn: "value"}, nil, "untable host metric value"}},
		"Cluster":          {{&plan.Cluster{ShowCount: true, CountField: "cluster_count", LabelField: "cluster_label"}, nil, "cluster showcount=t"}},
		"Trendline":        {{&plan.Trendline{Terms: []plan.TrendTerm{{Kind: "sma", Period: "5", Field: "f", Name: "trend"}}}, nil, "trendline sma5(f) AS trend"}},
		"Mstats":           {{&plan.Mstats{Aggs: []plan.Agg{{Name: "avg(_value)", Fn: plan.AggAvg, Native: "avg", Args: []plan.Expr{field("_value")}}}, Keys: []plan.Key{{Name: "metric_name"}}, TimeSpan: "30s"}, nil, "mstats avg(_value) BY metric_name span=30s"}},
		"Foreach":          {{&plan.Foreach{Fields: []string{"f"}, Body: "eval <<FIELD>>_pct=round(<<FIELD>>*100, 2)"}, nil, "foreach f [eval <<FIELD>>_pct=round(<<FIELD>>*100, 2)]"}},
		"Gentimes":         {{&plan.Gentimes{Start: "-30"}, nil, "gentimes start=-30"}},
		"Predict":          {{&plan.Predict{Fields: []string{"f"}, FutureTimespan: "7"}, nil, "predict f future_timespan=7"}},
		"Kmeans":           {{&plan.Kmeans{K: "3"}, nil, "kmeans k=3"}},
		"Xyseries":         {{&plan.Xyseries{XField: "month", YNameField: "product", YDataFields: []string{"revenue"}}, nil, "xyseries month product revenue"}},
		"OutputLookup":     {{&plan.OutputLookup{Filename: "blocked_ips.csv"}, nil, "outputlookup blocked_ips.csv"}},
		"OutputCSV":        {{&plan.OutputCSV{Filename: "threat_report.csv"}, nil, "outputcsv threat_report.csv"}},
		"Format":           {{&plan.Format{MaxResults: "100"}, nil, "format maxresults=100"}},
		"Opaque":           {{&plan.Opaque{Lang: plan.KQL, Reason: plan.NotMapped, What: "x", Text: "x"}, nil, ""}},
	}
}

// unwritten are the stage kinds no writer sees: translate.Write takes them out
// of the plan first (plan.OrderKept).
var unwritten = map[string]bool{"Unsorted": true}

// TestWriteEveryStage fails for a stage of the plan that has no case, and for
// one behind or in which the text of a truth value reaches a number.
func TestWriteEveryStage(t *testing.T) {
	source, err := os.ReadFile("../../plan/plan.go")
	if err != nil {
		t.Fatal(err)
	}
	cases := stageCases()
	declared := regexp.MustCompile(`func \(\*(\w+)\) stage\(\)`).FindAllStringSubmatch(string(source), -1)
	if len(declared) == 0 {
		t.Fatal("no stage found")
	}
	truth := &plan.Cmp{Op: plan.Eq, L: &plan.Field{Name: "a"}, R: plan.Str("x")}
	for _, d := range declared {
		if unwritten[d[1]] {
			continue
		}
		list := cases[d[1]]
		if len(list) == 0 {
			t.Errorf("stage %s has no case", d[1])
			continue
		}
		for i, c := range list {
			stages := []plan.Stage{&plan.Extend{Sets: []plan.Assign{{Name: "f", Value: truth}}}, c.stage}
			if e, ok := c.stage.(*plan.Expand); ok && e.Field == "l" {
				list := &plan.Aggregate{Aggs: []plan.Agg{{Name: "l", Fn: plan.AggList, Args: []plan.Expr{&plan.Field{Name: "f"}}}}}
				stages = slices.Insert(stages, 1, plan.Stage(list))
			}
			if c.after != nil {
				stages = append(stages, &plan.Extend{Sets: []plan.Assign{{Name: "z", Value: c.after}}})
			}
			q := &plan.Query{Lang: plan.KQL, Root: &plan.Pipeline{
				Source: &plan.Source{Kind: plan.SourceNamed, Names: []string{"T"}}, Stages: stages}}
			text := spl.Write(q).Text
			if c.want != "" && !strings.Contains(text, c.want) {
				t.Errorf("stage %s case %d: want %s\n%s", d[1], i, c.want, text)
			}
			if m := bareNumber.FindString(fallback.ReplaceAllString(text, "")); m != "" {
				t.Errorf("stage %s case %d: %s reads the text of a truth value:\n%s", d[1], i, m, text)
			}
		}
	}
}

// fallback is the number form of a column that may be no truth value, for the
// rows in which it is none.
var fallback = regexp.MustCompile(`true\(\), if\(tonumber[^\n]*`)

// bareNumber finds a truth column read as a number as it stands.
var bareNumber = regexp.MustCompile(`tonumber\((f|h|g|m|l)\)|\b(f|h|g) \+ 1`)
