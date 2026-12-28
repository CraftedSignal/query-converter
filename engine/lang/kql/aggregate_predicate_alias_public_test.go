package kql_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	converter "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Predicate-expression labels are value-transparent and introduce no column.
// First returned argument labels can change generated result names. The frozen
// positional public outputs below predate this change; their equivalence oracle
// comes from Microsoft SimpleNamedExpression semantics, not from new readback.
// Independent present-scalar rows/schema and exact six-original provenance are
// retained in .Codex/blastoise-recovery-20261226/kql-summarize-gap.
// https://learn.microsoft.com/en-us/kusto/query/make-list-if-aggregation-function
// https://raw.githubusercontent.com/microsoft/Kusto-Query-Language/master/src/Kusto.Language/Binder/Binder_NodeBinder.cs

type predicateAliasCarry struct {
	Reason, What, Text string
	Lossy              bool
}
type predicateAliasNote struct{ Code, Message string }
type predicateAliasDiagnostic struct{ Severity, Code, Message string }
type predicateAliasPublic struct {
	Status, Fidelity, Output string
	Reportable               bool
	SelfCheck                string `json:"self_check"`
	Agreement, Difference    string
	Carried                  []predicateAliasCarry
	Notes                    []predicateAliasNote
	Diagnostics              []predicateAliasDiagnostic
}
type predicateAliasFixture struct {
	ID, Query      string
	Positive       bool
	WantDump       string               `json:"want_dump"`
	WantPublic     predicateAliasPublic `json:"want_public"`
	PredicateReads []string             `json:"predicate_reads"`
}

func TestAggregatePredicateAliasPublicRoles(t *testing.T) {
	var cases []predicateAliasFixture
	if err := json.Unmarshal([]byte(predicateAliasFrozenFixtures), &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 40 {
		t.Fatalf("frozen case population: %d", len(cases))
	}
	for _, c := range cases {
		t.Run(c.ID, func(t *testing.T) {
			q := kql.Read(c.Query)
			if got := plan.Dump(q); got != c.WantDump {
				t.Fatalf("source reading:\n%s\nwant:\n%s", got, c.WantDump)
			}
			if c.Positive {
				if err := plan.Coverage(q); err != nil {
					t.Fatalf("source coverage: %v", err)
				}
				if c.PredicateReads != nil {
					if len(q.Root.Stages) != 1 {
						t.Fatalf("predicate label added stages: %s", plan.Dump(q))
					}
					agg, ok := q.Root.Stages[0].(*plan.Aggregate)
					if !ok || len(agg.Aggs) != 1 || agg.Aggs[0].Name != "x" {
						t.Fatalf("predicate result ownership: %s", plan.Dump(q))
					}
					got := plan.Reads(agg.Aggs[0].Cond)
					sort.Strings(got)
					if !reflect.DeepEqual(got, c.PredicateReads) {
						t.Fatalf("condition reads %v, want %v", got, c.PredicateReads)
					}
					start := strings.Index(c.Query, "summarize")
					if agg.Start != start || agg.End != len(c.Query) {
						t.Fatalf("authored aggregate span lost alias: %v", agg.Span)
					}
				}
			}
			if c.ID == "predicate-label-not-output" {
				// This neighbor is binder-invalid: a predicate label does not
				// become a summarize output merely because a later project asks
				// for it. Assert inventory independently of the positional dump.
				if len(q.Root.Stages) != 2 {
					t.Fatalf("label visibility stages: %s", plan.Dump(q))
				}
				agg, ok := q.Root.Stages[0].(*plan.Aggregate)
				if !ok || len(agg.Keys) != 1 || agg.Keys[0].Name != "DeviceId" || len(agg.Aggs) != 1 || agg.Aggs[0].Name != "xs" || !reflect.DeepEqual(plan.Reads(agg.Aggs[0].Cond), []string{"category"}) {
					t.Fatalf("predicate label changed aggregate inventory: %s", plan.Dump(q))
				}
				project, ok := q.Root.Stages[1].(*plan.Project)
				if !ok || len(project.Cols) != 1 || project.Cols[0].Name != "ResponseCategory" {
					t.Fatalf("unknown project request changed: %s", plan.Dump(q))
				}
			}
			response, outcome := converter.ConvertWith(converter.Request{Source: plan.KQL, Target: plan.SPL, Query: c.Query}, converter.Total)
			got := predicateAliasPublic{Status: response.Status, Fidelity: string(response.Fidelity), Output: response.Output, Reportable: response.Reportable, Carried: []predicateAliasCarry{}, Notes: []predicateAliasNote{}, Diagnostics: []predicateAliasDiagnostic{}}
			if outcome != nil {
				got.SelfCheck = outcome.SelfCheck
				got.Agreement = string(outcome.Agreement)
				got.Difference = outcome.Difference
			}
			for _, x := range response.Carried {
				got.Carried = append(got.Carried, predicateAliasCarry{x.Reason, x.What, x.Text, x.Lossy})
			}
			for _, x := range response.Notes {
				got.Notes = append(got.Notes, predicateAliasNote{x.Code, x.Message})
			}
			for _, x := range response.Diagnostics {
				got.Diagnostics = append(got.Diagnostics, predicateAliasDiagnostic{x.Severity, x.Code, x.Message})
			}
			if !reflect.DeepEqual(got, c.WantPublic) {
				t.Fatalf("public response:\n%+v\nwant:\n%+v", got, c.WantPublic)
			}
			if err := fmt.Errorf("%s", got.SelfCheck); got.SelfCheck != "" {
				t.Fatal(err)
			}
		})
	}
}

const predicateAliasFrozenFixtures = `[
  {
    "id": "rule-dcountif",
    "query": "T | summarize x=dcountif(v, p=flag)",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate by [] [x=dcount($v) if $flag]\n",
    "want_public": {
      "status": "warning",
      "fidelity": "notes",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| stats dc(eval(if(flag = \"true\", v, null()))) AS x",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [
        {
          "code": "approximate-distinct",
          "message": "The source estimates the distinct count; dc counts it."
        }
      ],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "approximate-distinct",
          "message": "The source estimates the distinct count; dc counts it."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": [
      "flag"
    ]
  },
  {
    "id": "rule-count_distinctif",
    "query": "T | summarize x=count_distinctif(v, p=flag)",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate by [] [x=dcount($v) if $flag]\n",
    "want_public": {
      "status": "success",
      "fidelity": "exact",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| stats dc(eval(if(flag = \"true\", v, null()))) AS x",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": [
      "flag"
    ]
  },
  {
    "id": "rule-sumif",
    "query": "T | summarize x=sumif(v, p=flag)",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate by [] [x=sum($v) if $flag]\n",
    "want_public": {
      "status": "success",
      "fidelity": "exact",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| stats sum(eval(if(flag = \"true\", v, null()))) AS x",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": [
      "flag"
    ]
  },
  {
    "id": "rule-avgif",
    "query": "T | summarize x=avgif(v, p=flag)",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate by [] [x=avg($v) if $flag]\n",
    "want_public": {
      "status": "success",
      "fidelity": "exact",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| stats avg(eval(if(flag = \"true\", v, null()))) AS x",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": [
      "flag"
    ]
  },
  {
    "id": "rule-minif",
    "query": "T | summarize x=minif(v, p=flag)",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate by [] [x=min($v) if $flag]\n",
    "want_public": {
      "status": "success",
      "fidelity": "exact",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| stats min(eval(if(flag = \"true\", v, null()))) AS x",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": [
      "flag"
    ]
  },
  {
    "id": "rule-maxif",
    "query": "T | summarize x=maxif(v, p=flag)",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate by [] [x=max($v) if $flag]\n",
    "want_public": {
      "status": "success",
      "fidelity": "exact",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| stats max(eval(if(flag = \"true\", v, null()))) AS x",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": [
      "flag"
    ]
  },
  {
    "id": "rule-make_set_if",
    "query": "T | summarize x=make_set_if(v, p=flag)",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate by [] [x=values($v) if $flag]\n",
    "want_public": {
      "status": "success",
      "fidelity": "exact",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| stats values(eval(if(flag = \"true\", v, null()))) AS x",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": [
      "flag"
    ]
  },
  {
    "id": "rule-make_list_if",
    "query": "T | summarize x=make_list_if(v, p=flag)",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate by [] [x=list($v) if $flag]\n",
    "want_public": {
      "status": "warning",
      "fidelity": "notes",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| stats list(eval(if(flag = \"true\", v, null()))) AS x",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [
        {
          "code": "result-limit",
          "message": "list keeps at most 100 values."
        }
      ],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "result-limit",
          "message": "list keeps at most 100 values."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": [
      "flag"
    ]
  },
  {
    "id": "rule-anyif",
    "query": "T | summarize x=anyif(v, p=flag)",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate by [] [x=any($v) if $flag]\n",
    "want_public": {
      "status": "warning",
      "fidelity": "notes",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| stats first(eval(if(flag = \"true\", v, null()))) AS x",
      "reportable": false,
      "self_check": "",
      "agreement": "differs",
      "difference": "source: aggregate by [] [x=any($v) if (eq $flag \"true\")]\nresult: sort [$@time desc]",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [
        {
          "code": "not-confirmed",
          "message": "Read back, this result did not compare as the same query as the source. Review it before use."
        }
      ],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "not-confirmed",
          "message": "Read back, this result did not compare as the same query as the source. Review it before use."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": [
      "flag"
    ]
  },
  {
    "id": "rule-take_anyif",
    "query": "T | summarize x=take_anyif(v, p=flag)",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate by [] [x=any($v) if $flag]\n",
    "want_public": {
      "status": "warning",
      "fidelity": "notes",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| stats first(eval(if(flag = \"true\", v, null()))) AS x",
      "reportable": false,
      "self_check": "",
      "agreement": "differs",
      "difference": "source: aggregate by [] [x=any($v) if (eq $flag \"true\")]\nresult: sort [$@time desc]",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [
        {
          "code": "not-confirmed",
          "message": "Read back, this result did not compare as the same query as the source. Review it before use."
        }
      ],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "not-confirmed",
          "message": "Read back, this result did not compare as the same query as the source. Review it before use."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": [
      "flag"
    ]
  },
  {
    "id": "rule-stdevif",
    "query": "T | summarize x=stdevif(v, p=flag)",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate by [] [x=stdev($v) if $flag]\n",
    "want_public": {
      "status": "success",
      "fidelity": "exact",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| stats stdev(eval(if(flag = \"true\", v, null()))) AS x",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": [
      "flag"
    ]
  },
  {
    "id": "rule-varianceif",
    "query": "T | summarize x=varianceif(v, p=flag)",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate by [] [x=variance($v) if $flag]\n",
    "want_public": {
      "status": "success",
      "fidelity": "exact",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| stats var(eval(if(flag = \"true\", v, null()))) AS x",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": [
      "flag"
    ]
  },
  {
    "id": "rule-countif",
    "query": "T | summarize x=countif(p=flag)",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate by [] [x=count() if $flag]\n",
    "want_public": {
      "status": "success",
      "fidelity": "exact",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| stats count(eval(if(flag = \"true\", 1, null()))) AS x",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": [
      "flag"
    ]
  },
  {
    "id": "alias-predicate",
    "query": "T | summarize xs=make_list_if(v, ResponseCategory=category == \"CustomBlockList\") by DeviceId",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate keep-missing by [DeviceId] [xs=list($v) if (eq $category \"CustomBlockList\")]\n",
    "want_public": {
      "status": "warning",
      "fidelity": "notes",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| fillnull value=\"\" DeviceId\n| stats list(eval(if(category = \"CustomBlockList\", v, null()))) AS xs BY DeviceId",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [
        {
          "code": "result-limit",
          "message": "list keeps at most 100 values."
        }
      ],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "result-limit",
          "message": "list keeps at most 100 values."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "predicate-shadowing",
    "query": "T | summarize xs=make_list_if(v, ResponseCategory=category == \"CustomBlockList\"), ys=make_list_if(v, p=ResponseCategory == \"Keep\") by DeviceId",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate keep-missing by [DeviceId] [xs=list($v) if (eq $category \"CustomBlockList\"), ys=list($v) if (eq $ResponseCategory \"Keep\")]\n",
    "want_public": {
      "status": "warning",
      "fidelity": "notes",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| fillnull value=\"\" DeviceId\n| stats list(eval(if(category = \"CustomBlockList\", v, null()))) AS xs, list(eval(if(ResponseCategory = \"Keep\", v, null()))) AS ys BY DeviceId",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [
        {
          "code": "result-limit",
          "message": "list keeps at most 100 values."
        },
        {
          "code": "result-limit",
          "message": "list keeps at most 100 values."
        }
      ],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "result-limit",
          "message": "list keeps at most 100 values."
        },
        {
          "severity": "warning",
          "code": "result-limit",
          "message": "list keeps at most 100 values."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "runtime-boolean-field",
    "query": "T | summarize xs=make_list_if(v, p=flag) by DeviceId",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate keep-missing by [DeviceId] [xs=list($v) if $flag]\n",
    "want_public": {
      "status": "warning",
      "fidelity": "notes",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| fillnull value=\"\" DeviceId\n| stats list(eval(if(flag = \"true\", v, null()))) AS xs BY DeviceId",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [
        {
          "code": "result-limit",
          "message": "list keeps at most 100 values."
        }
      ],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "result-limit",
          "message": "list keeps at most 100 values."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "boolean-returning-call",
    "query": "T | summarize xs=make_list_if(v, p=tobool(flagText)) by DeviceId",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate keep-missing by [DeviceId] [xs=list($v) if tobool($flagText)]\n",
    "want_public": {
      "status": "warning",
      "fidelity": "notes",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| fillnull value=\"\" DeviceId\n| stats list(eval(if(case(match(tostring(flagText), \"(?i)^(true|1)$\"), \"true\", match(tostring(flagText), \"(?i)^(false|0)$\"), \"false\"), v, null()))) AS xs BY DeviceId",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [
        {
          "code": "result-limit",
          "message": "list keeps at most 100 values."
        }
      ],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "result-limit",
          "message": "list keeps at most 100 values."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "scalar-boolean-let",
    "query": "let gate=true; T | summarize xs=make_list_if(v, p=gate) by DeviceId",
    "positive": true,
    "want_dump": "kql\nlet gate = true\nsource named [T] origin source kql \"T\"\naggregate keep-missing by [DeviceId] [xs=list($v) if $gate]\n",
    "want_public": {
      "status": "warning",
      "fidelity": "notes",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| fillnull value=\"\" DeviceId\n| stats list(eval(if(true(), v, null()))) AS xs BY DeviceId",
      "reportable": false,
      "self_check": "",
      "agreement": "differs",
      "difference": "source: aggregate keep-missing by [DeviceId] [xs=list($v) if true]\nresult: sort [$@time desc]",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [
        {
          "code": "result-limit",
          "message": "list keeps at most 100 values."
        },
        {
          "code": "not-confirmed",
          "message": "Read back, this result did not compare as the same query as the source. Review it before use."
        }
      ],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "result-limit",
          "message": "list keeps at most 100 values."
        },
        {
          "severity": "warning",
          "code": "not-confirmed",
          "message": "Read back, this result did not compare as the same query as the source. Review it before use."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "countif-predicate-role",
    "query": "T | summarize n=countif(p=flag) by DeviceId",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate keep-missing by [DeviceId] [n=count() if $flag]\n",
    "want_public": {
      "status": "success",
      "fidelity": "exact",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| fillnull value=\"\" DeviceId\n| stats count(eval(if(flag = \"true\", 1, null()))) AS n BY DeviceId",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "wrapped-predicate-path",
    "query": "T | summarize total=sumif(amount, p=flag) + countif(p=flag) by DeviceId",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate keep-missing by [DeviceId] [_total_1=sum($amount) if $flag, _total_2=count() if $flag]\nextend total=(+ $_total_1 $_total_2)\nproject drop [_total_1, _total_2]\n",
    "want_public": {
      "status": "success",
      "fidelity": "exact",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| fillnull value=\"\" DeviceId\n| stats sum(eval(if(flag = \"true\", amount, null()))) AS _total_1, count(eval(if(flag = \"true\", 1, null()))) AS _total_2 BY DeviceId\n| eval total=_total_1 + _total_2\n| fields - _total_1 _total_2",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "wrapped-authored-output-collision",
    "query": "T | summarize _total_1=sumif(amount, p=flag), total=sumif(amount, p=flag) + countif(p=flag) by DeviceId",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate keep-missing by [DeviceId] [_total_1=sum($amount) if $flag, _total_1_2=sum($amount) if $flag, _total_2=count() if $flag]\nextend total=(+ $_total_1_2 $_total_2)\nproject drop [_total_1_2, _total_2]\n",
    "want_public": {
      "status": "warning",
      "fidelity": "notes",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| fillnull value=\"\" DeviceId\n| stats sum(eval(if(flag = \"true\", amount, null()))) AS _total_1, count(eval(if(flag = \"true\", 1, null()))) AS _total_2 BY DeviceId\n| eval _total_1_2=_total_1\n| eval total=_total_1_2 + _total_2\n| fields - _total_1_2 _total_2",
      "reportable": false,
      "self_check": "",
      "agreement": "differs",
      "difference": "source: aggregate keep-missing by [DeviceId] [_total_1=sum($amount) if (eq $flag \"true\"), _total_1_2=sum($amount) if (eq $flag \"true\"), _total_2=count() if (eq $flag \"true\")]\nresult: aggregate keep-missing by [DeviceId] [_total_1=sum($amount) if (eq $flag \"true\"), _total_2=count() if (eq $flag \"true\")]",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [
        {
          "code": "not-confirmed",
          "message": "Read back, this result did not compare as the same query as the source. Review it before use."
        }
      ],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "not-confirmed",
          "message": "Read back, this result did not compare as the same query as the source. Review it before use."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "original-669dd84258b4",
    "query": "// ============================================================================\n// ExploitGuard & SmartScreen Network Protection Detection\n// Author: KillBillKill98\n// Last Updated: 2025-09-18\n// ============================================================================\n// Tactic(s): Defense Evasion (TA0005), Command & Control (TA0011)\n// Technique(s): Network Protection / Web Filtering (T1562.004), Malicious URL Blocking\n// Description & Rationale:\n//  - Detects network traffic blocked by ExploitGuard Network Protection or SmartScreen\n//  - Categorizes detections by type: IoC URL, Web Content Filtering, Malicious / Command & Control, CASB policy\n//  - Summarizes events per device and counts occurrences for each detection category\n// ============================================================================\n\nDeviceEvents\n| where Timestamp > ago(7d)\n| where ActionType == \"ExploitGuardNetworkProtectionBlocked\"\n| extend ParsedFields=parse_json(AdditionalFields)\n| summarize MDE_IoC = make_list_if(strcat(format_datetime(Timestamp,'yyyy-M-dd H:mm:ss'), \" : \", RemoteUrl), ResponseCategory=tostring(ParsedFields.ResponseCategory) == \"CustomBlockList\"), \nMDE_WCF = make_list_if(strcat(format_datetime(Timestamp,'yyyy-M-dd H:mm:ss'), \" : \", RemoteUrl), ResponseCategory=tostring(ParsedFields.ResponseCategory) == \"CustomPolicy\"),\nMDE_NP = make_list_if(strcat(format_datetime(Timestamp,'yyyy-M-dd H:mm:ss'), \" : \", ParsedFields.ResponseCategory, \" : \", RemoteUrl), ResponseCategory=tostring(ParsedFields.ResponseCategory) in (\"CmdCtrl\", \"Malicious\")),\nMDA_CASB = make_list_if(strcat(format_datetime(Timestamp,'yyyy-M-dd H:mm:ss'), \" : \", RemoteUrl), ResponseCategory=tostring(ParsedFields.ResponseCategory) == \"CasbPolicy\") by DeviceId, DeviceName\n| extend MDE_IoC_case = array_length(MDE_IoC)\n| extend MDE_WCF_case = array_length(MDE_WCF)\n| extend MDE_NP_case = array_length(MDE_NP)\n| extend MDA_CASB_case = array_length(MDA_CASB)\n\n| project DeviceId, DeviceName, MDE_IoC_case, MDE_NP_case, MDE_WCF_case, MDA_CASB_case,  MDE_IoC, MDE_NP, MDE_WCF,  MDA_CASB\n",
    "positive": true,
    "want_dump": "kql\nblock comment kql \" ============================================================================\"\nblock comment kql \" ExploitGuard & SmartScreen Network Protection Detection\"\nblock comment kql \" Author: KillBillKill98\"\nblock comment kql \" Last Updated: 2025-09-18\"\nblock comment kql \" ============================================================================\"\nblock comment kql \" Tactic(s): Defense Evasion (TA0005), Command & Control (TA0011)\"\nblock comment kql \" Technique(s): Network Protection / Web Filtering (T1562.004), Malicious URL Blocking\"\nblock comment kql \" Description & Rationale:\"\nblock comment kql \"  - Detects network traffic blocked by ExploitGuard Network Protection or SmartScreen\"\nblock comment kql \"  - Categorizes detections by type: IoC URL, Web Content Filtering, Malicious / Command & Control, CASB policy\"\nblock comment kql \"  - Summarizes events per device and counts occurrences for each detection category\"\nblock comment kql \" ============================================================================\"\nsource named [DeviceEvents] origin source kql \"DeviceEvents\"\nfilter (gt $@time ago(span(7d)))\nfilter (eq $ActionType \"ExploitGuardNetworkProtectionBlocked\")\nextend ParsedFields=parse_json($AdditionalFields)\naggregate keep-missing by [DeviceId, DeviceName] [MDE_IoC=list(concat(?kql:format_datetime($@time \"yyyy-M-dd H:mm:ss\") \" : \" $RemoteUrl)) if (eq tostring((index $ParsedFields \"ResponseCategory\")) \"CustomBlockList\"), MDE_WCF=list(concat(?kql:format_datetime($@time \"yyyy-M-dd H:mm:ss\") \" : \" $RemoteUrl)) if (eq tostring((index $ParsedFields \"ResponseCategory\")) \"CustomPolicy\"), MDE_NP=list(concat(?kql:format_datetime($@time \"yyyy-M-dd H:mm:ss\") \" : \" (index $ParsedFields \"ResponseCategory\") \" : \" $RemoteUrl)) if (in tostring((index $ParsedFields \"ResponseCategory\")) [\"CmdCtrl\" \"Malicious\"]), MDA_CASB=list(concat(?kql:format_datetime($@time \"yyyy-M-dd H:mm:ss\") \" : \" $RemoteUrl)) if (eq tostring((index $ParsedFields \"ResponseCategory\")) \"CasbPolicy\")]\nextend MDE_IoC_case=array_len($MDE_IoC)\nextend MDE_WCF_case=array_len($MDE_WCF)\nextend MDE_NP_case=array_len($MDE_NP)\nextend MDA_CASB_case=array_len($MDA_CASB)\nproject keep [DeviceId, DeviceName, MDE_IoC_case, MDE_NP_case, MDE_WCF_case, MDA_CASB_case, MDE_IoC, MDE_NP, MDE_WCF, MDA_CASB]\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (fn:format_datetime). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060 ============================================================================\u0060\u0060\u0060\n\u0060\u0060\u0060 ExploitGuard & SmartScreen Network Protection Detection\u0060\u0060\u0060\n\u0060\u0060\u0060 Author: KillBillKill98\u0060\u0060\u0060\n\u0060\u0060\u0060 Last Updated: 2025-09-18\u0060\u0060\u0060\n\u0060\u0060\u0060 ============================================================================\u0060\u0060\u0060\n\u0060\u0060\u0060 Tactic(s): Defense Evasion (TA0005), Command & Control (TA0011)\u0060\u0060\u0060\n\u0060\u0060\u0060 Technique(s): Network Protection / Web Filtering (T1562.004), Malicious URL Blocking\u0060\u0060\u0060\n\u0060\u0060\u0060 Description & Rationale:\u0060\u0060\u0060\n\u0060\u0060\u0060  - Detects network traffic blocked by ExploitGuard Network Protection or SmartScreen\u0060\u0060\u0060\n\u0060\u0060\u0060  - Categorizes detections by type: IoC URL, Web Content Filtering, Malicious / Command & Control, CASB policy\u0060\u0060\u0060\n\u0060\u0060\u0060  - Summarizes events per device and counts occurrences for each detection category\u0060\u0060\u0060\n\u0060\u0060\u0060 ============================================================================\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> DeviceEvents\u0060\u0060\u0060\nsearch index=YOUR_INDEX earliest=-7d\n| where ActionType = \"ExploitGuardNetworkProtectionBlocked\"\n| eval ParsedFields=AdditionalFields\n\u0060\u0060\u0060NOT TRANSLATED (kql, not-mapped, fn:format_datetime): no translation rule for this step yet.\n> summarize MDE_IoC = make_list_if(strcat(format_datetime(Timestamp,'yyyy-M-dd H:mm:ss'), \" : \", RemoteUrl), ResponseCategory=tostring(ParsedFields.ResponseCategory) == \"CustomBlockList\"), \n> MDE_WCF = make_list_if(strcat(format_datetime(Timestamp,'yyyy-M-dd H:mm:ss'), \" : \", RemoteUrl), ResponseCategory=tostring(ParsedFields.ResponseCategory) == \"CustomPolicy\"),\n> MDE_NP = make_list_if(strcat(format_datetime(Timestamp,'yyyy-M-dd H:mm:ss'), \" : \", ParsedFields.ResponseCategory, \" : \", RemoteUrl), ResponseCategory=tostring(ParsedFields.ResponseCategory) in (\"CmdCtrl\", \"Malicious\")),\n> MDA_CASB = make_list_if(strcat(format_datetime(Timestamp,'yyyy-M-dd H:mm:ss'), \" : \", RemoteUrl), ResponseCategory=tostring(ParsedFields.ResponseCategory) == \"CasbPolicy\") by DeviceId, DeviceName\u0060\u0060\u0060\n| eval MDE_IoC_case=mvcount(MDE_IoC)\n| eval MDE_WCF_case=mvcount(MDE_WCF)\n| eval MDE_NP_case=mvcount(MDE_NP)\n| eval MDA_CASB_case=mvcount(MDA_CASB)\n| table DeviceId DeviceName MDE_IoC_case MDE_NP_case MDE_WCF_case MDA_CASB_case MDE_IoC MDE_NP MDE_WCF MDA_CASB",
      "reportable": true,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "comment",
          "what": "",
          "text": " ============================================================================",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " ExploitGuard & SmartScreen Network Protection Detection",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Author: KillBillKill98",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Last Updated: 2025-09-18",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " ============================================================================",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Tactic(s): Defense Evasion (TA0005), Command & Control (TA0011)",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Technique(s): Network Protection / Web Filtering (T1562.004), Malicious URL Blocking",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Description & Rationale:",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": "  - Detects network traffic blocked by ExploitGuard Network Protection or SmartScreen",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": "  - Categorizes detections by type: IoC URL, Web Content Filtering, Malicious / Command & Control, CASB policy",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": "  - Summarizes events per device and counts occurrences for each detection category",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " ============================================================================",
          "lossy": false
        },
        {
          "reason": "source",
          "what": "",
          "text": "DeviceEvents",
          "lossy": false
        },
        {
          "reason": "not-mapped",
          "what": "fn:format_datetime",
          "text": "summarize MDE_IoC = make_list_if(strcat(format_datetime(Timestamp,'yyyy-M-dd H:mm:ss'), \" : \", RemoteUrl), ResponseCategory=tostring(ParsedFields.ResponseCategory) == \"CustomBlockList\"), \nMDE_WCF = make_list_if(strcat(format_datetime(Timestamp,'yyyy-M-dd H:mm:ss'), \" : \", RemoteUrl), ResponseCategory=tostring(ParsedFields.ResponseCategory) == \"CustomPolicy\"),\nMDE_NP = make_list_if(strcat(format_datetime(Timestamp,'yyyy-M-dd H:mm:ss'), \" : \", ParsedFields.ResponseCategory, \" : \", RemoteUrl), ResponseCategory=tostring(ParsedFields.ResponseCategory) in (\"CmdCtrl\", \"Malicious\")),\nMDA_CASB = make_list_if(strcat(format_datetime(Timestamp,'yyyy-M-dd H:mm:ss'), \" : \", RemoteUrl), ResponseCategory=tostring(ParsedFields.ResponseCategory) == \"CasbPolicy\") by DeviceId, DeviceName",
          "lossy": true
        }
      ],
      "notes": [
        {
          "code": "function-nuance",
          "message": "SPL keeps JSON as text; json_extract reads its members."
        }
      ],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "function-nuance",
          "message": "SPL keeps JSON as text; json_extract reads its members."
        },
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "numeric-nonbool",
    "query": "T | summarize xs=make_list_if(v, ResponseCategory=0) by DeviceId",
    "positive": false,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\nopaque unreadable kql summarize \"summarize xs=make_list_if(v, ResponseCategory=0) by DeviceId\"\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (summarize). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n\u0060\u0060\u0060NOT TRANSLATED (kql, unreadable, summarize): this part could not be read.\n> summarize xs=make_list_if(v, ResponseCategory=0) by DeviceId\u0060\u0060\u0060",
      "reportable": true,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        },
        {
          "reason": "unreadable",
          "what": "summarize",
          "text": "summarize xs=make_list_if(v, ResponseCategory=0) by DeviceId",
          "lossy": true
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "predicate-label-not-output",
    "query": "T | summarize xs=make_list_if(v, ResponseCategory=category == \"CustomBlockList\") by DeviceId | project ResponseCategory",
    "positive": true,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\naggregate keep-missing by [DeviceId] [xs=list($v) if (eq $category \"CustomBlockList\")]\nproject keep [ResponseCategory]\n",
    "want_public": {
      "status": "warning",
      "fidelity": "notes",
      "output": "\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| fillnull value=\"\" DeviceId\n| stats list(eval(if(category = \"CustomBlockList\", v, null()))) AS xs BY DeviceId\n| table ResponseCategory",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        }
      ],
      "notes": [
        {
          "code": "result-limit",
          "message": "list keeps at most 100 values."
        }
      ],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "result-limit",
          "message": "list keeps at most 100 values."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "first-argument-name",
    "query": "T | summarize make_list_if(renamed=v, category == \"CustomBlockList\") by DeviceId",
    "positive": false,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\nopaque unreadable kql summarize \"summarize make_list_if(renamed=v, category == \\\"CustomBlockList\\\") by DeviceId\"\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (summarize). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n\u0060\u0060\u0060NOT TRANSLATED (kql, unreadable, summarize): this part could not be read.\n> summarize make_list_if(renamed=v, category == \"CustomBlockList\") by DeviceId\u0060\u0060\u0060",
      "reportable": true,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        },
        {
          "reason": "unreadable",
          "what": "summarize",
          "text": "summarize make_list_if(renamed=v, category == \"CustomBlockList\") by DeviceId",
          "lossy": true
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "unknown-function",
    "query": "T | summarize xs=unknown_list_if(v, ResponseCategory=category == \"CustomBlockList\") by DeviceId",
    "positive": false,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\nopaque unreadable kql summarize \"summarize xs=unknown_list_if(v, ResponseCategory=category == \\\"CustomBlockList\\\") by DeviceId\"\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (summarize). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n\u0060\u0060\u0060NOT TRANSLATED (kql, unreadable, summarize): this part could not be read.\n> summarize xs=unknown_list_if(v, ResponseCategory=category == \"CustomBlockList\") by DeviceId\u0060\u0060\u0060",
      "reportable": true,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        },
        {
          "reason": "unreadable",
          "what": "summarize",
          "text": "summarize xs=unknown_list_if(v, ResponseCategory=category == \"CustomBlockList\") by DeviceId",
          "lossy": true
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "wrong-arity",
    "query": "T | summarize xs=make_list_if(v, ResponseCategory=category == \"CustomBlockList\", 1, 2) by DeviceId",
    "positive": false,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\nopaque unreadable kql summarize \"summarize xs=make_list_if(v, ResponseCategory=category == \\\"CustomBlockList\\\", 1, 2) by DeviceId\"\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (summarize). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n\u0060\u0060\u0060NOT TRANSLATED (kql, unreadable, summarize): this part could not be read.\n> summarize xs=make_list_if(v, ResponseCategory=category == \"CustomBlockList\", 1, 2) by DeviceId\u0060\u0060\u0060",
      "reportable": true,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        },
        {
          "reason": "unreadable",
          "what": "summarize",
          "text": "summarize xs=make_list_if(v, ResponseCategory=category == \"CustomBlockList\", 1, 2) by DeviceId",
          "lossy": true
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "string-nonbool",
    "query": "T | summarize xs=make_list_if(v, p=\"yes\") by DeviceId",
    "positive": false,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\nopaque unreadable kql summarize \"summarize xs=make_list_if(v, p=\\\"yes\\\") by DeviceId\"\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (summarize). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n\u0060\u0060\u0060NOT TRANSLATED (kql, unreadable, summarize): this part could not be read.\n> summarize xs=make_list_if(v, p=\"yes\") by DeviceId\u0060\u0060\u0060",
      "reportable": true,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        },
        {
          "reason": "unreadable",
          "what": "summarize",
          "text": "summarize xs=make_list_if(v, p=\"yes\") by DeviceId",
          "lossy": true
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "span-nonbool",
    "query": "T | summarize xs=make_list_if(v, p=1h) by DeviceId",
    "positive": false,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\nopaque unreadable kql summarize \"summarize xs=make_list_if(v, p=1h) by DeviceId\"\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (summarize). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n\u0060\u0060\u0060NOT TRANSLATED (kql, unreadable, summarize): this part could not be read.\n> summarize xs=make_list_if(v, p=1h) by DeviceId\u0060\u0060\u0060",
      "reportable": true,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        },
        {
          "reason": "unreadable",
          "what": "summarize",
          "text": "summarize xs=make_list_if(v, p=1h) by DeviceId",
          "lossy": true
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "ordinary-call-context-exclusion",
    "query": "T | extend xs=make_list_if(v, p=flag)",
    "positive": false,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\nopaque unreadable kql extend \"extend xs=make_list_if(v, p=flag)\"\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (extend). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n\u0060\u0060\u0060NOT TRANSLATED (kql, unreadable, extend): this part could not be read.\n> extend xs=make_list_if(v, p=flag)\u0060\u0060\u0060",
      "reportable": true,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        },
        {
          "reason": "unreadable",
          "what": "extend",
          "text": "extend xs=make_list_if(v, p=flag)",
          "lossy": true
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "legacy-count-alias-exclusion",
    "query": "T | summarize n=count(p=flag) by DeviceId",
    "positive": false,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\nopaque unreadable kql summarize \"summarize n=count(p=flag) by DeviceId\"\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (summarize). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n\u0060\u0060\u0060NOT TRANSLATED (kql, unreadable, summarize): this part could not be read.\n> summarize n=count(p=flag) by DeviceId\u0060\u0060\u0060",
      "reportable": true,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        },
        {
          "reason": "unreadable",
          "what": "summarize",
          "text": "summarize n=count(p=flag) by DeviceId",
          "lossy": true
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "aliased-size",
    "query": "T | summarize x=make_list_if(v, flag, cap=2)",
    "positive": false,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\nopaque unreadable kql summarize \"summarize x=make_list_if(v, flag, cap=2)\"\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (summarize). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n\u0060\u0060\u0060NOT TRANSLATED (kql, unreadable, summarize): this part could not be read.\n> summarize x=make_list_if(v, flag, cap=2)\u0060\u0060\u0060",
      "reportable": true,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        },
        {
          "reason": "unreadable",
          "what": "summarize",
          "text": "summarize x=make_list_if(v, flag, cap=2)",
          "lossy": true
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "aliased-returned-arg",
    "query": "T | summarize x=make_list_if(returned=v, flag)",
    "positive": false,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\nopaque unreadable kql summarize \"summarize x=make_list_if(returned=v, flag)\"\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (summarize). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n\u0060\u0060\u0060NOT TRANSLATED (kql, unreadable, summarize): this part could not be read.\n> summarize x=make_list_if(returned=v, flag)\u0060\u0060\u0060",
      "reportable": true,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        },
        {
          "reason": "unreadable",
          "what": "summarize",
          "text": "summarize x=make_list_if(returned=v, flag)",
          "lossy": true
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "udf-shadow",
    "query": "let make_list_if=(a:string,b:bool){a}; T | summarize x=make_list_if(a=v,b=flag)",
    "positive": false,
    "want_dump": "kql\nlet make_list_if(a:string, b:bool) = {source named [a] origin source kql \"a\"}\nsource named [T] origin source kql \"T\"\nopaque unreadable kql summarize \"summarize x=make_list_if(a=v,b=flag)\"\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (summarize). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060let make_list_if=(a:string,b:bool){a}\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n\u0060\u0060\u0060NOT TRANSLATED (kql, unreadable, summarize): this part could not be read.\n> summarize x=make_list_if(a=v,b=flag)\u0060\u0060\u0060",
      "reportable": true,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "comment",
          "what": "unused-let",
          "text": "let make_list_if=(a:string,b:bool){a}",
          "lossy": false
        },
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        },
        {
          "reason": "unreadable",
          "what": "summarize",
          "text": "summarize x=make_list_if(a=v,b=flag)",
          "lossy": true
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "nested-ordinary-exclusion",
    "query": "T | summarize x=toscalar(T | extend a=make_list_if(v,p=flag) | count)",
    "positive": false,
    "want_dump": "kql\nsource named [T] origin source kql \"T\"\nopaque not-mapped kql summarize \"summarize x=toscalar(T | extend a=make_list_if(v,p=flag) | count)\"\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (summarize). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> T\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n\u0060\u0060\u0060NOT TRANSLATED (kql, not-mapped, summarize): no translation rule for this step yet.\n> summarize x=toscalar(T | extend a=make_list_if(v,p=flag) | count)\u0060\u0060\u0060",
      "reportable": true,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "T",
          "lossy": false
        },
        {
          "reason": "not-mapped",
          "what": "summarize",
          "text": "summarize x=toscalar(T | extend a=make_list_if(v,p=flag) | count)",
          "lossy": true
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "original-5a026fad48ab",
    "query": "// Author: Microsoft Azure\n// Display name: Activity Runs Availability\n// Description: Gives the availability of the Activity Runs.\n// Categories: Azure Resources\n// Resource types: Data factories\n// Topic: Availability\n\nADFActivityRun    \n| where Status != 'InProgress' and Status != 'Queued'\n| where FailureType != 'UserError'\n| summarize availability = 100.00 - (100.00*countif(Status != 'Succeeded') / count())  by bin(TimeGenerated, 1h)), _ResourceId\n| order by TimeGenerated asc\n| render timechart",
    "positive": false,
    "want_dump": "kql\nblock comment kql \" Author: Microsoft Azure\"\nblock comment kql \" Display name: Activity Runs Availability\"\nblock comment kql \" Description: Gives the availability of the Activity Runs.\"\nblock comment kql \" Categories: Azure Resources\"\nblock comment kql \" Resource types: Data factories\"\nblock comment kql \" Topic: Availability\"\nsource named [ADFActivityRun] origin source kql \"ADFActivityRun\"\nfilter (and (not (eq $Status \"InProgress\")) (not (eq $Status \"Queued\")))\nfilter (not (eq $FailureType \"UserError\"))\nopaque unreadable kql summarize \"summarize availability = 100.00 - (100.00*countif(Status != 'Succeeded') / count())  by bin(TimeGenerated, 1h)), _ResourceId\"\nsort [$@time asc nulls-first]\nopaque display kql render \"render timechart\"\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (summarize). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060 Author: Microsoft Azure\u0060\u0060\u0060\n\u0060\u0060\u0060 Display name: Activity Runs Availability\u0060\u0060\u0060\n\u0060\u0060\u0060 Description: Gives the availability of the Activity Runs.\u0060\u0060\u0060\n\u0060\u0060\u0060 Categories: Azure Resources\u0060\u0060\u0060\n\u0060\u0060\u0060 Resource types: Data factories\u0060\u0060\u0060\n\u0060\u0060\u0060 Topic: Availability\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> ADFActivityRun\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| where (isnull(Status) OR Status != \"InProgress\") AND (isnull(Status) OR Status != \"Queued\")\n| where isnull(FailureType) OR FailureType != \"UserError\"\n\u0060\u0060\u0060NOT TRANSLATED (kql, unreadable, summarize): this part could not be read.\n> summarize availability = 100.00 - (100.00*countif(Status != 'Succeeded') / count())  by bin(TimeGenerated, 1h)), _ResourceId\u0060\u0060\u0060\n| sort 0 _time\n\u0060\u0060\u0060DISPLAY ONLY (kql, render): it only changes how results are shown.\n> render timechart\u0060\u0060\u0060",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "comment",
          "what": "",
          "text": " Author: Microsoft Azure",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Display name: Activity Runs Availability",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Description: Gives the availability of the Activity Runs.",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Categories: Azure Resources",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Resource types: Data factories",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Topic: Availability",
          "lossy": false
        },
        {
          "reason": "source",
          "what": "",
          "text": "ADFActivityRun",
          "lossy": false
        },
        {
          "reason": "unreadable",
          "what": "summarize",
          "text": "summarize availability = 100.00 - (100.00*countif(Status != 'Succeeded') / count())  by bin(TimeGenerated, 1h)), _ResourceId",
          "lossy": true
        },
        {
          "reason": "display",
          "what": "render",
          "text": "render timechart",
          "lossy": false
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "original-69fac8df280b",
    "query": "// Define suspicious RDP launch events from email-related temporary directories\nlet SuspiciousRDPLaunch = DeviceProcessEvents\n| where ActionType == \"ProcessCreated\"\n| where FileName =~ \"mstsc.exe\"\n| where CommandLine matches regex @\"(?i)\\\\AppData\\\\Local\\\\Microsoft\\\\Windows\\\\(INetCache|Temporary Internet Files)\\\\Content\\.Outlook\\\\[A-Z0-9]{8}\\\\[^\\\\]{1,255}\\.rdp$\"\n   or CommandLine matches regex @\"(?i)\\\\AppData\\\\Local\\\\Packages\\\\Microsoft\\.Outlook_[a-zA-Z0-9]{1,50}\\\\.{0,120}\\\\[^\\\\]{1,80}\\.rdp$\"\n   or CommandLine matches regex @\"(?i)\\\\AppData\\\\Local\\\\Microsoft\\\\Olk\\\\Attachments\\\\([^\\\\]{1,50}\\\\){0,5}[^\\\\]{1,80}\\.rdp$\"\n| project RDPLaunchTime = Timestamp, DeviceId, DeviceName, InitiatingProcessId = ProcessId, InitiatingProcessCommandLine = CommandLine, InitiatingProcessAccountName = AccountName, InitiatingProcessAccountUpn = AccountUpn, InitiatingProcessFolderPath = FolderPath;\n\n// Define suspicious file creation events by mstsc.exe (indicative of drive redirection)\nlet SuspiciousFileCreationByMstsc = DeviceFileEvents\n| where ActionType == \"FileCreated\"\n| where InitiatingProcessFileName =~ \"mstsc.exe\"\n// Exclude known legitimate RDP temporary file patterns as described in the intelligence\n| where not (\n    (FolderPath contains @\"\\AppData\\Local\\Temp\\\" and FileName matches regex @\"_TS[A-Z0-9]{4}\\.tmp$\")\n    or (FolderPath contains @\"\\AppData\\Local\\Microsoft\\Terminal Server Client\\\")\n)\n| project FileCreationTime = Timestamp, DeviceId, InitiatingProcessId = InitiatingProcessId, CreatedFileName = FileName, CreatedFilePath = FolderPath, InitiatingProcessCommandLine = InitiatingProcessCommandLine, InitiatingProcessAccountName = InitiatingProcessAccountName, InitiatingProcessAccountUpn = InitiatingProcessAccountUpn;\n\n// Join the two event types to find correlated activity supporting the hypothesis\nSuspiciousRDPLaunch\n| join kind=inner (\n    SuspiciousFileCreationByMstsc\n) on DeviceId, InitiatingProcessId\n// Ensure file creation happens within a reasonable time window after the RDP launch\n| where FileCreationTime between (RDPLaunchTime .. RDPLaunchTime + 1h)\n| summarize\n    count() by DeviceName, InitiatingProcessAccountName, InitiatingProcessAccountUpn, RDPLaunchTime, InitiatingProcessCommandLine,\n    make_list(pack(\"FileCreationTime\", FileCreationTime, \"CreatedFileName\", CreatedFileName, \"CreatedFilePath\", CreatedFilePath)) as CreatedFiles\n| order by RDPLaunchTime desc\n| extend HypothesisTested = \"This query investigates the hypothesis that 'Rogue RDP' campaigns are active, by correlating suspicious RDP file execution from email-related temporary directories with subsequent unusual file creation events by mstsc.exe, indicative of malicious drive redirection and potential data exfiltration or staging.\"\n| project-reorder HypothesisTested, DeviceName, InitiatingProcessAccountName, InitiatingProcessAccountUpn, RDPLaunchTime, InitiatingProcessCommandLine, CreatedFiles\n\nunion ProcessCreationEvents, FileCreationEvents\n| extend RuleName = \"Rogue RDP - Suspicious RDP Activity (File Execution & Drive Redirection)\"\n| extend Description = \"Detects suspicious activities associated with 'Rogue RDP' campaigns, including the execution of RDP connection files (.rdp) from email attachment-related temporary directories and the subsequent creation of files by mstsc.exe on the victim's system due to malicious drive redirection. These actions are indicative of an attacker establishing a malicious RDP session to exfiltrate data or establish persistence.\"\n| extend Severity = \"High\"\n| extend Tactics = \"Initial Access, Defense Evasion, Collection, Exfiltration\"\n| extend Techniques = \"T1566.001 (Phishing: Spearphishing Attachment), T1036.003 (Defense Evasion: Rename System Utilities), T1005 (Collection: Data from Local System), T1115 (Collection: Clipboard Data), T1041 (Exfiltration: Exfiltration Over C2 Channel), T1547.001 (Boot or Logon Autostart Execution: Registry Run Keys / Startup Folder), T1574.002 (Hijack Execution Flow: DLL Side-Loading)\"\n| extend Author = \"Chaitanya aka Mr.Alien \"\n| extend Date = \"2025-07-04\"\n| extend References = \"https://cloud.google.com/blog/topics/threat-intelligence/windows-rogue-remote-desktop-protocol\"\n| project-reorder Timestamp, DeviceName, InitiatingProcessFileName, InitiatingProcessCommandLine, TargetFileName, TargetFilePath, DetectionPoint, EventType, RuleName, Description, Severity, Tactics, Techniques, Author, Date, References",
    "positive": false,
    "want_dump": "kql\nblock comment kql \" Define suspicious RDP launch events from email-related temporary directories\"\nblock comment kql \" Define suspicious file creation events by mstsc.exe (indicative of drive redirection)\"\nblock comment kql \" Exclude known legitimate RDP temporary file patterns as described in the intelligence\"\nblock comment kql \" Join the two event types to find correlated activity supporting the hypothesis\"\nblock comment kql \" Ensure file creation happens within a reasonable time window after the RDP launch\"\nblock not-mapped kql statement \"union ProcessCreationEvents, FileCreationEvents\\n| extend RuleName = \\\"Rogue RDP - Suspicious RDP Activity (File Execution & Drive Redirection)\\\"\\n| extend Description = \\\"Detects suspicious activities associated with 'Rogue RDP' campaigns, including the execution of RDP connection files (.rdp) from email attachment-related temporary directories and the subsequent creation of files by mstsc.exe on the victim's system due to malicious drive redirection. These actions are indicative of an attacker establishing a malicious RDP session to exfiltrate data or establish persistence.\\\"\\n| extend Severity = \\\"High\\\"\\n| extend Tactics = \\\"Initial Access, Defense Evasion, Collection, Exfiltration\\\"\\n| extend Techniques = \\\"T1566.001 (Phishing: Spearphishing Attachment), T1036.003 (Defense Evasion: Rename System Utilities), T1005 (Collection: Data from Local System), T1115 (Collection: Clipboard Data), T1041 (Exfiltration: Exfiltration Over C2 Channel), T1547.001 (Boot or Logon Autostart Execution: Registry Run Keys / Startup Folder), T1574.002 (Hijack Execution Flow: DLL Side-Loading)\\\"\\n| extend Author = \\\"Chaitanya aka Mr.Alien \\\"\\n| extend Date = \\\"2025-07-04\\\"\\n| extend References = \\\"https://cloud.google.com/blog/topics/threat-intelligence/windows-rogue-remote-desktop-protocol\\\"\\n| project-reorder Timestamp, DeviceName, InitiatingProcessFileName, InitiatingProcessCommandLine, TargetFileName, TargetFilePath, DetectionPoint, EventType, RuleName, Description, Severity, Tactics, Techniques, Author, Date, References\"\nlet SuspiciousRDPLaunch = {source named [DeviceProcessEvents] origin source kql \"DeviceProcessEvents\" | filter (eq $ActionType \"ProcessCreated\") | filter (eq~ $FileName \"mstsc.exe\") | filter (or (regex $CommandLine \"(?i)\\\\\\\\AppData\\\\\\\\Local\\\\\\\\Microsoft\\\\\\\\Windows\\\\\\\\(INetCache|Temporary Internet Files)\\\\\\\\Content\\\\.Outlook\\\\\\\\[A-Z0-9]{8}\\\\\\\\[^\\\\\\\\]{1,255}\\\\.rdp$\") (regex $CommandLine \"(?i)\\\\\\\\AppData\\\\\\\\Local\\\\\\\\Packages\\\\\\\\Microsoft\\\\.Outlook_[a-zA-Z0-9]{1,50}\\\\\\\\.{0,120}\\\\\\\\[^\\\\\\\\]{1,80}\\\\.rdp$\") (regex $CommandLine \"(?i)\\\\\\\\AppData\\\\\\\\Local\\\\\\\\Microsoft\\\\\\\\Olk\\\\\\\\Attachments\\\\\\\\([^\\\\\\\\]{1,50}\\\\\\\\){0,5}[^\\\\\\\\]{1,80}\\\\.rdp$\")) | project keep [RDPLaunchTime=$@time, DeviceId, DeviceName, InitiatingProcessId=$ProcessId, InitiatingProcessCommandLine=$CommandLine, InitiatingProcessAccountName=$AccountName, InitiatingProcessAccountUpn=$AccountUpn, InitiatingProcessFolderPath=$FolderPath]}\nlet SuspiciousFileCreationByMstsc = {source named [DeviceFileEvents] origin source kql \"DeviceFileEvents\" | filter (eq $ActionType \"FileCreated\") | filter (eq~ $InitiatingProcessFileName \"mstsc.exe\") | filter (and (or (not (contains~ $FolderPath \"\\\\AppData\\\\Local\\\\Temp\\\\\")) (not (regex $FileName \"_TS[A-Z0-9]{4}\\\\.tmp$\"))) (not (contains~ $FolderPath \"\\\\AppData\\\\Local\\\\Microsoft\\\\Terminal Server Client\\\\\"))) | project keep [FileCreationTime=$@time, DeviceId, InitiatingProcessId, CreatedFileName=$FileName, CreatedFilePath=$FolderPath, InitiatingProcessCommandLine, InitiatingProcessAccountName, InitiatingProcessAccountUpn]}\nsource let SuspiciousRDPLaunch origin source kql \"SuspiciousRDPLaunch\"\njoin inner on [DeviceId=DeviceId, InitiatingProcessId=InitiatingProcessId] {source let SuspiciousFileCreationByMstsc origin source kql \"SuspiciousFileCreationByMstsc\"}\nunsorted\nfilter (and (ge $FileCreationTime $RDPLaunchTime) (le $FileCreationTime (+ $RDPLaunchTime span(1h))))\nopaque unreadable kql summarize \"summarize\\n    count() by DeviceName, InitiatingProcessAccountName, InitiatingProcessAccountUpn, RDPLaunchTime, InitiatingProcessCommandLine,\\n    make_list(pack(\\\"FileCreationTime\\\", FileCreationTime, \\\"CreatedFileName\\\", CreatedFileName, \\\"CreatedFilePath\\\", CreatedFilePath)) as CreatedFiles\"\nsort [$RDPLaunchTime desc nulls-last]\nextend HypothesisTested=\"This query investigates the hypothesis that 'Rogue RDP' campaigns are active, by correlating suspicious RDP file execution from email-related temporary directories with subsequent unusual file creation events by mstsc.exe, indicative of malicious drive redirection and potential data exfiltration or staging.\"\nproject reorder [HypothesisTested, DeviceName, InitiatingProcessAccountName, InitiatingProcessAccountUpn, RDPLaunchTime, InitiatingProcessCommandLine, CreatedFiles]\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (summarize). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060 Define suspicious RDP launch events from email-related temporary directories\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql, index=YOUR_INDEX_1): replace the placeholder with your data source.\n> DeviceProcessEvents\u0060\u0060\u0060\nsearch index=YOUR_INDEX_1\n| where ActionType = \"ProcessCreated\"\n| search FileName=\"mstsc.exe\"\n| where match(CommandLine, \"(?i)\\\\\\\\AppData\\\\\\\\Local\\\\\\\\Microsoft\\\\\\\\Windows\\\\\\\\(INetCache|Temporary Internet Files)\\\\\\\\Content\\\\.Outlook\\\\\\\\[A-Z0-9]{8}\\\\\\\\[^\\\\\\\\]{1,255}\\\\.rdp$\") OR match(CommandLine, \"(?i)\\\\\\\\AppData\\\\\\\\Local\\\\\\\\Packages\\\\\\\\Microsoft\\\\.Outlook_[a-zA-Z0-9]{1,50}\\\\\\\\.{0,120}\\\\\\\\[^\\\\\\\\]{1,80}\\\\.rdp$\") OR match(CommandLine, \"(?i)\\\\\\\\AppData\\\\\\\\Local\\\\\\\\Microsoft\\\\\\\\Olk\\\\\\\\Attachments\\\\\\\\([^\\\\\\\\]{1,50}\\\\\\\\){0,5}[^\\\\\\\\]{1,80}\\\\.rdp$\")\n| eval RDPLaunchTime=_time, InitiatingProcessId=ProcessId, InitiatingProcessCommandLine=CommandLine, InitiatingProcessAccountName=AccountName, InitiatingProcessAccountUpn=AccountUpn, InitiatingProcessFolderPath=FolderPath\n| table RDPLaunchTime DeviceId DeviceName InitiatingProcessId InitiatingProcessCommandLine InitiatingProcessAccountName InitiatingProcessAccountUpn InitiatingProcessFolderPath\n\u0060\u0060\u0060 Define suspicious file creation events by mstsc.exe (indicative of drive redirection)\u0060\u0060\u0060\n\u0060\u0060\u0060 Exclude known legitimate RDP temporary file patterns as described in the intelligence\u0060\u0060\u0060\n\u0060\u0060\u0060 Join the two event types to find correlated activity supporting the hypothesis\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql, index=YOUR_INDEX_2): replace the placeholder with your data source.\n> DeviceFileEvents\u0060\u0060\u0060\n| join max=0 DeviceId, InitiatingProcessId [search index=YOUR_INDEX_2 | where ActionType = \"FileCreated\" | search InitiatingProcessFileName=\"mstsc.exe\" | search NOT FolderPath=\"*\\\\AppData\\\\Local\\\\Microsoft\\\\Terminal Server Client\\\\*\" | where isnull(FileName) OR isnull(FolderPath) OR NOT match(FolderPath, \"(?i)(?s)^.*\\\\\\\\AppData\\\\\\\\Local\\\\\\\\Temp\\\\\\\\.*$\") OR NOT match(FileName, \"_TS[A-Z0-9]{4}\\\\.tmp$\") | eval FileCreationTime=_time, CreatedFileName=FileName, CreatedFilePath=FolderPath | table FileCreationTime DeviceId InitiatingProcessId CreatedFileName CreatedFilePath InitiatingProcessCommandLine InitiatingProcessAccountName InitiatingProcessAccountUpn]\n\u0060\u0060\u0060 Ensure file creation happens within a reasonable time window after the RDP launch\u0060\u0060\u0060\n| where FileCreationTime >= RDPLaunchTime AND FileCreationTime <= relative_time(RDPLaunchTime, \"+1h\")\n\u0060\u0060\u0060NOT TRANSLATED (kql, unreadable, summarize): this part could not be read.\n> summarize\n>     count() by DeviceName, InitiatingProcessAccountName, InitiatingProcessAccountUpn, RDPLaunchTime, InitiatingProcessCommandLine,\n>     make_list(pack(\"FileCreationTime\", FileCreationTime, \"CreatedFileName\", CreatedFileName, \"CreatedFilePath\", CreatedFilePath)) as CreatedFiles\u0060\u0060\u0060\n| sort 0 -RDPLaunchTime\n| eval HypothesisTested=\"This query investigates the hypothesis that 'Rogue RDP' campaigns are active, by correlating suspicious RDP file execution from email-related temporary directories with subsequent unusual file creation events by mstsc.exe, indicative of malicious drive redirection and potential data exfiltration or staging.\"\n| table HypothesisTested DeviceName InitiatingProcessAccountName InitiatingProcessAccountUpn RDPLaunchTime InitiatingProcessCommandLine CreatedFiles *\n\n\u0060\u0060\u0060 Exclude known legitimate RDP temporary file patterns as described in the intelligence\u0060\u0060\u0060\n\u0060\u0060\u0060let SuspiciousRDPLaunch = DeviceProcessEvents\n| where ActionType == \"ProcessCreated\"\n| where FileName =~ \"mstsc.exe\"\n| where CommandLine matches regex @\"(?i)\\\\AppData\\\\Local\\\\Microsoft\\\\Windows\\\\(INetCache|Temporary Internet Files)\\\\Content\\.Outlook\\\\[A-Z0-9]{8}\\\\[^\\\\]{1,255}\\.rdp$\"\n   or CommandLine matches regex @\"(?i)\\\\AppData\\\\Local\\\\Packages\\\\Microsoft\\.Outlook_[a-zA-Z0-9]{1,50}\\\\.{0,120}\\\\[^\\\\]{1,80}\\.rdp$\"\n   or CommandLine matches regex @\"(?i)\\\\AppData\\\\Local\\\\Microsoft\\\\Olk\\\\Attachments\\\\([^\\\\]{1,50}\\\\){0,5}[^\\\\]{1,80}\\.rdp$\"\n| project RDPLaunchTime = Timestamp, DeviceId, DeviceName, InitiatingProcessId = ProcessId, InitiatingProcessCommandLine = CommandLine, InitiatingProcessAccountName = AccountName, InitiatingProcessAccountUpn = AccountUpn, InitiatingProcessFolderPath = FolderPath\u0060\u0060\u0060\n\u0060\u0060\u0060let SuspiciousFileCreationByMstsc = DeviceFileEvents\n| where ActionType == \"FileCreated\"\n| where InitiatingProcessFileName =~ \"mstsc.exe\"\n// Exclude known legitimate RDP temporary file patterns as described in the intelligence\n| where not (\n    (FolderPath contains @\"\\AppData\\Local\\Temp\\\" and FileName matches regex @\"_TS[A-Z0-9]{4}\\.tmp$\")\n    or (FolderPath contains @\"\\AppData\\Local\\Microsoft\\Terminal Server Client\\\")\n)\n| project FileCreationTime = Timestamp, DeviceId, InitiatingProcessId = InitiatingProcessId, CreatedFileName = FileName, CreatedFilePath = FolderPath, InitiatingProcessCommandLine = InitiatingProcessCommandLine, InitiatingProcessAccountName = InitiatingProcessAccountName, InitiatingProcessAccountUpn = InitiatingProcessAccountUpn\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql, index=YOUR_INDEX_1): replace the placeholder with your data source.\n> ProcessCreationEvents\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql, index=YOUR_INDEX_2): replace the placeholder with your data source.\n> FileCreationEvents\u0060\u0060\u0060\n| union [search index=YOUR_INDEX_1] [search index=YOUR_INDEX_2]\n| eval RuleName=\"Rogue RDP - Suspicious RDP Activity (File Execution & Drive Redirection)\"\n| eval Description=\"Detects suspicious activities associated with 'Rogue RDP' campaigns, including the execution of RDP connection files (.rdp) from email attachment-related temporary directories and the subsequent creation of files by mstsc.exe on the victim's system due to malicious drive redirection. These actions are indicative of an attacker establishing a malicious RDP session to exfiltrate data or establish persistence.\"\n| eval Severity=\"High\"\n| eval Tactics=\"Initial Access, Defense Evasion, Collection, Exfiltration\"\n| eval Techniques=\"T1566.001 (Phishing: Spearphishing Attachment), T1036.003 (Defense Evasion: Rename System Utilities), T1005 (Collection: Data from Local System), T1115 (Collection: Clipboard Data), T1041 (Exfiltration: Exfiltration Over C2 Channel), T1547.001 (Boot or Logon Autostart Execution: Registry Run Keys / Startup Folder), T1574.002 (Hijack Execution Flow: DLL Side-Loading)\"\n| eval Author=\"Chaitanya aka Mr.Alien \"\n| eval Date=\"2025-07-04\"\n| eval References=\"https://cloud.google.com/blog/topics/threat-intelligence/windows-rogue-remote-desktop-protocol\"\n| table _time DeviceName InitiatingProcessFileName InitiatingProcessCommandLine TargetFileName TargetFilePath DetectionPoint EventType RuleName Description Severity Tactics Techniques Author Date References *",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "comment",
          "what": "",
          "text": " Define suspicious RDP launch events from email-related temporary directories",
          "lossy": false
        },
        {
          "reason": "source",
          "what": "index=YOUR_INDEX_1",
          "text": "DeviceProcessEvents",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Define suspicious file creation events by mstsc.exe (indicative of drive redirection)",
          "lossy": false
        },
        {
          "reason": "source",
          "what": "index=YOUR_INDEX_2",
          "text": "DeviceFileEvents",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Exclude known legitimate RDP temporary file patterns as described in the intelligence",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Join the two event types to find correlated activity supporting the hypothesis",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Ensure file creation happens within a reasonable time window after the RDP launch",
          "lossy": false
        },
        {
          "reason": "unreadable",
          "what": "summarize",
          "text": "summarize\n    count() by DeviceName, InitiatingProcessAccountName, InitiatingProcessAccountUpn, RDPLaunchTime, InitiatingProcessCommandLine,\n    make_list(pack(\"FileCreationTime\", FileCreationTime, \"CreatedFileName\", CreatedFileName, \"CreatedFilePath\", CreatedFilePath)) as CreatedFiles",
          "lossy": true
        },
        {
          "reason": "comment",
          "what": "unused-let",
          "text": "let SuspiciousRDPLaunch = DeviceProcessEvents\n| where ActionType == \"ProcessCreated\"\n| where FileName =~ \"mstsc.exe\"\n| where CommandLine matches regex @\"(?i)\\\\AppData\\\\Local\\\\Microsoft\\\\Windows\\\\(INetCache|Temporary Internet Files)\\\\Content\\.Outlook\\\\[A-Z0-9]{8}\\\\[^\\\\]{1,255}\\.rdp$\"\n   or CommandLine matches regex @\"(?i)\\\\AppData\\\\Local\\\\Packages\\\\Microsoft\\.Outlook_[a-zA-Z0-9]{1,50}\\\\.{0,120}\\\\[^\\\\]{1,80}\\.rdp$\"\n   or CommandLine matches regex @\"(?i)\\\\AppData\\\\Local\\\\Microsoft\\\\Olk\\\\Attachments\\\\([^\\\\]{1,50}\\\\){0,5}[^\\\\]{1,80}\\.rdp$\"\n| project RDPLaunchTime = Timestamp, DeviceId, DeviceName, InitiatingProcessId = ProcessId, InitiatingProcessCommandLine = CommandLine, InitiatingProcessAccountName = AccountName, InitiatingProcessAccountUpn = AccountUpn, InitiatingProcessFolderPath = FolderPath",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "unused-let",
          "text": "let SuspiciousFileCreationByMstsc = DeviceFileEvents\n| where ActionType == \"FileCreated\"\n| where InitiatingProcessFileName =~ \"mstsc.exe\"\n// Exclude known legitimate RDP temporary file patterns as described in the intelligence\n| where not (\n    (FolderPath contains @\"\\AppData\\Local\\Temp\\\" and FileName matches regex @\"_TS[A-Z0-9]{4}\\.tmp$\")\n    or (FolderPath contains @\"\\AppData\\Local\\Microsoft\\Terminal Server Client\\\")\n)\n| project FileCreationTime = Timestamp, DeviceId, InitiatingProcessId = InitiatingProcessId, CreatedFileName = FileName, CreatedFilePath = FolderPath, InitiatingProcessCommandLine = InitiatingProcessCommandLine, InitiatingProcessAccountName = InitiatingProcessAccountName, InitiatingProcessAccountUpn = InitiatingProcessAccountUpn",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Exclude known legitimate RDP temporary file patterns as described in the intelligence",
          "lossy": false
        },
        {
          "reason": "source",
          "what": "index=YOUR_INDEX_1",
          "text": "ProcessCreationEvents",
          "lossy": false
        },
        {
          "reason": "source",
          "what": "index=YOUR_INDEX_2",
          "text": "FileCreationEvents",
          "lossy": false
        }
      ],
      "notes": [
        {
          "code": "result-limit",
          "message": "A subsearch of join returns at most 50,000 rows."
        },
        {
          "code": "function-nuance",
          "message": "For a column both sides have, the row holds the right side's value; the query keeps both."
        }
      ],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "result-limit",
          "message": "A subsearch of join returns at most 50,000 rows."
        },
        {
          "severity": "warning",
          "code": "function-nuance",
          "message": "For a column both sides have, the row holds the right side's value; the query keeps both."
        },
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "original-90d34120bec7",
    "query": "// Author: Microsoft Azure\n// Display name: TriggerRuns Availability\n// Description: Gives the availability of the Trigger Runs.\n// Categories: Azure Resources\n// Resource types: Data factories\n// Topic: Availability\n\nADFTriggerRun    \n| where Status != 'Running' and Status != 'Waiting' and Status != 'WaitingOnDependency'\n| where TriggerFailureType != 'UserError'\n| summarize availability = 100.00 - (100.00*countif(Status != 'Succeeded') / count())  by bin(TimeGenerated, 1h)), _ResourceId\n| order by TimeGenerated asc\n| render timechart",
    "positive": false,
    "want_dump": "kql\nblock comment kql \" Author: Microsoft Azure\"\nblock comment kql \" Display name: TriggerRuns Availability\"\nblock comment kql \" Description: Gives the availability of the Trigger Runs.\"\nblock comment kql \" Categories: Azure Resources\"\nblock comment kql \" Resource types: Data factories\"\nblock comment kql \" Topic: Availability\"\nsource named [ADFTriggerRun] origin source kql \"ADFTriggerRun\"\nfilter (and (not (eq $Status \"Running\")) (not (eq $Status \"Waiting\")) (not (eq $Status \"WaitingOnDependency\")))\nfilter (not (eq $TriggerFailureType \"UserError\"))\nopaque unreadable kql summarize \"summarize availability = 100.00 - (100.00*countif(Status != 'Succeeded') / count())  by bin(TimeGenerated, 1h)), _ResourceId\"\nsort [$@time asc nulls-first]\nopaque display kql render \"render timechart\"\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (summarize). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060 Author: Microsoft Azure\u0060\u0060\u0060\n\u0060\u0060\u0060 Display name: TriggerRuns Availability\u0060\u0060\u0060\n\u0060\u0060\u0060 Description: Gives the availability of the Trigger Runs.\u0060\u0060\u0060\n\u0060\u0060\u0060 Categories: Azure Resources\u0060\u0060\u0060\n\u0060\u0060\u0060 Resource types: Data factories\u0060\u0060\u0060\n\u0060\u0060\u0060 Topic: Availability\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> ADFTriggerRun\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| where (isnull(Status) OR Status != \"Running\") AND (isnull(Status) OR Status != \"Waiting\") AND (isnull(Status) OR Status != \"WaitingOnDependency\")\n| where isnull(TriggerFailureType) OR TriggerFailureType != \"UserError\"\n\u0060\u0060\u0060NOT TRANSLATED (kql, unreadable, summarize): this part could not be read.\n> summarize availability = 100.00 - (100.00*countif(Status != 'Succeeded') / count())  by bin(TimeGenerated, 1h)), _ResourceId\u0060\u0060\u0060\n| sort 0 _time\n\u0060\u0060\u0060DISPLAY ONLY (kql, render): it only changes how results are shown.\n> render timechart\u0060\u0060\u0060",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "comment",
          "what": "",
          "text": " Author: Microsoft Azure",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Display name: TriggerRuns Availability",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Description: Gives the availability of the Trigger Runs.",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Categories: Azure Resources",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Resource types: Data factories",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Topic: Availability",
          "lossy": false
        },
        {
          "reason": "source",
          "what": "",
          "text": "ADFTriggerRun",
          "lossy": false
        },
        {
          "reason": "unreadable",
          "what": "summarize",
          "text": "summarize availability = 100.00 - (100.00*countif(Status != 'Succeeded') / count())  by bin(TimeGenerated, 1h)), _ResourceId",
          "lossy": true
        },
        {
          "reason": "display",
          "what": "render",
          "text": "render timechart",
          "lossy": false
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "original-b50a90398131",
    "query": "// Author: Microsoft Azure\n// Display name: PipelineRuns Availability\n// Description: Gives the availability of the Pipeline Runs.\n// Categories: Azure Resources\n// Resource types: Data factories\n// Topic: Availability\n\nADFPipelineRun    \n| where Status != 'InProgress' and Status != 'Queued'\n| where FailureType != 'UserError'\n| summarize availability = 100.00 - (100.00*countif(Status != 'Succeeded') / count())  by bin(TimeGenerated, 1h)), _ResourceId\n| order by TimeGenerated asc\n| render timechart",
    "positive": false,
    "want_dump": "kql\nblock comment kql \" Author: Microsoft Azure\"\nblock comment kql \" Display name: PipelineRuns Availability\"\nblock comment kql \" Description: Gives the availability of the Pipeline Runs.\"\nblock comment kql \" Categories: Azure Resources\"\nblock comment kql \" Resource types: Data factories\"\nblock comment kql \" Topic: Availability\"\nsource named [ADFPipelineRun] origin source kql \"ADFPipelineRun\"\nfilter (and (not (eq $Status \"InProgress\")) (not (eq $Status \"Queued\")))\nfilter (not (eq $FailureType \"UserError\"))\nopaque unreadable kql summarize \"summarize availability = 100.00 - (100.00*countif(Status != 'Succeeded') / count())  by bin(TimeGenerated, 1h)), _ResourceId\"\nsort [$@time asc nulls-first]\nopaque display kql render \"render timechart\"\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (summarize). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060 Author: Microsoft Azure\u0060\u0060\u0060\n\u0060\u0060\u0060 Display name: PipelineRuns Availability\u0060\u0060\u0060\n\u0060\u0060\u0060 Description: Gives the availability of the Pipeline Runs.\u0060\u0060\u0060\n\u0060\u0060\u0060 Categories: Azure Resources\u0060\u0060\u0060\n\u0060\u0060\u0060 Resource types: Data factories\u0060\u0060\u0060\n\u0060\u0060\u0060 Topic: Availability\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> ADFPipelineRun\u0060\u0060\u0060\nsearch index=YOUR_INDEX\n| where (isnull(Status) OR Status != \"InProgress\") AND (isnull(Status) OR Status != \"Queued\")\n| where isnull(FailureType) OR FailureType != \"UserError\"\n\u0060\u0060\u0060NOT TRANSLATED (kql, unreadable, summarize): this part could not be read.\n> summarize availability = 100.00 - (100.00*countif(Status != 'Succeeded') / count())  by bin(TimeGenerated, 1h)), _ResourceId\u0060\u0060\u0060\n| sort 0 _time\n\u0060\u0060\u0060DISPLAY ONLY (kql, render): it only changes how results are shown.\n> render timechart\u0060\u0060\u0060",
      "reportable": false,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "comment",
          "what": "",
          "text": " Author: Microsoft Azure",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Display name: PipelineRuns Availability",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Description: Gives the availability of the Pipeline Runs.",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Categories: Azure Resources",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Resource types: Data factories",
          "lossy": false
        },
        {
          "reason": "comment",
          "what": "",
          "text": " Topic: Availability",
          "lossy": false
        },
        {
          "reason": "source",
          "what": "",
          "text": "ADFPipelineRun",
          "lossy": false
        },
        {
          "reason": "unreadable",
          "what": "summarize",
          "text": "summarize availability = 100.00 - (100.00*countif(Status != 'Succeeded') / count())  by bin(TimeGenerated, 1h)), _ResourceId",
          "lossy": true
        },
        {
          "reason": "display",
          "what": "render",
          "text": "render timechart",
          "lossy": false
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  },
  {
    "id": "original-eea786bb470c",
    "query": "let UPN = \"userupn\";\nlet TimeFrame = ago(30d);\nSigninLogs\n| where TimeGenerated > TimeFrame\n| where UserPrincipalName =~ UPN\n| summarize FirstSeen = min(TimeGenerated = 0), LastObserved = max(TimeGenerated), SuccessfullCount = count(ResultType= 0 ), FailureCount = count(ResultType!=0) by UserPrincipalName, IPAddress, Location, UserAgent, ClientAppUsed, AppDisplayName",
    "positive": false,
    "want_dump": "kql\nlet UPN = \"userupn\"\nlet TimeFrame = ago(span(30d))\nsource named [SigninLogs] origin source kql \"SigninLogs\"\nfilter (gt $@time $TimeFrame)\nfilter (eq~ $UserPrincipalName $UPN)\nopaque unreadable kql summarize \"summarize FirstSeen = min(TimeGenerated = 0), LastObserved = max(TimeGenerated), SuccessfullCount = count(ResultType= 0 ), FailureCount = count(ResultType!=0) by UserPrincipalName, IPAddress, Location, UserAgent, ClientAppUsed, AppDisplayName\"\n",
    "want_public": {
      "status": "partial",
      "fidelity": "partial",
      "output": "\u0060\u0060\u0060PARTIAL TRANSLATION: 1 part is not translated (summarize). Each is kept below in a NOT TRANSLATED comment at its place.\u0060\u0060\u0060\n\u0060\u0060\u0060DATA SOURCE (kql): replace the placeholder with your data source.\n> SigninLogs\u0060\u0060\u0060\nsearch index=YOUR_INDEX earliest=-30d\n| search UserPrincipalName=\"userupn\"\n\u0060\u0060\u0060NOT TRANSLATED (kql, unreadable, summarize): this part could not be read.\n> summarize FirstSeen = min(TimeGenerated = 0), LastObserved = max(TimeGenerated), SuccessfullCount = count(ResultType= 0 ), FailureCount = count(ResultType!=0) by UserPrincipalName, IPAddress, Location, UserAgent, ClientAppUsed, AppDisplayName\u0060\u0060\u0060",
      "reportable": true,
      "self_check": "",
      "agreement": "same",
      "difference": "",
      "carried": [
        {
          "reason": "source",
          "what": "",
          "text": "SigninLogs",
          "lossy": false
        },
        {
          "reason": "unreadable",
          "what": "summarize",
          "text": "summarize FirstSeen = min(TimeGenerated = 0), LastObserved = max(TimeGenerated), SuccessfullCount = count(ResultType= 0 ), FailureCount = count(ResultType!=0) by UserPrincipalName, IPAddress, Location, UserAgent, ClientAppUsed, AppDisplayName",
          "lossy": true
        }
      ],
      "notes": [],
      "diagnostics": [
        {
          "severity": "warning",
          "code": "partial-translation",
          "message": "1 part(s) of the source are not translated. Each is kept as text with its reason."
        },
        {
          "severity": "warning",
          "code": "data-source-mapping",
          "message": "Replace the explicit index placeholder YOUR_INDEX with the matching Splunk index."
        }
      ]
    },
    "predicate_reads": null
  }
]`
