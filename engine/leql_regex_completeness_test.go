package converter

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	leql "github.com/craftedsignal/leql-parser"
)

type leqlRegexCompletenessFixtureFile struct {
	SchemaVersion int                            `json:"schema_version"`
	Cases         []leqlRegexCompletenessFixture `json:"cases"`
}

type leqlRegexCompletenessFixture struct {
	ID                  string                  `json:"id"`
	Source              string                  `json:"source"`
	Query               string                  `json:"query"`
	QueryEncoding       string                  `json:"query_encoding,omitempty"`
	QueryHex            string                  `json:"query_hex,omitempty"`
	QueryUnit           string                  `json:"query_unit,omitempty"`
	ExpectedInputBytes  int                     `json:"expected_input_bytes,omitempty"`
	ExpectedComplete    bool                    `json:"expected_complete"`
	ExpectedDiagnostics []Diagnostic            `json:"expected_diagnostics"`
	ExpectedNative      *leqlRegexNativeFixture `json:"expected_native,omitempty"`
}

type leqlRegexNativeFixture struct {
	Errors               []string                `json:"errors"`
	ExpressionIncomplete bool                    `json:"expression_incomplete"`
	ExpressionPresent    bool                    `json:"expression_present"`
	SyntaxDiagnostics    []leql.SyntaxDiagnostic `json:"syntax_diagnostics"`
}

func loadLEQLRegexCompletenessFixtures(t *testing.T) []leqlRegexCompletenessFixture {
	t.Helper()
	data, err := os.ReadFile("testdata/leql_regex_completeness.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures leqlRegexCompletenessFixtureFile
	if err := json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	if fixtures.SchemaVersion != 1 || len(fixtures.Cases) == 0 {
		t.Fatalf("invalid LEQL regex completeness fixture header: %+v", fixtures)
	}
	return fixtures.Cases
}

func leqlRegexFixtureQuery(t *testing.T, fixture leqlRegexCompletenessFixture) string {
	t.Helper()
	switch fixture.QueryEncoding {
	case "":
		return fixture.Query
	case "hex-bytes":
		query, err := hex.DecodeString(fixture.QueryHex)
		if err != nil {
			t.Fatalf("decode %s query bytes: %v", fixture.ID, err)
		}
		return string(query)
	case "source-limit-plus-one":
		wantBytes := SourceByteLimit(fixture.Source) + 1
		if fixture.ExpectedInputBytes != wantBytes || len(fixture.QueryUnit) != 1 {
			t.Fatalf("%s limit input declaration mismatch: expected %d bytes; source limit is %d", fixture.ID, fixture.ExpectedInputBytes, SourceByteLimit(fixture.Source))
		}
		return strings.Repeat(fixture.QueryUnit, wantBytes)
	default:
		t.Fatalf("unknown query encoding %q in %s", fixture.QueryEncoding, fixture.ID)
		return ""
	}
}

func TestLEQLRegexCompletenessMatchesIndependentFixture(t *testing.T) {
	for _, fixture := range loadLEQLRegexCompletenessFixtures(t) {
		t.Run(fixture.ID, func(t *testing.T) {
			query := leqlRegexFixtureQuery(t, fixture)
			complete, diagnostics := CheckCompleteness(fixture.Source, query)
			if complete != fixture.ExpectedComplete || !slices.Equal(diagnostics, fixture.ExpectedDiagnostics) {
				t.Fatalf("CheckCompleteness fixture %s (%d query bytes) = (%t, %+v); want (%t, %+v)", fixture.ID, len(query), complete, diagnostics, fixture.ExpectedComplete, fixture.ExpectedDiagnostics)
			}
		})
	}
}

func TestLEQLRegexNativeProjectionMatchesIndependentFixture(t *testing.T) {
	for _, fixture := range loadLEQLRegexCompletenessFixtures(t) {
		if fixture.ExpectedNative == nil {
			continue
		}
		t.Run(fixture.ID, func(t *testing.T) {
			query := leqlRegexFixtureQuery(t, fixture)
			native := leql.AnalyzeQueryContext(context.Background(), query)
			gotNative := leqlRegexNativeFixture{
				Errors:               native.Errors,
				ExpressionIncomplete: native.ExpressionIncomplete,
				ExpressionPresent:    native.Expression != nil,
				SyntaxDiagnostics:    native.SyntaxDiagnostics,
			}
			if !slices.Equal(gotNative.Errors, fixture.ExpectedNative.Errors) ||
				gotNative.ExpressionIncomplete != fixture.ExpectedNative.ExpressionIncomplete ||
				gotNative.ExpressionPresent != fixture.ExpectedNative.ExpressionPresent ||
				!slices.Equal(gotNative.SyntaxDiagnostics, fixture.ExpectedNative.SyntaxDiagnostics) {
				t.Fatalf("native LEQL projection = %+v; want %+v", gotNative, *fixture.ExpectedNative)
			}
		})
	}
}

func TestLEQLEscapedParenthesisFixtureCannotBeCorruptedToIncomplete(t *testing.T) {
	var escapedParenthesis *leqlRegexCompletenessFixture
	for _, fixture := range loadLEQLRegexCompletenessFixtures(t) {
		if fixture.ID == "literal-parenthesis" {
			copy := fixture
			escapedParenthesis = &copy
			break
		}
	}
	if escapedParenthesis == nil {
		t.Fatal("fixture is missing the independently expected escaped-parenthesis query")
	}
	if escapedParenthesis.Source != "leql" || escapedParenthesis.Query != `where(message=/\(/)` ||
		!escapedParenthesis.ExpectedComplete || len(escapedParenthesis.ExpectedDiagnostics) != 0 {
		t.Fatalf("escaped-parenthesis completeness expectation was corrupted: %+v", *escapedParenthesis)
	}
	complete, diagnostics := CheckCompleteness(escapedParenthesis.Source, escapedParenthesis.Query)
	if !complete || len(diagnostics) != 0 {
		t.Fatalf("native-complete escaped-parenthesis query was rejected: complete=%t diagnostics=%+v", complete, diagnostics)
	}
}
