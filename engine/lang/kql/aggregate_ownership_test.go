package kql_test

import (
	"reflect"
	"testing"

	converter "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Kusto returns the grouping columns and each authored aggregate result.
// https://learn.microsoft.com/en-us/kusto/query/summarize-operator
// With x=[2,6], count=2 and sum/count=4. A key _rate_1="A" must remain
// "A"; an authored count alias of that name must remain 2. Helpers cannot
// overwrite either, regardless of item order. These plans and complete native
// outputs were fixed before the implementation, not taken from readback.
func TestAggregateHelperOwnership(t *testing.T) {
	const source = "source named [Events] origin source kql \"Events\"\n"
	const native = "```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n"
	for _, c := range []struct{ name, query, reading, output string }{
		{
			"ordinary", `Events | summarize rate = sum(x)/count()`,
			"kql\n" + source + "aggregate by [] [_rate_1=sum($x), _rate_2=count()]\nextend rate=(/ $_rate_1 $_rate_2)\nproject drop [_rate_1, _rate_2]\n",
			native + "| stats sum(x) AS _rate_1, count AS _rate_2\n| eval rate=_rate_1 / _rate_2\n| fields - _rate_1 _rate_2",
		},
		{
			"alias before", `Events | summarize _rate_1 = count(), rate = sum(x)/count()`,
			"kql\n" + source + "aggregate by [] [_rate_1=count(), _rate_1_2=sum($x), _rate_2=count()]\nextend rate=(/ $_rate_1_2 $_rate_2)\nproject drop [_rate_1_2, _rate_2]\n",
			native + "| stats count AS _rate_1, sum(x) AS _rate_1_2\n| eval _rate_2=_rate_1\n| eval rate=_rate_1_2 / _rate_2\n| fields - _rate_1_2 _rate_2",
		},
		{
			"alias after", `Events | summarize rate = sum(x)/count(), _rate_1 = count()`,
			"kql\n" + source + "aggregate by [] [_rate_1_2=sum($x), _rate_2=count(), _rate_1=count()]\nextend rate=(/ $_rate_1_2 $_rate_2)\nproject drop [_rate_1_2, _rate_2]\n",
			native + "| stats sum(x) AS _rate_1_2, count AS _rate_2\n| eval _rate_1=_rate_2\n| eval rate=_rate_1_2 / _rate_2\n| fields - _rate_1_2 _rate_2",
		},
		{
			"group key", `Events | summarize rate = sum(x)/count() by _rate_1`,
			"kql\n" + source + "aggregate keep-missing by [_rate_1] [_rate_1_2=sum($x), _rate_2=count()]\nextend rate=(/ $_rate_1_2 $_rate_2)\nproject drop [_rate_1_2, _rate_2]\n",
			native + "| fillnull value=\"\" _rate_1\n| stats sum(x) AS _rate_1_2, count AS _rate_2 BY _rate_1\n| eval rate=_rate_1_2 / _rate_2\n| fields - _rate_1_2 _rate_2",
		},
		{
			"quoted alias", `Events | summarize rate = sum(x)/count(), ['_rate_1'] = count()`,
			"kql\n" + source + "aggregate by [] [_rate_1_2=sum($x), _rate_2=count(), _rate_1=count()]\nextend rate=(/ $_rate_1_2 $_rate_2)\nproject drop [_rate_1_2, _rate_2]\n",
			native + "| stats sum(x) AS _rate_1_2, count AS _rate_2\n| eval _rate_1=_rate_2\n| eval rate=_rate_1_2 / _rate_2\n| fields - _rate_1_2 _rate_2",
		},
		{
			"occupied suffix", `Events | summarize rate = sum(x)/count(), _rate_1 = count(), _rate_1_2 = count()`,
			"kql\n" + source + "aggregate by [] [_rate_1_3=sum($x), _rate_2=count(), _rate_1=count(), _rate_1_2=count()]\nextend rate=(/ $_rate_1_3 $_rate_2)\nproject drop [_rate_1_3, _rate_2]\n",
			native + "| stats sum(x) AS _rate_1_3, count AS _rate_2\n| eval _rate_1=_rate_2, _rate_1_2=_rate_2\n| eval rate=_rate_1_3 / _rate_2\n| fields - _rate_1_3 _rate_2",
		},
		{
			"scalar binding", `let _rate_1 = 10; Events | summarize rate = sum(x)/count() + _rate_1`,
			"kql\nlet _rate_1 = 10\n" + source + "aggregate by [] [_rate_1_2=sum($x), _rate_2=count()]\nextend rate=(+ (/ $_rate_1_2 $_rate_2) $_rate_1)\nproject drop [_rate_1_2, _rate_2]\n",
			native + "| stats sum(x) AS _rate_1_2, count AS _rate_2\n| eval rate=_rate_1_2 / _rate_2 + 10\n| fields - _rate_1_2 _rate_2",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			q := kql.Read(c.query)
			if got := plan.Dump(q); got != c.reading {
				t.Errorf("plan:\n%s\nwant:\n%s", got, c.reading)
			}
			if err := plan.Coverage(q); err != nil {
				t.Fatalf("source accounting: %v", err)
			}
			before := plan.Dump(q)
			prepared := plan.InlineLets(q).Query
			preparedBefore := plan.Dump(prepared)
			_ = spl.Write(prepared)
			req := converter.Request{Source: plan.KQL, Target: plan.SPL, Query: c.query}
			response, outcome := converter.ConvertWith(req, converter.Total)
			if outcome == nil || outcome.SelfCheck != "" || outcome.Agreement != "same" || response.Status != "success" || response.Fidelity != "exact" || response.Output != c.output || len(response.Notes) != 0 {
				t.Errorf("response: %+v\noutcome: %+v\nwant success/exact and:\n%s", response, outcome, c.output)
			}
			if len(response.Carried) != 1 || response.Carried[0].Language != plan.KQL || response.Carried[0].Reason != string(plan.DataSource) || response.Carried[0].Text != "Events" || response.Carried[0].Lossy {
				t.Errorf("carried: %+v, want only the original source", response.Carried)
			}
			if got := converter.Convert(req); !reflect.DeepEqual(got, response) {
				t.Errorf("public entry points disagree: %+v\n%+v", got, response)
			}
			if plan.Dump(q) != before || plan.Dump(prepared) != preparedBefore {
				t.Error("writing mutated the source or prepared reading")
			}
		})
	}
}

func TestAggregateHelperComposedNames(t *testing.T) {
	const source = "kql\nsource named [Events] origin source kql \"Events\"\n"
	for _, c := range []struct{ query, reading string }{
		{
			`Events | summarize rate_a = sum(x)/count(), take_any(_rate['a_1'])`,
			"aggregate by [] [_rate_a_1_2=sum($x), _rate_a_2=count(), _rate_a_1=any((index $_rate \"a_1\"))]\nextend rate_a=(/ $_rate_a_1_2 $_rate_a_2)\nproject drop [_rate_a_1_2, _rate_a_2]\n",
		},
		{
			`Events | summarize rate_a_b = sum(x)/count(), take_any(_rate['a'].b_1)`,
			"aggregate by [] [_rate_a_b_1_2=sum($x), _rate_a_b_2=count(), _rate_a_b_1=any((index (index $_rate \"a\") \"b_1\"))]\nextend rate_a_b=(/ $_rate_a_b_1_2 $_rate_a_b_2)\nproject drop [_rate_a_b_1_2, _rate_a_b_2]\n",
		},
		{
			`Events | summarize a = sum(x)/count(), a_1 = sum(y)/count(), _a_1 = count()`,
			"aggregate by [] [_a_1_2=sum($x), _a_2=count(), _a_1_1=sum($y), _a_1_2_2=count(), _a_1=count()]\nextend a=(/ $_a_1_2 $_a_2), a_1=(/ $_a_1_1 $_a_1_2_2)\nproject drop [_a_1_2, _a_2, _a_1_1, _a_1_2_2]\n",
		},
		{
			`Events | summarize rate = sum(x)/count(), arg_max(t, _rate_1)`,
			"aggregate by [] [_rate_1_2=sum($x), _rate_2=count(), t=argmax($t $_rate_1)]\nextend rate=(/ $_rate_1_2 $_rate_2)\nproject drop [_rate_1_2, _rate_2]\n",
		},
		{
			`Events | summarize rate = sum(x)/count() by _rate.1`,
			"aggregate keep-missing by [_rate_1=(index $_rate \"1\")] [_rate_1_2=sum($x), _rate_2=count()]\nextend rate=(/ $_rate_1_2 $_rate_2)\nproject drop [_rate_1_2, _rate_2]\n",
		},
		{
			`Events | summarize rate = sum(x)/count(), take_any(_rate.1)`,
			"aggregate by [] [_rate_1_2=sum($x), _rate_2=count(), _rate_1=any((index $_rate \"1\"))]\nextend rate=(/ $_rate_1_2 $_rate_2)\nproject drop [_rate_1_2, _rate_2]\n",
		},
		{
			`Events | summarize (sum(x)/count()), _Column1_1 = count()`,
			"aggregate by [] [_Column1_1_2=sum($x), _Column1_2=count(), _Column1_1=count()]\nextend Column1=(/ $_Column1_1_2 $_Column1_2)\nproject drop [_Column1_1_2, _Column1_2]\n",
		},
		{
			`Events | summarize rate = sum(x)/count(), (_rate_1, _rate_2) = percentiles(x, 50, 95)`,
			"aggregate by [] [_rate_1_2=sum($x), _rate_2_2=count(), _rate_1=percentile($x 50), _rate_2=percentile($x 95)]\nextend rate=(/ $_rate_1_2 $_rate_2_2)\nproject drop [_rate_1_2, _rate_2_2]\n",
		},
	} {
		t.Run(c.query, func(t *testing.T) {
			q := kql.Read(c.query)
			if got := plan.Dump(q); got != source+c.reading {
				t.Errorf("plan:\n%s\nwant:\n%s", got, source+c.reading)
			}
			if err := plan.Coverage(q); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// An unknown input schema can contain any proposed helper name. Preserve the
// entire step until a representation can keep those outputs without helpers.
// This guard must apply regardless of the wildcard aggregate's item order.
func TestAggregateHelperUnknownOutputs(t *testing.T) {
	for _, item := range []string{"arg_max(t, *)", "arg_min(t, *)", "take_any(*)"} {
		for _, body := range []string{"rate=sum(x)/count(), " + item, item + ", rate=sum(x)/count()"} {
			query := "Events | summarize " + body
			q := kql.Read(query)
			want := "kql\nsource named [Events] origin source kql \"Events\"\nopaque not-mapped kql summarize \"summarize " + body + "\"\n"
			if got := plan.Dump(q); got != want {
				t.Errorf("%s: plan:\n%s\nwant:\n%s", query, got, want)
			}
			if err := plan.Coverage(q); err != nil {
				t.Fatal(err)
			}
		}
	}
}
