package kql

import (
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// These expectations distinguish a literal dotted column from an ordered
// member chain before the writer runs, then require KQL output to preserve it.
func TestStructuredAccessorReadWriteIdentity(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{
			name: "literal dotted column",
			text: `T | where ["p.n"] == 1`,
			want: "kql\nsource named [T] origin source kql \"T\"\nfilter (eq $p.n 1)\n",
		},
		{
			name: "nested member",
			text: `T | where ["p"]["n"] == 1`,
			want: "kql\nsource named [T] origin source kql \"T\"\nfilter (eq (index $p \"n\") 1)\n",
		},
		{
			name: "dot member chain",
			text: `T | where p.q.r == 1`,
			want: "kql\nsource named [T] origin source kql \"T\"\nfilter (eq (index (index $p \"q\") \"r\") 1)\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := Read(tc.text)
			if got := plan.Dump(q); got != tc.want {
				t.Fatalf("read plan:\n%s\nwant:\n%s", got, tc.want)
			}
			written := Write(q)
			if written.Text == "" {
				t.Fatal("writer returned empty text")
			}
			if got := plan.Dump(Read(written.Text)); got != tc.want {
				t.Fatalf("read-back plan:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}
