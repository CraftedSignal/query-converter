package kql_test

import (
	"fmt"
	"testing"

	converter "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Reversing the comparison operands reverses only ordered operators. Pin the
// finite set, including equality/inequality and ordinary fields, before the
// writer follows SPL's literal-right orientation.
func TestReversedLiteralTimeComparisonsAreStable(t *testing.T) {
	const prefix = "```DATA SOURCE (kql): replace the placeholder with your data source.\n> T```\nsearch index=YOUR_INDEX"
	for _, stamp := range []struct{ text, format string }{
		{"2020-10-01T01:00:00Z", "%Y-%m-%dT%H:%M:%S%Z"},
		{"2020-10-01T01:00:00.001Z", "%Y-%m-%dT%H:%M:%S.%N%Z"},
	} {
		for _, field := range []struct{ source, target string }{{"TimeGenerated", "_time"}, {"OtherTime", "OtherTime"}} {
			for _, op := range []struct{ source, target, window string }{
				{"<", ">", "earliest"}, {"<=", ">=", "earliest"},
				{">", "<", "latest"}, {">=", "<=", ""},
				{"==", "=", ""}, {"!=", "!=", ""},
			} {
				query := fmt.Sprintf("T | where todatetime(%q) %s %s", stamp.text, op.source, field.source)
				t.Run(query, func(t *testing.T) {
					comparison := fmt.Sprintf("%s %s strptime(%q, %q)", field.target, op.target, stamp.text, stamp.format)
					// Kusto's null != a non-null timestamp is true. An ordinary
					// nullable field needs its null guard; event time is total.
					// https://learn.microsoft.com/kusto/query/scalar-data-types/null-values
					if field.target != "_time" && op.source == "!=" {
						comparison = "isnull(" + field.target + ") OR " + comparison
					}
					want := prefix + "\n| where " + comparison
					if field.target == "_time" && stamp.text == "2020-10-01T01:00:00Z" && op.window != "" {
						want = prefix + " " + op.window + "=10/01/2020:01:00:00"
					}
					response, outcome := converter.ConvertWith(converter.Request{Source: plan.KQL, Target: plan.SPL, Query: query}, converter.Total)
					if outcome == nil || outcome.SelfCheck != "" || response.Output != want {
						t.Fatalf("response: %+v\noutcome: %+v\nwant:\n%s", response, outcome, want)
					}
					if len(response.Carried) != 1 || response.Carried[0].Text != "T" || response.Carried[0].Lossy {
						t.Errorf("only the original data source should be carried: %+v", response.Carried)
					}
				})
			}
		}
	}
}

// SPL's absolute earliest bound is MM/DD/YYYY:HH:MM:SS. The known KQL
// timestamp must be recognized before the filter is placed, so writing its
// reading cannot move a where expression into a different search command.
// https://help.splunk.com/en/splunk-enterprise/search/spl-search-reference/9.4/time-format-variables-and-modifiers/time-modifiers
func TestLiteralTimeBoundIsStable(t *testing.T) {
	const want = "```DATA SOURCE (kql): replace the placeholder with your data source.\n> T```\nsearch index=YOUR_INDEX earliest=10/01/2020:01:00:00"
	for _, query := range []string{
		`T | where TimeGenerated >= todatetime("2020-10-01T01:00:00.000Z")`,
		`T | where todatetime("2020-10-01T01:00:00Z") <= TimeGenerated`,
		`T | where todatetime("2020-10-01T01:00:00.000Z") <= TimeGenerated`,
	} {
		t.Run(query, func(t *testing.T) {
			response, outcome := converter.ConvertWith(converter.Request{Source: plan.KQL, Target: plan.SPL, Query: query}, converter.Total)
			if outcome == nil || outcome.SelfCheck != "" {
				t.Fatalf("no checked translation: %+v", outcome)
			}
			if response.Output != want || response.Status != "warning" || response.Fidelity != "notes" {
				t.Errorf("response: %+v\nwant warning/notes and output:\n%s", response, want)
			}
			if len(response.Carried) != 1 || response.Carried[0].Text != "T" || response.Carried[0].Lossy {
				t.Errorf("only the original data source should be carried: %+v", response.Carried)
			}
			noted := false
			for _, note := range response.Notes {
				noted = noted || note.Code == plan.NoteTimeFormat
			}
			if !noted {
				t.Error("absolute search time needs the existing target-timezone note")
			}
		})
	}
}

// Kusto documents totime() as the deprecated alias of totimespan(), not of
// todatetime(): https://learn.microsoft.com/kusto/query/totimespan-function.
// These source-derived plans and second counts are fixed before the alias is
// added. Both the reader and the native writer are public caller paths.
func TestTimeSpanAlias(t *testing.T) {
	const source = "source named [Events] origin source kql \"Events\"\n"
	const nativeSource = "```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n"
	for _, c := range []struct {
		name, query, reading, native string
	}{
		{
			name:    "direct duration",
			query:   `Events | extend duration = totime(5m)`,
			reading: "kql\n" + source + "extend duration=tospan(span(5m))\n",
			native:  nativeSource + "| eval duration=300",
		},
		{
			name:    "scalar binding",
			query:   `let interval = totime(1h); Events | extend duration = interval`,
			reading: "kql\nlet interval = tospan(span(1h))\n" + source + "extend duration=$interval\n",
			native:  nativeSource + "| eval duration=3600",
		},
		{
			name:    "timestamp remains distinct",
			query:   `Events | extend timestamp = todatetime("2024-01-01"), duration = totime(5m)`,
			reading: "kql\n" + source + "extend timestamp=totime(\"2024-01-01\"), duration=tospan(span(5m))\n",
			native:  nativeSource + "| eval timestamp=strptime(\"2024-01-01\", \"%Y-%m-%d\"), duration=300",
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
			out := spl.Write(plan.InlineLets(q).Query)
			if out.Text != c.native {
				t.Errorf("native SPL:\n%s\nwant:\n%s", out.Text, c.native)
			}
			if len(out.Carried) != 1 || out.Carried[0].Reason != plan.DataSource || out.Carried[0].Text != "Events" {
				t.Errorf("carried parts: %+v, want only the original data source", out.Carried)
			}
			for _, part := range out.Carried {
				if part.Reason.Lossy() {
					t.Errorf("duration was not translated: %+v", part)
				}
			}
		})
	}
}

func TestTimeSpanAliasArity(t *testing.T) {
	for _, query := range []string{
		`Events | extend duration = totime()`,
		`Events | extend duration = totime(5m, 1h)`,
	} {
		q := kql.Read(query)
		extend, ok := q.Root.Stages[0].(*plan.Extend)
		if !ok || len(extend.Sets) != 1 {
			t.Fatalf("%s: expected one assignment", query)
		}
		call, ok := extend.Sets[0].Value.(*plan.Call)
		if !ok || call.Fn != "" || call.Native != "totime" {
			t.Errorf("%s: invalid arity became a built-in: %#v", query, extend.Sets[0].Value)
		}
	}
}
