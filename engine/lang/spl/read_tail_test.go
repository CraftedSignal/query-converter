package spl

import (
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// TestReadTail checks commands against the long form the reference describes
// them with: both must give one plan.
func TestReadTail(t *testing.T) {
	stages := func(q string) string {
		var out []string
		for _, st := range Read(q).Root.Stages {
			dump := plan.Dump(&plan.Query{Lang: plan.SPL, Root: &plan.Pipeline{Source: &plan.Source{}, Stages: []plan.Stage{st}}})
			out = append(out, dump)
		}
		return strings.Join(out, "")
	}
	for _, c := range []struct{ short, long string }{
		// where: the LIKE operator is the like function (the where page).
		{`index=a | where ip LIKE "198.%"`, `index=a | where like(ip, "198.%")`},
		{`index=a | where NOT ip like "198.%" AND b=1`, `index=a | where NOT like(ip, "198.%") AND b=1`},
		// spath: a path ending in {} is the array as a multivalue field.
		{`index=a | spath input=p path=AWS{} output=o`, `index=a | spath input=p path=AWS output=o`},
		// accum: "maintains a running total of the specified numeric field".
		{`index=a | accum n AS total`, `index=a | streamstats sum(n) AS total`},
		// autoregress: "copies one or more previous values".
		{`index=a | autoregress v AS before p=1`, `index=a | streamstats current=f window=1 last(v) AS before`},
		{`index=a | autoregress v`, `index=a | streamstats current=f window=1 last(v) AS v_p1`},
	} {
		got, want := stages(c.short), stages(c.long)
		if got != want || strings.Contains(want, "opaque") {
			t.Errorf("%s\n got %s\nwant %s", c.short, got, want)
		}
	}
	// What the reference does not give stays kept.
	for _, q := range []string{
		`index=a | autoregress v p=1-3`,
		`index=a | foreach mode=multivalue m [eval <<ITEM>>=1]`,
		`index=a | stats latest(*) by k`,
		`index=a | spath input=p path=a{}.b output=o`,
	} {
		if dump := stages(q); !strings.Contains(dump, "opaque") {
			t.Errorf("%s: read as %s", q, dump)
		}
	}
}

// TestReadTailShapes checks the commands no SPL command says another way.
func TestReadTailShapes(t *testing.T) {
	for q, want := range map[string]string{
		// latest is the value seen last: with every field, the latest row.
		`index=a | stats latest(*) as * by host`: "aggregate by [host] [@time=argmax($@time *)]",
		// appendpipe "appends the result of the subpipeline to the search results".
		`index=a b=1 | appendpipe [ | where c=1 ]`: "union {source named [] origin source spl \"index=a\" | filter (eq $b 1) | filter (eq $c 1)}",
	} {
		if dump := plan.Dump(Read(q)); !strings.Contains(dump, want) {
			t.Errorf("%s: want %s\n%s", q, want, dump)
		}
	}
}
