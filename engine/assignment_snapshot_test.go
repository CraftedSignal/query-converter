package converter

import (
	"strings"
	"testing"
)

// Original pilot sources and independently authored final row maps are immutable.
func TestAssignmentSnapshotOriginalPilotTwelve(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   string
		row    planRow
	}{
		{"Events | extend a=5,b=-2 | extend c=(a-b) | extend a=(a+b),b=(a+1) | extend out=((a+(3*b))+(7*c)) | project out", "search index=YOUR_INDEX | eval a=5 | eval b=(-2) | eval c=(a - b) | eval a=json_array((a + b), (a + 1)) | eval b=json_extract(a, \"{1}\") | eval a=json_extract(a, \"{0}\") | eval out=((a + (3 * b)) + (7 * c)) | table out", planRow{"out": float64(70)}},
		{"Events | extend a=-6,b=3 | extend c=(a-b) | extend a=(a+b),b=(a+1) | extend out=((a+(3*b))+(7*c)) | project out,b,c", "search index=YOUR_INDEX | eval a=(-6) | eval b=3 | eval c=(a - b) | eval a=json_array((a + b), (a + 1)) | eval b=json_extract(a, \"{1}\") | eval a=json_extract(a, \"{0}\") | eval out=((a + (3 * b)) + (7 * c)) | table out b c", planRow{"out": float64(-81), "b": float64(-5), "c": float64(-9)}},
		{"Events | extend a=0,b=-8 | extend c=(a-b) | extend a=(a+b),b=(a+1) | extend out=((a+(3*b))+(7*c)) | project out,a,b,id", "search index=YOUR_INDEX | eval a=0 | eval b=(-8) | eval c=(a - b) | eval a=json_array((a + b), (a + 1)) | eval b=json_extract(a, \"{1}\") | eval a=json_extract(a, \"{0}\") | eval out=((a + (3 * b)) + (7 * c)) | table out a b id", planRow{"out": float64(51), "a": float64(-8), "b": float64(1), "id": float64(17)}},
		{"Events | extend a=5,b=-3 | extend c=(a-b) | extend b=(a+b),a=(b+1) | extend out=((a+(3*b))+(7*c)) | project out", "search index=YOUR_INDEX | eval a=5 | eval b=(-3) | eval c=(a - b) | eval b=json_array((a + b), (b + 1)) | eval a=json_extract(b, \"{1}\") | eval b=json_extract(b, \"{0}\") | eval out=((a + (3 * b)) + (7 * c)) | table out", planRow{"out": float64(60)}},
		{"Events | extend a=-6,b=2 | extend c=(a-b) | extend b=(a+b),a=(b+1) | extend out=((a+(3*b))+(7*c)) | project out,b,c", "search index=YOUR_INDEX | eval a=(-6) | eval b=2 | eval c=(a - b) | eval b=json_array((a + b), (b + 1)) | eval a=json_extract(b, \"{1}\") | eval b=json_extract(b, \"{0}\") | eval out=((a + (3 * b)) + (7 * c)) | table out b c", planRow{"out": float64(-65), "b": float64(-4), "c": float64(-8)}},
		{"Events | extend a=-1,b=7 | extend c=(a-b) | extend b=(a+b),a=(b+1) | extend out=((a+(3*b))+(7*c)) | project out,a,b,id", "search index=YOUR_INDEX | eval a=(-1) | eval b=7 | eval c=(a - b) | eval b=json_array((a + b), (b + 1)) | eval a=json_extract(b, \"{1}\") | eval b=json_extract(b, \"{0}\") | eval out=((a + (3 * b)) + (7 * c)) | table out a b id", planRow{"out": float64(-30), "a": float64(8), "b": float64(6), "id": float64(17)}},
		{"Events | extend a=5,b=-4 | extend c=(a-b) | extend a=(a*b),b=(a+2) | extend out=((a+(3*b))+(7*c)) | project out", "search index=YOUR_INDEX | eval a=5 | eval b=(-4) | eval c=(a - b) | eval a=json_array((a * b), (a + 2)) | eval b=json_extract(a, \"{1}\") | eval a=json_extract(a, \"{0}\") | eval out=((a + (3 * b)) + (7 * c)) | table out", planRow{"out": float64(64)}},
		{"Events | extend a=-6,b=1 | extend c=(a-b) | extend a=(a*b),b=(a+2) | extend out=((a+(3*b))+(7*c)) | project out,b,c", "search index=YOUR_INDEX | eval a=(-6) | eval b=1 | eval c=(a - b) | eval a=json_array((a * b), (a + 2)) | eval b=json_extract(a, \"{1}\") | eval a=json_extract(a, \"{0}\") | eval out=((a + (3 * b)) + (7 * c)) | table out b c", planRow{"out": float64(-67), "b": float64(-4), "c": float64(-7)}},
		{"Events | extend a=-1,b=6 | extend c=(a-b) | extend a=(a*b),b=(a+2) | extend out=((a+(3*b))+(7*c)) | project out,a,b,id", "search index=YOUR_INDEX | eval a=(-1) | eval b=6 | eval c=(a - b) | eval a=json_array((a * b), (a + 2)) | eval b=json_extract(a, \"{1}\") | eval a=json_extract(a, \"{0}\") | eval out=((a + (3 * b)) + (7 * c)) | table out a b id", planRow{"out": float64(-52), "a": float64(-6), "b": float64(1), "id": float64(17)}},
		{"Events | extend a=5,b=-5 | extend c=(a-b) | extend b=(a*b),a=(b-2) | extend out=((a+(3*b))+(7*c)) | project out", "search index=YOUR_INDEX | eval a=5 | eval b=(-5) | eval c=(a - b) | eval b=json_array((a * b), (b - 2)) | eval a=json_extract(b, \"{1}\") | eval b=json_extract(b, \"{0}\") | eval out=((a + (3 * b)) + (7 * c)) | table out", planRow{"out": float64(-12)}},
		{"Events | extend a=-6,b=0 | extend c=(a-b) | extend b=(a*b),a=(b-2) | extend out=((a+(3*b))+(7*c)) | project out,b,c", "search index=YOUR_INDEX | eval a=(-6) | eval b=0 | eval c=(a - b) | eval b=json_array((a * b), (b - 2)) | eval a=json_extract(b, \"{1}\") | eval b=json_extract(b, \"{0}\") | eval out=((a + (3 * b)) + (7 * c)) | table out b c", planRow{"out": float64(-44), "b": float64(0), "c": float64(-6)}},
		{"Events | extend a=-1,b=5 | extend c=(a-b) | extend b=(a*b),a=(b-2) | extend out=((a+(3*b))+(7*c)) | project out,a,b,id", "search index=YOUR_INDEX | eval a=(-1) | eval b=5 | eval c=(a - b) | eval b=json_array((a * b), (b - 2)) | eval a=json_extract(b, \"{1}\") | eval b=json_extract(b, \"{0}\") | eval out=((a + (3 * b)) + (7 * c)) | table out a b id", planRow{"out": float64(-54), "a": float64(3), "b": float64(-5), "id": float64(17)}},
	} {
		t.Run(tc.source, func(t *testing.T) {
			native := convertProven(Request{Source: "kql", Target: "kql", Query: tc.source})
			if native.Status != "success" || native.Output != tc.source {
				t.Fatalf("native bytes changed: %+v", native)
			}
			r := convertProven(Request{Source: "kql", Target: "spl", Query: tc.source})
			if r.Status != "warning" || r.Output == "" {
				t.Fatalf("original snapshot refused: %+v", r)
			}
			if !strings.Contains(r.Output, "json_array(") || !strings.Contains(r.Output, "json_extract(") {
				t.Fatalf("missing whole snapshot region: %+v", r)
			}
			initial := []planRow{{"id": float64(17), "code": float64(9), "__snapshot_0": "untouched", "__query_converter_snapshot_0": planRow{"nested": "untouched"}}}
			assertPlanRows(t, snapshotSyntaxRows(t, "kql", tc.source, initial), []planRow{tc.row})
			assertPlanRows(t, snapshotSyntaxRows(t, "spl", r.Output, initial), []planRow{tc.row})
			if r.Output != tc.want {
				t.Fatalf("exact snapshot output:\ngot %s\nwant %s", r.Output, tc.want)
			}
		})
	}
}
