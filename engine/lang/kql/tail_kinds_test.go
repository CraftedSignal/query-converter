package kql_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// SPL calculations that the plan holds, written into KQL and read back as the
// same query. Each expectation follows the two vendors' definitions.
func TestSPLKinds(t *testing.T) {
	for _, c := range []struct {
		spl     string
		want    []string
		note    string // a note code the result has to carry
		carried bool   // the step stays kept as text
	}{
		// streamstats by: the sum and the count run for each key apart, over
		// the rows in their order, which stays (row_cumsum and row_number
		// restart at a new key). A row without the key gets no value.
		{
			spl: `index=a | sort 0 t | streamstats sum(amount) as total by category`,
			want: []string{
				"| extend _seq1_0 = row_number()\n| sort by category asc, _seq1_0 asc\n| extend total = iff(isnotempty(category), row_cumsum(coalesce(toreal(amount), 0.0), category != prev(category)), real(null))\n| sort by _seq1_0 asc\n| project-away _seq1_0",
			},
			note: "missing-values",
		},
		{
			spl:  `index=a | sort 0 t | streamstats count as n by user host`,
			want: []string{"| sort by user asc, host asc, _seq1_0 asc", "| extend n = iff(isnotempty(user) and isnotempty(host), row_number(1, user != prev(user) or host != prev(host)), long(null))"},
		},
		// Without a sort the rows are SPL's: the most recent first, which the
		// reading states.
		{spl: `index=a | streamstats sum(amount) as total by category`, want: []string{"| sort by TimeGenerated desc\n| extend _seq1_0 = row_number()"}},
		// The value of a row before is another form; a window is not written.
		{spl: `index=a | sort 0 t | streamstats window=10 sum(amount) as total by category`, carried: true},
		// The output takes the name of a column that is there: what rows
		// without the key then hold is not said.
		{spl: `index=a | sort 0 t | streamstats sum(amount) as amount by category`, carried: true},
		// The earliest and the latest time of the events are the least and
		// the greatest time (min, max).
		{spl: `index=a | stats earliest(_time) as first_seen latest(_time) as last_seen by user`, want: []string{"summarize first_seen = min(TimeGenerated), last_seen = max(TimeGenerated) by user"}},
		// The least time of the events that pass a test is that too: the value of
		// the expression in the row with the least event time is arg_min over it.
		{spl: `index=a | stats earliest(eval(if(r=1, _time, null()))) as d by u`, want: []string{"summarize d = arg_min(TimeGenerated, iff(r == 1, TimeGenerated, datetime(null))) by u"}},
		// A time or nothing is a time or a null of the time type: the two
		// branches of iff have one type.
		{spl: `index=a | eval d=if(r=1, _time, null())`, want: []string{"extend d = iff(r == 1, TimeGenerated, datetime(null))"}},
		// Of another field it is the value in the earliest event: arg_min over
		// the event time, which min does not give.
		{spl: `index=a | stats earliest(login) as login by user`, want: []string{"summarize login = arg_min(TimeGenerated, login) by user"}},
		// Names of weekdays and months, which format_datetime does not have
		// (dayofweek, monthofyear).
		{
			spl: `index=a | convert timeformat="%a %B %d %Y" ctime(_time) AS Date`,
			want: []string{
				`dynamic(["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"])[toint(dayofweek(TimeGenerated) / 1d)]`,
				`dynamic(["January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"])[monthofyear(TimeGenerated) - 1]`,
				`format_datetime(TimeGenerated, "dd yyyy")`,
			},
		},
		{spl: `index=a | eval d=strftime(_time, "%A %b")`, want: []string{`["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"]`, `["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"]`}},
		// A value looked up in a block whose test uses the time reads back.
		{spl: `index=a | sort 0 t | streamstats current=f last(eval(if(a=1,_time,null()))) as p by k`, want: []string{"| lookup kind=leftouter"}},
		// An element of a dynamic array is dynamic: a name alone is still a
		// text.
		{spl: `index=a | eval d=strftime(_time, "%a") | where d="Sun"`, want: []string{`extend d = strcat(dynamic(["Sun",`}},
		// The locale's date and time is written as the US English Linux form.
		{spl: `index=a | eval d=strftime(_time, "%c")`, want: []string{"format_datetime"}, note: "time-format"},
	} {
		out := translate.Translate(plan.SPL, plan.KQL, c.spl, nil)
		if out.SelfCheck != "" || out.Agreement == translate.Differs {
			t.Errorf("%s: self-check %q, agreement %q\n%s\n%s", c.spl, out.SelfCheck, out.Agreement, out.Difference, out.Text)
		}
		if got := strings.Contains(out.Text, "NOT TRANSLATED"); got != c.carried {
			t.Errorf("%s: carried %v, want %v\n%s", c.spl, got, c.carried, out.Text)
		}
		for _, want := range c.want {
			if !strings.Contains(out.Text, want) {
				t.Errorf("%s: want %q in\n%s", c.spl, want, out.Text)
			}
		}
		if c.note != "" && !slices.ContainsFunc(out.Notes, func(n plan.Note) bool { return n.Code == c.note }) {
			t.Errorf("%s: want a %s note in %v", c.spl, c.note, out.Notes)
		}
	}
}
