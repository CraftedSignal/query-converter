package converter

import "testing"

// Kusto local function declarations remain source-owned when unused, and a
// reachable helper chain is consumed by its caller. These public expectations
// pin the complete translated text, including canonical source/comment carry
// formatting, independently of converter output.
func TestKQLNativeConsumedDeclarationPublicOutputs(t *testing.T) {
	for _, tc := range []struct {
		name, query, want string
	}{
		{
			name:  "unused local helper is preserved",
			query: `let NeverUsed=(n:long){let helper=(x:long){x>0}; helper(n)}; Events|where Score>1`,
			want:  "```let NeverUsed=(n:long){let helper=(x:long){x>0}; helper(n)}```\n```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX Score>1",
		},
		{
			name:  "reachable local helper is consumed",
			query: `let IsPositive=(n:long){let helper=(x:long){x>0}; helper(n)}; Events|where IsPositive(Score)`,
			want:  "```DATA SOURCE (kql): replace the placeholder with your data source.\n> Events```\nsearch index=YOUR_INDEX Score>0",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Convert(Request{Source: "kql", Target: "spl", Query: tc.query})
			if got.Status != "success" || got.Fidelity != "exact" || got.Output != tc.want || got.Beside != "" {
				t.Fatalf("public conversion = %+v; want exact output %q", got, tc.want)
			}
		})
	}
}
