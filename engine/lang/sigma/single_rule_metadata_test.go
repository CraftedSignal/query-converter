package sigma

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/plan"
	"gopkg.in/yaml.v3"
)

type singleRuleMetadataCarrier struct {
	Language string `json:"language"`
	Reason   string `json:"reason"`
	What     string `json:"what"`
	Text     string `json:"text"`
}

type singleRuleMetadataCase struct {
	Name      string                      `json:"name"`
	Fragments []string                    `json:"fragments"`
	Whats     []string                    `json:"whats"`
	Native    []string                    `json:"native"`
	Carriers  []singleRuleMetadataCarrier `json:"carriers"`
}

type singleRuleMetadataFixture struct {
	Primary struct {
		Input    string                      `json:"input"`
		Expected string                      `json:"expected"`
		Metadata []string                    `json:"metadata"`
		Carriers []singleRuleMetadataCarrier `json:"carriers"`
	} `json:"primary"`
	Controls    []singleRuleMetadataCase `json:"controls"`
	Correlation struct {
		Input         string   `json:"input"`
		Titles        []string `json:"titles"`
		SourceFixture string   `json:"source_fixture"`
	} `json:"correlation"`
}

func singleRuleMetadataFixtures(t *testing.T) singleRuleMetadataFixture {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(here), "testdata", "single_rule_metadata_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f singleRuleMetadataFixture
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestSingleRuleMetadataWriter(t *testing.T) {
	f := singleRuleMetadataFixtures(t)
	if len(f.Controls) != 14 {
		t.Fatalf("metadata control inventory changed: %d", len(f.Controls))
	}

	got := Write(kql.Read(f.Primary.Input)).Text
	if got != f.Primary.Expected {
		t.Errorf("component duplicate-title writer output differs:\n got:\n%s\nwant:\n%s", got, f.Primary.Expected)
	}
	if err := checkSingleRuleMetadataRecovery(f.Primary.Metadata, f.Primary.Carriers, got); err != nil {
		t.Errorf("primary metadata recovery: %v", err)
	}
	corrupted := strings.Replace(f.Primary.Expected, "      text: 'title: Sent bytes above ten'", "", 1)
	if corrupted == f.Primary.Expected {
		t.Fatal("corruption guard did not alter the frozen expected output")
	}
	if err := checkSingleRuleMetadataRecovery(f.Primary.Metadata, f.Primary.Carriers, corrupted); err == nil {
		t.Error("metadata corruption guard accepted an output with the repeated title dropped")
	}

	for _, tc := range f.Controls {
		t.Run(tc.Name, func(t *testing.T) {
			q := metadataWriterPlan(tc)
			got := Write(q).Text
			if err := checkMetadataProjection(tc, got); err != nil {
				t.Fatal(err)
			}
		})
	}

	t.Run("native_correlation_titles_remain_per_document", func(t *testing.T) {
		got := Write(Read(f.Correlation.Input)).Text
		titles, err := topLevelDocumentTitles(got)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(titles, f.Correlation.Titles) {
			t.Fatalf("correlation document titles = %v, want %v", titles, f.Correlation.Titles)
		}
	})
}

func metadataWriterPlan(tc singleRuleMetadataCase) *plan.Query {
	var text strings.Builder
	blocks := make([]*plan.Opaque, 0, len(tc.Fragments))
	for i, fragment := range tc.Fragments {
		if i > 0 {
			text.WriteByte('\n')
		}
		start := text.Len()
		text.WriteString(fragment)
		what := ""
		if i < len(tc.Whats) {
			what = tc.Whats[i]
		} else if key, _, ok := strings.Cut(strings.TrimSpace(fragment), ":"); ok {
			what = strings.Trim(strings.TrimSpace(key), "\"'")
		}
		blocks = append(blocks, &plan.Opaque{Span: plan.Span{Start: start, End: text.Len()}, Lang: plan.Sigma, Text: fragment, Reason: plan.Metadata, What: what})
	}
	return &plan.Query{Lang: plan.Sigma, Text: text.String(), Blocks: blocks, Root: &plan.Pipeline{
		Source: &plan.Source{Kind: plan.SourceNone},
		Stages: []plan.Stage{&plan.Filter{Cond: &plan.Cmp{Op: plan.Eq, L: plan.F("status"), R: plan.Str("200")}}},
	}}
}

func checkMetadataProjection(tc singleRuleMetadataCase, output string) error {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(output), &doc); err != nil {
		return fmt.Errorf("writer output is not one YAML mapping: %w", err)
	}
	hasTitle := false
	for _, fragment := range tc.Native {
		key, value, err := oneMetadataProperty(fragment)
		if err != nil {
			return fmt.Errorf("bad authored native expectation %q: %w", fragment, err)
		}
		got, ok := doc[key]
		if !ok || fmt.Sprint(got) != value {
			return fmt.Errorf("native %s = %v, want %q", key, got, value)
		}
		hasTitle = hasTitle || key == keyTitle
	}
	if !hasTitle {
		if got := doc[keyTitle]; got != fillerTitle {
			return fmt.Errorf("rejected title suppressed or changed filler title: %v", got)
		}
	}
	gotCarriers, err := structuredMetadataCarriers(doc)
	if err != nil {
		return err
	}
	if !slices.Equal(gotCarriers, tc.Carriers) {
		return fmt.Errorf("structured metadata carriers = %#v, want %#v", gotCarriers, tc.Carriers)
	}
	return nil
}

func structuredMetadataCarriers(doc map[string]any) ([]singleRuleMetadataCarrier, error) {
	raw, ok := doc["x-untranslated"]
	if !ok {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("x-untranslated is not a structured list: %T", raw)
	}
	got := make([]singleRuleMetadataCarrier, 0, len(items))
	for i, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("x-untranslated item %d is not a mapping: %T", i, item)
		}
		got = append(got, singleRuleMetadataCarrier{
			Language: fmt.Sprint(entry["language"]),
			Reason:   fmt.Sprint(entry["reason"]),
			What:     fmt.Sprint(entry["what"]),
			Text:     fmt.Sprint(entry["text"]),
		})
	}
	return got, nil
}

func oneMetadataProperty(fragment string) (string, string, error) {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(fragment), &doc); err != nil {
		return "", "", err
	}
	if len(doc) != 1 {
		return "", "", errors.New("expected one mapping property")
	}
	for key, value := range doc {
		return key, fmt.Sprint(value), nil
	}
	return "", "", errors.New("empty metadata mapping")
}

func checkSingleRuleMetadataRecovery(want []string, carriers []singleRuleMetadataCarrier, output string) error {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(output), &doc); err != nil {
		return fmt.Errorf("output is not valid single-rule YAML: %w", err)
	}
	gotCarriers, err := structuredMetadataCarriers(doc)
	if err != nil {
		return err
	}
	if !slices.Equal(gotCarriers, carriers) {
		return fmt.Errorf("structured metadata carriers = %#v, want %#v", gotCarriers, carriers)
	}
	q := Read(output)
	var got []string
	for _, block := range q.Blocks {
		if block.Lang == plan.Sigma && block.Reason == plan.Metadata {
			got = append(got, block.Text)
		}
	}
	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("recovered metadata = %#v, want %#v", got, want)
	}
	return nil
}

func topLevelDocumentTitles(text string) ([]string, error) {
	nodes, ok := decode(text)
	if !ok {
		return nil, errors.New("writer output did not decode as YAML documents")
	}
	var titles []string
	for i, node := range nodes {
		if node.Kind != yaml.DocumentNode || len(node.Content) != 1 || node.Content[0].Kind != yaml.MappingNode {
			return nil, fmt.Errorf("correlation output document %d is not a mapping", i)
		}
		root := node.Content[0]
		for j := 0; j+1 < len(root.Content); j += 2 {
			if root.Content[j].Value == keyTitle {
				titles = append(titles, root.Content[j+1].Value)
				break
			}
		}
	}
	return titles, nil
}
