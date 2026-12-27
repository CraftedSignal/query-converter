package spl_test

import (
	"reflect"
	"strings"
	"testing"

	converter "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Expectations were frozen before product code, from Kusto dynamic object
// accessors/tostring and SPL json_object/json_extract_exact documentation:
// https://learn.microsoft.com/en-us/kusto/query/scalar-data-types/dynamic
// https://learn.microsoft.com/en-us/kusto/query/tostring-function
// https://learn.microsoft.com/en-us/kusto/query/column-ifexists-function
// https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.3/evaluation-functions/json-functions
// Missing and explicit-null members must stringify as empty text. Exact keys
// must not become paths or positions. New support must not admit bare dynamic
// values, Boolean/array/nested bags, unproved keys, or arbitrary unknown bases.
func TestKQLStringMemberPublicContract(t *testing.T) {
	const source = "```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX"
	cases := []struct {
		name, query, output, status, fidelity string
		lossy                                 bool
	}{
		{"bag-computed", `Events | extend v = tostring(dynamic({"0":"Normal", "1":"Passive"})[tostring(mode)])`, source + "\n| eval v=coalesce(tostring(json_extract_exact(json_object(\"0\", \"Normal\", \"1\", \"Passive\"), coalesce(tostring(mode), \"\"))), \"\")", "warning", "notes", false},
		{"bag-string-key", `Events | extend v = tostring(dynamic({"1":"Passive"})["1"])`, source + "\n| eval v=coalesce(tostring(json_extract_exact(json_object(\"1\", \"Passive\"), \"1\")), \"\")", "warning", "notes", false},
		{"exact-key-characters", `Events | extend v = tostring(dynamic({"a.b":"dot","a{0}":"brace","1":"numeric","A":"upper","a":"lower","":"empty"})[tostring(key)])`, source + "\n| eval v=coalesce(tostring(json_extract_exact(json_object(\"a.b\", \"dot\", \"a{0}\", \"brace\", \"1\", \"numeric\", \"A\", \"upper\", \"a\", \"lower\", \"\", \"empty\"), coalesce(tostring(key), \"\"))), \"\")", "warning", "notes", false},
		{"null-valued-bag", `Events | extend v = tostring(dynamic({"a":null})[tostring(key)])`, source + "\n| eval v=coalesce(tostring(json_extract_exact(json_object(\"a\", null()), coalesce(tostring(key), \"\"))), \"\")", "warning", "notes", false},
		{"null-key-empty-name", `Events | extend v = tostring(dynamic({"":"empty"})[tostring(dynamic(null))])`, source + "\n| eval v=coalesce(tostring(json_extract_exact(json_object(\"\", \"empty\"), coalesce(tostring(null()), \"\"))), \"\")", "warning", "notes", false},
		{"guard-empty-bag", `Events | extend v = tostring(dynamic({})[tostring(key)])`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = tostring(dynamic({})[tostring(key)])```", "partial", "partial", true},
		{"nullable-column", `Events | extend v = tostring(column_ifexists("payload", dynamic(null)).name)`, source + "\n| eval v=coalesce(tostring(json_extract_exact(coalesce(payload, null()), \"name\")), \"\")", "warning", "notes", false},
		{"nullable-column-computed", `Events | extend v = tostring(column_ifexists("payload", dynamic(null))[tostring(key)])`, source + "\n| eval v=coalesce(tostring(json_extract_exact(coalesce(payload, null()), coalesce(tostring(key), \"\"))), \"\")", "warning", "notes", false},
		{"nullable-column-exact", `Events | extend v = tostring(column_ifexists("payload", dynamic(null))["a.b"])`, source + "\n| eval v=coalesce(tostring(json_extract_exact(coalesce(payload, null()), \"a.b\")), \"\")", "warning", "notes", false},
		{"guard-direct-index", `Events | extend v = dynamic({"a":"x"})[tostring(key)]`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = dynamic({\"a\":\"x\"})[tostring(key)]```", "partial", "partial", true},
		{"guard-boolean-bag", `Events | extend v = tostring(dynamic({"a":true})[tostring(key)])`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = tostring(dynamic({\"a\":true})[tostring(key)])```", "partial", "partial", true},
		{"guard-array-bag", `Events | extend v = tostring(dynamic({"a":[1,null]})[tostring(key)])`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = tostring(dynamic({\"a\":[1,null]})[tostring(key)])```", "partial", "partial", true},
		{"guard-nested-bag", `Events | extend v = tostring(dynamic({"a":{"b":1}})[tostring(key)])`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = tostring(dynamic({\"a\":{\"b\":1}})[tostring(key)])```", "partial", "partial", true},
		{"guard-number-bag", `Events | extend v = tostring(dynamic({"a":1})[tostring(key)])`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = tostring(dynamic({\"a\":1})[tostring(key)])```", "partial", "partial", true},
		{"guard-unknown-key", `Events | extend v = tostring(dynamic({"a":"x"})[key])`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = tostring(dynamic({\"a\":\"x\"})[key])```", "partial", "partial", true},
		{"guard-unknown-base", `Events | extend v = tostring(coalesce(a,b)[tostring(key)])`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = tostring(coalesce(a,b)[tostring(key)])```", "partial", "partial", true},
		{"guard-nonnull-fallback", `Events | extend v = tostring(column_ifexists("payload", dynamic({"a":"fallback"})).a)`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = tostring(column_ifexists(\"payload\", dynamic({\"a\":\"fallback\"})).a)```", "partial", "partial", true},
		{"guard-lower-null-composition", `Events | extend v = tostring(dynamic({"":"empty"})[tolower(tostring(dynamic(null)))])`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = tostring(dynamic({\"\":\"empty\"})[tolower(tostring(dynamic(null)))])```", "partial", "partial", true},
		{"guard-index-hidden-composition", `Events | extend v = tostring(dynamic({"inner":"found","":"empty"})[tostring(parse_json('{"":"inner"}')[tolower(tostring(dynamic(null)))])])`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = tostring(dynamic({\"inner\":\"found\",\"\":\"empty\"})[tostring(parse_json('{\"\":\"inner\"}')[tolower(tostring(dynamic(null)))])])```", "partial", "partial", true},
		{"guard-direct-concat-composition", `Events | extend v = tostring(dynamic({"x":"found","":"empty"})[tostring(strcat("x",tostring(dynamic(null))))])`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = tostring(dynamic({\"x\":\"found\",\"\":\"empty\"})[tostring(strcat(\"x\",tostring(dynamic(null))))])```", "partial", "partial", true},
		{"guard-boolean-literal-key", `Events | extend v = tostring(dynamic({"true":"lower","True":"upper"})[tostring(true)])`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = tostring(dynamic({\"true\":\"lower\",\"True\":\"upper\"})[tostring(true)])```", "partial", "partial", true},
		{"guard-numeric-literal-key", `Events | extend v = tostring(dynamic({"1":"one"})[tostring(1)])`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = tostring(dynamic({\"1\":\"one\"})[tostring(1)])```", "partial", "partial", true},
		{"guard-call-root-key", `Events | extend v = tostring(dynamic({"true":"lower","True":"upper"})[tostring(parse_json(flag))])`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = tostring(dynamic({\"true\":\"lower\",\"True\":\"upper\"})[tostring(parse_json(flag))])```", "partial", "partial", true},
		{"guard-computed-index-key", `Events | extend v = tostring(dynamic({"a":"found"})[tostring(payload[tostring(key)])])`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = tostring(dynamic({\"a\":\"found\"})[tostring(payload[tostring(key)])])```", "partial", "partial", true},
		{"guard-string-call-key", `Events | extend v = tostring(dynamic({"a":"found"})[strcat("a", "")])`, "```PARTIAL TRANSLATION: 1 part is not translated (index). Each is kept below in a NOT TRANSLATED comment at its place.```\n" + source + "\n```NOT TRANSLATED (kql, not-mapped, index): no translation rule for this step yet.\n> extend v = tostring(dynamic({\"a\":\"found\"})[strcat(\"a\", \"\")])```", "partial", "partial", true},
		{"field-key-format-assumption", `Events | extend v = tostring(dynamic({"true":"lower","True":"upper"})[tostring(flag)])`, source + "\n| eval v=coalesce(tostring(json_extract_exact(json_object(\"true\", \"lower\", \"True\", \"upper\"), coalesce(tostring(flag), \"\"))), \"\")", "warning", "notes", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if complete, diagnostics := converter.CheckCompleteness(plan.KQL, c.query); !complete {
				t.Fatalf("invalid minimized source: %+v", diagnostics)
			}
			request := converter.Request{Source: plan.KQL, Target: plan.SPL, Query: c.query}
			response, outcome := converter.ConvertWith(request, converter.Total)
			if outcome == nil || outcome.SelfCheck != "" {
				t.Fatalf("self-check: %+v", outcome)
			}
			if response.Output != c.output || response.Status != c.status || response.Fidelity != c.fidelity {
				t.Errorf("response: %+v\nwant %s/%s and:\n%s", response, c.status, c.fidelity, c.output)
			}
			wantCarried := 1
			if c.lossy {
				wantCarried++
			}
			if len(response.Carried) != wantCarried {
				t.Fatalf("carried parts: %+v", response.Carried)
			}
			data := response.Carried[0]
			if data.Language != plan.KQL || data.Text != "Events" || data.Reason != string(plan.DataSource) || data.What != "" || data.Lossy || data.Start != 0 || data.End != 6 {
				t.Errorf("source carrier: %+v", data)
			}
			if c.lossy {
				part := response.Carried[1]
				if part.Language != plan.KQL || part.Text != c.query[9:] || part.Reason != string(plan.NotMapped) || part.What != "index" || !part.Lossy || part.Start != 9 || part.End != len(c.query) {
					t.Errorf("lossy carrier: %+v", part)
				}
			}
			var wantNotes []converter.Note
			var wantDiagnostics []converter.Diagnostic
			if c.lossy {
				wantDiagnostics = []converter.Diagnostic{{Severity: "warning", Code: "partial-translation", Message: "1 part(s) of the source are not translated. Each is kept as text with its reason."}}
			} else {
				wantNotes = []converter.Note{{Code: plan.NoteFunctionNuance, Message: "SPL keeps JSON as text; json_extract reads its members.", Start: 29, End: len(c.query) - 1}}
				if c.name == "bag-computed" || c.name == "exact-key-characters" || c.name == "null-valued-bag" || c.name == "nullable-column-computed" || c.name == "field-key-format-assumption" {
					wantNotes = append(wantNotes, converter.Note{Code: plan.NoteFunctionNuance, Message: "SPL formats Boolean member keys as True/False; KQL uses true/false. Numeric, datetime, duration, array and object key formatting is not confirmed to match KQL.", Start: 29, End: len(c.query) - 1})
				}
				if strings.HasPrefix(c.name, "nullable-column") {
					wantNotes = append(wantNotes, converter.Note{Code: plan.NoteFunctionNuance, Message: "SPL formats Boolean JSON members as True/False. Other non-string member conversion and formatting is not confirmed to match KQL.", Start: 29, End: len(c.query) - 1})
				}
				wantNotes = append(wantNotes, converter.Note{Code: plan.NoteNotConfirmed, Message: "Read back, this result did not compare as the same query as the source. Review it before use."})
				for _, note := range wantNotes {
					wantDiagnostics = append(wantDiagnostics, converter.Diagnostic{Severity: "warning", Code: note.Code, Message: note.Message, Line: 1, Column: note.Start + 1})
				}
			}
			wantDiagnostics = append(wantDiagnostics, converter.Diagnostic{Severity: "warning", Code: "data-source-mapping", Message: "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."})
			if !reflect.DeepEqual(response.Notes, wantNotes) {
				t.Errorf("notes: %+v\nwant: %+v", response.Notes, wantNotes)
			}
			if !reflect.DeepEqual(response.Diagnostics, wantDiagnostics) {
				t.Errorf("diagnostics: %+v\nwant: %+v", response.Diagnostics, wantDiagnostics)
			}

			standard := converter.Convert(request)
			if standard.Output != c.output || standard.Status != c.status || standard.Fidelity != c.fidelity {
				t.Errorf("default API differs: %+v", standard)
			}
		})
	}
}

// The own-language JSON conversion keeps its source form. The KQL wrapper
// introduced above must never rewrite SPL-origin tostring member calls.
func TestSPLStringMemberOriginControl(t *testing.T) {
	const query = `search index=main | eval v=tostring(json_extract_exact(json_object("a", "x"), "a"))`
	response := converter.Convert(converter.Request{Source: plan.SPL, Target: plan.SPL, Query: query})
	if response.Output != query || response.Status != "success" || response.Fidelity != "exact" || len(response.Carried) != 0 || len(response.Notes) != 0 {
		t.Errorf("own-language response: %+v", response)
	}
}

// A literal key is still an exact extractor after the native public reader
// and writer run. Converting SPL to itself bypasses these APIs.
func TestSPLExactMemberNativeFixedPoint(t *testing.T) {
	const source = `search index=main | eval v=coalesce(tostring(json_extract_exact(json_object("a", "x"), "a")), "")`
	const want = "search index=main\n| eval v=coalesce(tostring(json_extract_exact(json_object(\"a\", \"x\"), \"a\")), \"\")"
	first := spl.Write(spl.Read(source))
	if first.Text != want || len(first.Carried) != 0 || len(first.Notes) != 0 {
		t.Fatalf("native output: %+v\nwant:\n%s", first, want)
	}
	second := spl.Write(spl.Read(first.Text))
	if second.Text != want || len(second.Carried) != 0 || len(second.Notes) != 0 {
		t.Errorf("native fixed point: %+v\nwant:\n%s", second, want)
	}
}
