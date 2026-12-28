package converter

import "testing"

func TestModernElasticEQLDoesNotInheritPermissiveLegacyCapabilities(t *testing.T) {
	for _, query := range []string{`T | where a == b`, `T | where a == 1 | sort by a asc | take 5`, `T | sort by a asc | take 5 | where a == 1`} {
		r := convertProven(Request{Source: "kql", Target: "eql", Query: query})
		if r.Status != "unsupported" || r.Output != "" {
			t.Fatalf("parser permissiveness became invalid modern EQL output: %+v", r)
		}
	}
}
