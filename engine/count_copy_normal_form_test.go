package converter_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	converter "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Kusto count() counts each summarization group's records; extend appends a
// fresh calculated column. On input x=[2,6], n and every fresh copy are 2.
// https://learn.microsoft.com/en-us/kusto/query/count-aggregation-function
// https://learn.microsoft.com/en-us/kusto/query/extend-operator
// These complete outputs, schema meanings and grades precede the shared pass.
func TestCountCopyNormalFormPublic(t *testing.T) {
	const native = "```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n"
	for _, c := range []struct {
		name, query, output, status, fidelity string
		notes                                 []string
	}{
		{"fresh alias", `Events | summarize n=count() | extend copy=n`, native + "| stats count AS n\n| eval copy=n", "success", "exact", nil},
		{"quoted alias", `Events | summarize n=count() | extend ['Number of Devices']=n`, native + "| stats count AS n\n| eval 'Number of Devices'=n", "success", "exact", nil},
		{"several aliases", `Events | summarize n=count() | extend a=n, b=n`, native + "| stats count AS n\n| eval a=n, b=n", "success", "exact", nil},
		// Adjacent copy steps have the same schema and values as one batched
		// eval. The writer must choose the stable spelling on its first pass.
		{"adjacent aliases", `Events | summarize n=count() | extend a=n | extend b=n`, native + "| stats count AS n\n| eval a=n, b=n", "success", "exact", nil},
		{"grouped alias", `Events | summarize n=count() by k | extend copy=n`, native + "| fillnull value=\"\" k\n| stats count AS n BY k\n| eval copy=n", "success", "exact", nil},
		{"existing argument assumption", `Events | summarize count(DeviceName) | extend ['Number of Devices']=count_DeviceName`, native + "| stats count AS count_DeviceName\n| eval 'Number of Devices'=count_DeviceName", "warning", "notes", []string{"assumed-definition"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			response, outcome := converter.ConvertWith(converter.Request{Source: plan.KQL, Target: plan.SPL, Query: c.query}, converter.Total)
			if outcome == nil || outcome.SelfCheck != "" || outcome.Agreement != "same" || response.Status != c.status || response.Fidelity != c.fidelity || response.Output != c.output {
				t.Errorf("response: %+v\noutcome: %+v\nwant %s/%s, same and:\n%s", response, outcome, c.status, c.fidelity, c.output)
			}
			var codes []string
			for _, note := range response.Notes {
				codes = append(codes, note.Code)
			}
			if !reflect.DeepEqual(codes, c.notes) {
				t.Errorf("notes = %v, want %v", codes, c.notes)
			}
			if len(response.Carried) != 1 || response.Carried[0].Text != "Events" || response.Carried[0].Reason != string(plan.DataSource) || response.Carried[0].Lossy {
				t.Errorf("carried = %+v, want only original data source", response.Carried)
			}
		})
	}
}

func TestCountCopyNormalFormWriterOwnership(t *testing.T) {
	const query = `Events | summarize n=count() | extend a=n | extend b=n`
	const output = "```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX\n| stats count AS n\n| eval a=n, b=n"
	q := kql.Read(query)
	before, _ := json.Marshal(q)
	first, second := spl.Write(q), spl.Write(q)
	if first.Text != output || !reflect.DeepEqual(first, second) {
		t.Fatalf("unstable writer results:\n%+v\n%+v", first, second)
	}
	if now, _ := json.Marshal(q); !bytes.Equal(before, now) {
		t.Fatal("writing normalized counts mutated its caller")
	}
	secondBefore, _ := json.Marshal(second)
	if len(first.Carried) == 0 {
		t.Fatal("writer lost original data source")
	}
	first.Carried[0].Text = "changed first result"
	first.Carried[0].Span.Start = 99
	if now, _ := json.Marshal(second); !bytes.Equal(secondBefore, now) {
		t.Fatal("writer results share a mutable carried view")
	}
	if now, _ := json.Marshal(q); !bytes.Equal(before, now) {
		t.Fatal("mutating a writer result changed its caller")
	}
}

// These are semantic counterparts, not canonical-text snapshots. Separate
// nondeterministic aggregate calls are deliberately outside the law below.
func TestCountCopyNormalFormCanonical(t *testing.T) {
	for _, c := range []struct{ name, copied, counted string }{
		{"one", `Events | summarize n=count() | extend copy=n`, `Events | summarize n=count(), copy=count()`},
		{"quoted", `Events | summarize n=count() | extend ['Number of Devices']=n`, `Events | summarize n=count(), ['Number of Devices']=count()`},
		{"several", `Events | summarize n=count() | extend a=n, b=n`, `Events | summarize n=count(), a=count(), b=count()`},
		{"adjacent", `Events | summarize n=count() | extend a=n | extend b=n`, `Events | summarize n=count(), a=count(), b=count()`},
		{"grouped", `Events | summarize n=count() by k | extend copy=n`, `Events | summarize n=count(), copy=count() by k`},
		{"nested let", `let part=Events | summarize n=count() | extend copy=n; part | project copy`, `let part=Events | summarize n=count(), copy=count(); part | project copy`},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, b := kql.Read(c.copied), kql.Read(c.counted)
			beforeA, beforeB := plan.Dump(a), plan.Dump(b)
			want, got := plan.Canon(a, plan.Loose{}), plan.Canon(b, plan.Loose{})
			if want != got {
				t.Errorf("count-copy counterparts differ:\n%s\n%s", want, got)
			}
			if plan.Dump(a) != beforeA || plan.Dump(b) != beforeB {
				t.Error("canonicalization mutated a source view")
			}
		})
	}
}
