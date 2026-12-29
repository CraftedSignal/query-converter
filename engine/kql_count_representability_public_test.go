package converter

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

type kqlCountPublicSpec struct {
	Cases []struct {
		Name   string `json:"name"`
		Source string `json:"source"`
		Target string `json:"target"`
		Query  string `json:"query"`
		Want   struct {
			Status            string   `json:"status"`
			Fidelity          string   `json:"fidelity"`
			OutputNonempty    bool     `json:"output_nonempty"`
			OutputEmpty       bool     `json:"output_empty"`
			OutputContains    []string `json:"output_contains"`
			DiagnosticsAbsent []string `json:"diagnostics_absent"`
			Carried           []struct {
				Text   string `json:"text"`
				Reason string `json:"reason"`
			} `json:"carried"`
			Diagnostics []struct {
				Code   string `json:"code"`
				Line   int    `json:"line"`
				Column int    `json:"column"`
			} `json:"diagnostics"`
		} `json:"want"`
	} `json:"cases"`
}

// This public caller oracle pins the bounded representation behavior of SPL
// head counts that KQL can and cannot read back. It does not assert vendor
// validity for the oversized SPL count.
func TestKQLCountRepresentabilityPublicCaller(t *testing.T) {
	data, err := os.ReadFile("kql_count_representability_spec/overflow_public_caller.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec kqlCountPublicSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	for _, tc := range spec.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			response := Convert(Request{Source: tc.Source, Target: tc.Target, Query: tc.Query})
			if response.Status != tc.Want.Status || response.Fidelity != tc.Want.Fidelity {
				t.Errorf("response status/fidelity = %q/%q; want %q/%q", response.Status, response.Fidelity, tc.Want.Status, tc.Want.Fidelity)
			}
			if tc.Want.OutputNonempty && response.Output == "" {
				t.Error("output is empty; want readable translated output")
			}
			if tc.Want.OutputEmpty && response.Output != "" {
				t.Errorf("output = %q; want empty", response.Output)
			}
			for _, part := range tc.Want.OutputContains {
				if !strings.Contains(response.Output, part) {
					t.Errorf("output does not contain %q: %q", part, response.Output)
				}
			}
			for _, wanted := range tc.Want.Carried {
				found := false
				for _, got := range response.Carried {
					if got.Text == wanted.Text && got.Reason == wanted.Reason {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("carried parts = %+v; missing text %q with reason %q", response.Carried, wanted.Text, wanted.Reason)
				}
			}
			for _, absent := range tc.Want.DiagnosticsAbsent {
				for _, diagnostic := range response.Diagnostics {
					if diagnostic.Code == absent {
						t.Errorf("diagnostic %q unexpectedly present: %+v", absent, diagnostic)
					}
				}
			}
			for _, wanted := range tc.Want.Diagnostics {
				found := false
				for _, got := range response.Diagnostics {
					if got.Code == wanted.Code && got.Line == wanted.Line && got.Column == wanted.Column {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("diagnostics = %+v; missing %q at %d:%d", response.Diagnostics, wanted.Code, wanted.Line, wanted.Column)
				}
			}
		})
	}
}
