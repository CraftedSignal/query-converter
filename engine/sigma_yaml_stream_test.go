package converter

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type sigmaYAMLStreamCase struct {
	ID               string   `json:"id"`
	Purpose          string   `json:"purpose"`
	Query            string   `json:"query"`
	ExpectedErrors   []string `json:"expected_errors"`
	ExpectedResource bool     `json:"expected_resource"`
	AdjudicationOnly bool     `json:"adjudication_only"`
}

type sigmaYAMLDocumentShape struct {
	DocumentKind string `json:"document_kind"`
	RootKind     string `json:"root_kind"`
	Tag          string `json:"tag"`
	Value        string `json:"value"`
	Style        int    `json:"style"`
	Anchor       string `json:"anchor"`
}

type sigmaYAMLEmptyProfileCase struct {
	ID                  string                   `json:"id"`
	Purpose             string                   `json:"purpose"`
	Query               string                   `json:"query"`
	ExpectedErrors      []string                 `json:"expected_errors"`
	ExpectedResource    bool                     `json:"expected_resource"`
	ExpectedDecodeError bool                     `json:"expected_decode_error"`
	ExpectedDocuments   []sigmaYAMLDocumentShape `json:"expected_documents"`
}

func TestSigmaYAMLStreamCases(t *testing.T) {
	data, err := os.ReadFile("testdata/sigma_yaml_stream_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []sigmaYAMLStreamCase
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.ID, func(t *testing.T) {
			errs, resource := syntaxErrors("sigma", tc.Query)
			t.Logf("purpose=%q actual_errors=%q actual_resource=%t", tc.Purpose, errs, resource)
			if tc.AdjudicationOnly {
				logYAMLDecoderShapes(t, tc.Query)
				return
			}
			if !equalStrings(errs, tc.ExpectedErrors) {
				t.Errorf("syntax errors = %q; want %q", errs, tc.ExpectedErrors)
			}
			if resource != tc.ExpectedResource {
				t.Errorf("resource = %t; want %t", resource, tc.ExpectedResource)
			}
		})
	}
}

func TestSigmaYAMLEmptyProfiles(t *testing.T) {
	data, err := os.ReadFile("testdata/sigma_yaml_empty_profile_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []sigmaYAMLEmptyProfileCase
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.ID, func(t *testing.T) {
			errs, resource := syntaxErrors("sigma", tc.Query)
			shapes, decodeErr := decodeYAMLDocumentShapes(tc.Query)
			t.Logf("purpose=%q actual_errors=%q actual_resource=%t", tc.Purpose, errs, resource)
			t.Logf("typed_documents=%+v", shapes)
			if decodeErr != nil {
				t.Logf("typed_document_decode_error=%q", decodeErr.Error())
			}
			if !equalStrings(errs, tc.ExpectedErrors) {
				t.Errorf("syntax errors = %q; want %q", errs, tc.ExpectedErrors)
			}
			if resource != tc.ExpectedResource {
				t.Errorf("resource = %t; want %t", resource, tc.ExpectedResource)
			}
			if (decodeErr != nil) != tc.ExpectedDecodeError {
				t.Errorf("decode error present = %t; want %t", decodeErr != nil, tc.ExpectedDecodeError)
			}
			if !equalYAMLDocumentShapes(shapes, tc.ExpectedDocuments) {
				t.Errorf("typed document shapes = %+v; want %+v", shapes, tc.ExpectedDocuments)
			}
		})
	}
}

func decodeYAMLDocumentShapes(query string) ([]sigmaYAMLDocumentShape, error) {
	decoder := yaml.NewDecoder(strings.NewReader(query))
	var shapes []sigmaYAMLDocumentShape
	for {
		var document yaml.Node
		err := decoder.Decode(&document)
		if err == io.EOF {
			return shapes, nil
		}
		if err != nil {
			return shapes, err
		}
		shape := sigmaYAMLDocumentShape{DocumentKind: yamlKindName(document.Kind)}
		if len(document.Content) == 1 {
			root := document.Content[0]
			shape.RootKind = yamlKindName(root.Kind)
			shape.Tag = root.ShortTag()
			shape.Value = root.Value
			shape.Style = int(root.Style)
			shape.Anchor = root.Anchor
		}
		shapes = append(shapes, shape)
	}
}

func yamlKindName(kind yaml.Kind) string {
	switch kind {
	case yaml.DocumentNode:
		return "DocumentNode"
	case yaml.ScalarNode:
		return "ScalarNode"
	case yaml.MappingNode:
		return "MappingNode"
	case yaml.SequenceNode:
		return "SequenceNode"
	case yaml.AliasNode:
		return "AliasNode"
	default:
		return fmt.Sprintf("Kind(%d)", kind)
	}
}

func equalYAMLDocumentShapes(left, right []sigmaYAMLDocumentShape) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func logYAMLDecoderShapes(t *testing.T, query string) {
	t.Helper()
	decoder := yaml.NewDecoder(strings.NewReader(query))
	for document := 0; ; document++ {
		var node yaml.Node
		err := decoder.Decode(&node)
		if err == io.EOF {
			t.Logf("decoder_document=%d result=EOF", document)
			return
		}
		if err != nil {
			t.Logf("decoder_document=%d error=%q", document, err.Error())
			return
		}
		root := "none"
		if len(node.Content) == 1 {
			root = yamlNodeShape(node.Content[0])
		}
		t.Logf("decoder_document=%d node_kind=%d content=%d root=%s", document, node.Kind, len(node.Content), root)
	}
}

func yamlNodeShape(node *yaml.Node) string {
	return strings.Join([]string{
		"kind=" + fmt.Sprint(node.Kind),
		"tag=" + node.Tag,
		"value=" + node.Value,
		"content=" + itoa(len(node.Content)),
	}, ",")
}

func itoa(value int) string {
	return fmt.Sprintf("%d", value)
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}
