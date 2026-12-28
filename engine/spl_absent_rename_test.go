package converter

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"

	spl "github.com/craftedsignal/spl-parser"
)

// Catch omission of an authored unbound RENAME pair: a missing old field
// deletes an existing destination in classic SPL. Expectations are literal;
// the row reader consumes source/actual output syntax, not converter IR or the
// native binding inventory which currently omits those pairs.
func TestSPLAbsentRenameEvidence(t *testing.T) {
	input := []planRow{
		{"id": float64(7), "x": "input", "z": "old", "outside": "kept"},
		{"id": float64(7), "x": nil, "z": "", "outside": "kept"},
		{"id": float64(0), "z": float64(17), "outside": nil},
	}
	for _, tc := range []struct {
		name, source, wantOutput string
		want                     []planRow
		missingColumns           []string
	}{
		{
			name:       "zero_binding_hidden",
			source:     `search index=alpha | fields - x | rename x AS z | table id`,
			wantOutput: `Source | project-away x | project-away z | project id`,
			want:       []planRow{{"id": float64(7)}, {"id": float64(7)}, {"id": float64(0)}},
		},
		{
			name:           "zero_binding_exposed_missing_column_stays_withheld",
			source:         `search index=alpha | fields - x | rename x AS z | table id z`,
			want:           []planRow{{"id": float64(7)}, {"id": float64(7)}, {"id": float64(0)}},
			missingColumns: []string{"z"},
		},
		{
			name:           "mixed_bound_then_unbound_exposed",
			source:         `search index=alpha | fields - x | eval a=1,z=9 | rename a AS b,x AS z | table id b z`,
			want:           []planRow{{"id": float64(7), "b": float64(1)}, {"id": float64(7), "b": float64(1)}, {"id": float64(0), "b": float64(1)}},
			missingColumns: []string{"z"},
		},
		{
			name:   "mixed_bound_then_unbound_hidden",
			source: `search index=alpha | fields - x | eval a=1,z=9 | rename a AS b,x AS z | table id b`,
			// SPL overwrites b; KQL PROJECT-RENAME requires b absent first.
			wantOutput: `Source | project-away x | extend a=1 | extend z=9 | project-away b | project-rename b=a | project-away z | project id, b`,
			want:       []planRow{{"id": float64(7), "b": float64(1)}, {"id": float64(7), "b": float64(1)}, {"id": float64(0), "b": float64(1)}},
		},
		{
			name:           "mixed_unbound_then_bound_exposed_compacted_ordinal",
			source:         `search index=alpha | fields - x | eval a=1,z=9 | rename x AS z,a AS b | table id b z`,
			want:           []planRow{{"id": float64(7), "b": float64(1)}, {"id": float64(7), "b": float64(1)}, {"id": float64(0), "b": float64(1)}},
			missingColumns: []string{"z"},
		},
		{
			name:       "ordinary_bound_pair_control",
			source:     `search index=alpha | fields - x | eval a=1 | rename a AS b | table id b`,
			wantOutput: `Source | project-away x | extend a=1 | project-away b | project-rename b=a | project id, b`,
			want:       []planRow{{"id": float64(7), "b": float64(1)}, {"id": float64(7), "b": float64(1)}, {"id": float64(0), "b": float64(1)}},
		},
		{
			name:       "no_rename_control",
			source:     `search index=alpha | fields - x | table id`,
			wantOutput: `Source | project-away x | project id`,
			want:       []planRow{{"id": float64(7)}, {"id": float64(7)}, {"id": float64(0)}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// One public Convert specimen per case. Full original native metadata
			// is retained in the test receipt before any output assertion.
			native := spl.AnalyzeQuery(tc.source)
			response := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
			sourceRows, sourceErr := absentRenameSyntaxRows("spl", tc.source, input)
			var targetRows []planRow
			var targetErr error
			if response.Output != "" {
				targetRows, targetErr = absentRenameSyntaxRows("kql", response.Output, input)
			}
			evidence, err := json.Marshal(struct {
				Source         string             `json:"source"`
				Native         *spl.SemanticQuery `json:"native"`
				Response       Response           `json:"response"`
				ExpectedOutput string             `json:"expected_output"`
				ExpectedRows   []planRow          `json:"expected_rows"`
				MissingColumns []string           `json:"declared_but_missing_columns,omitempty"`
				SourceRows     []planRow          `json:"source_syntax_rows"`
				TargetRows     []planRow          `json:"actual_target_syntax_rows,omitempty"`
				SourceError    string             `json:"source_reader_error,omitempty"`
				TargetError    string             `json:"target_reader_error,omitempty"`
			}{tc.source, native, response, tc.wantOutput, tc.want, tc.missingColumns, sourceRows, targetRows, absentRenameError(sourceErr), absentRenameError(targetErr)})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("ABSENT_RENAME_EVIDENCE %s", evidence)
			if native == nil || native.ExpressionIncomplete || len(native.Errors) != 0 || native.Dataflow == nil || !native.Dataflow.Complete {
				t.Errorf("the original specimen has no complete native proof")
			}
			if sourceErr != nil || !reflect.DeepEqual(sourceRows, tc.want) {
				t.Errorf("independent source rows=%v error=%v; literal want=%v", sourceRows, sourceErr, tc.want)
			}
			if response.Output != "" && (targetErr != nil || !reflect.DeepEqual(targetRows, tc.want)) {
				t.Errorf("actual emitted target changes authored bag: rows=%v error=%v want=%v", targetRows, targetErr, tc.want)
			}
			if tc.wantOutput == "" {
				if response.Output != "" || response.Status == "success" || response.Status == "warning" {
					t.Errorf("exposed missing column needs an explicit target schema policy; got %+v", response)
				}
				return
			}
			if response.Status != "warning" || response.Output != tc.wantOutput || response.Reportable {
				t.Errorf("authored rename deletion not retained: %+v; want %q", response, tc.wantOutput)
			}
		})
	}
}

func absentRenameError(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// A deliberately finite literal syntax model: no production predicates, IR,
// emitters, alias maps or native extracted binding lists provide expectations.
// Absent SPL TABLE cells remain absent map keys; a fabricated numeric z=9 is
// observably different without assuming general missing/null-cell equivalence.
func absentRenameSyntaxRows(language, source string, input []planRow) ([]planRow, error) {
	rows := make([]planRow, len(input))
	clone := func(row planRow) planRow {
		copy := planRow{}
		for key, value := range row {
			copy[key] = value
		}
		return copy
	}
	for i, row := range input {
		rows[i] = clone(row)
	}
	for i, raw := range strings.Split(source, "|") {
		text := strings.TrimSpace(raw)
		if i == 0 {
			if language == "spl" && text != "search index=alpha" || language == "kql" && text != "Source" {
				return nil, fmt.Errorf("reader source outside literal fixture: %q", text)
			}
			continue
		}
		command, args, ok := strings.Cut(text, " ")
		if !ok {
			return nil, fmt.Errorf("reader stage outside fixture: %q", text)
		}
		switch command {
		case "fields", "project-away":
			if command == "fields" {
				var present bool
				args, present = strings.CutPrefix(args, "- ")
				if !present {
					return nil, fmt.Errorf("reader only proves negative FIELDS")
				}
			}
			for _, name := range strings.Fields(strings.ReplaceAll(args, ",", " ")) {
				for _, row := range rows {
					delete(row, name)
				}
			}
		case "eval", "extend":
			for _, assignment := range strings.Split(args, ",") {
				name, rhs, found := strings.Cut(strings.TrimSpace(assignment), "=")
				if !found {
					return nil, fmt.Errorf("reader assignment outside fixture")
				}
				name, rhs = strings.TrimSpace(name), strings.TrimSpace(rhs)
				if rhs == "a_string" {
					for _, row := range rows {
						value, exists := row[rhs]
						if language == "spl" && (!exists || value == nil) {
							delete(row, name)
						} else if !exists {
							return nil, fmt.Errorf("KQL reads missing %q", rhs)
						} else {
							row[name] = value
						}
					}
					continue
				}
				value, err := strconv.ParseFloat(rhs, 64)
				if err != nil || math.IsInf(value, 0) || math.IsNaN(value) {
					return nil, fmt.Errorf("reader only proves fixture numeric literals: %q", rhs)
				}
				for _, row := range rows {
					row[name] = value
				}
			}
		case "rename", "project-rename":
			type pair struct{ old, output string }
			var pairs []pair
			for _, rawPair := range strings.Split(args, ",") {
				var old, output string
				if command == "rename" {
					parts := strings.Fields(rawPair)
					if len(parts) != 3 || !strings.EqualFold(parts[1], "AS") {
						return nil, fmt.Errorf("reader rename pair outside fixture: %q", rawPair)
					}
					old, output = parts[0], parts[2]
				} else {
					var found bool
					output, old, found = strings.Cut(rawPair, "=")
					if !found {
						return nil, fmt.Errorf("reader KQL rename outside fixture")
					}
					old, output = strings.TrimSpace(old), strings.TrimSpace(output)
				}
				pairs = append(pairs, pair{old, output})
			}
			if language == "kql" {
				// These finite fixtures declare input columns through their row
				// keys. A destination present in any row is a schema collision;
				// KQL PROJECT-RENAME does not overwrite that destination.
				for _, pair := range pairs {
					for _, row := range rows {
						if _, present := row[pair.output]; pair.old != pair.output && present {
							return nil, fmt.Errorf("KQL rename destination %q already exists", pair.output)
						}
					}
				}
			}
			for _, row := range rows {
				before := clone(row)
				for _, pair := range pairs {
					if pair.old != pair.output {
						delete(row, pair.old)
					}
				}
				for _, pair := range pairs {
					if pair.old == pair.output {
						continue
					}
					value, exists := before[pair.old]
					if language == "spl" && (!exists || value == nil) {
						delete(row, pair.output)
					} else if !exists {
						return nil, fmt.Errorf("KQL rename reads missing %q", pair.old)
					} else {
						row[pair.output] = value
					}
				}
			}
		case "table", "project":
			fields := strings.Fields(strings.ReplaceAll(args, ",", " "))
			for i, row := range rows {
				projected := planRow{}
				for _, name := range fields {
					if value, exists := row[name]; exists {
						projected[name] = value
					} else if language == "kql" {
						return nil, fmt.Errorf("KQL project reads missing %q", name)
					}
				}
				rows[i] = projected
			}
		default:
			return nil, fmt.Errorf("reader stage outside fixture: %q", command)
		}
	}
	return rows, nil
}

func TestSPLAbsentRenameSyntaxReaderPolicies(t *testing.T) {
	input := []planRow{{"id": float64(7), "a": float64(1), "b": float64(9)}}
	want := []planRow{{"id": float64(7), "b": float64(1)}}
	if rows, err := absentRenameSyntaxRows("spl", `search index=alpha | rename a AS b | table id b`, input); err != nil || !reflect.DeepEqual(rows, want) {
		t.Fatalf("classic SPL destination overwrite: rows=%v error=%v want=%v", rows, err, want)
	}
	if rows, err := absentRenameSyntaxRows("kql", `Source | project-rename b=a | project id, b`, input); err == nil {
		t.Fatalf("reader accepted KQL destination collision: %v", rows)
	}
	if rows, err := absentRenameSyntaxRows("kql", `Source | project-away b | project-rename b=a | project id, b`, input); err != nil || !reflect.DeepEqual(rows, want) {
		t.Fatalf("explicit deletion before KQL rename: rows=%v error=%v want=%v", rows, err, want)
	}
	for _, literal := range []string{"NaN", "+Inf", "-Inf"} {
		if rows, err := absentRenameSyntaxRows("spl", `search index=alpha | eval b=`+literal+` | table id b`, input); err == nil {
			t.Fatalf("reader admitted nonfinite %q: %v", literal, rows)
		}
	}
	for _, row := range []planRow{{"id": float64(7)}, {"id": float64(7), "unseen": "keep"}, {"id": float64(7), "unseen": nil}} {
		if rows, err := absentRenameSyntaxRows("spl", `search index=alpha | rename unseen AS unseen`, []planRow{row}); err != nil || !reflect.DeepEqual(rows, []planRow{row}) {
			t.Fatalf("identity must preserve present/absent input: rows=%v error=%v input=%v", rows, err, row)
		}
	}
}
