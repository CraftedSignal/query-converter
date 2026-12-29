# Conversion engine

The engine translates readable detection queries between Sigma, Kusto KQL, Splunk SPL, Elastic EQL, classic Falcon FQL and InsightIDR LEQL. Public conversion returns a complete translation or an error without target output. Unsupported source parts retain their text, locations and reasons as error details. Internal translation outcomes keep attempted text and carriers for capability analysis.

- Module: `github.com/craftedsignal/query-converter/engine`, root package `converter`.
- Go version: 1.27.5 (`go.mod`).
- The six CraftedSignal parsers are pinned dependencies in `go.mod` and `go.sum`. Their source is neither modified nor vendored here.
- License: the repository's `LICENSE` file is the GNU Affero General Public License, version 3.

The packages are public on purpose (nothing lives under `internal/`), so that another Go program can import them.

## Pipeline

```
source text → reader → plan → writer → carriers → self-check → read-back comparison → grade → complete output or error
```

1. **Reader** (`lang/<language>`, `Read`) turns the source into a plan (`plan.Query`) in which every part of the text is owned by a node. A part that is not understood becomes a `plan.Opaque` node with its exact text and a reason. The EQL and FQL readers use the pinned parsers' syntax trees, the Sigma reader reads the YAML document, and the KQL, SPL and LEQL readers are the converter's own. KQL local scalar function bodies use owned snapshots of the pinned native syntax tree.
2. **Writer** (`lang/<language>`, `Write`) turns the plan into the target language. It never fails: what it cannot say comes back in `plan.Result.Carried`.
3. **Carriers** (`carry`) put retained parts into the internal attempted text: `//` lines in KQL and EQL, a triple-backtick comment in SPL, `x-untranslated` entries in Sigma. LEQL and FQL have no comment syntax, so `carry.Beside` returns separate text. Internal partial outcomes can have a `PARTIAL TRANSLATION` header; public responses never expose that attempted query.
4. **Self-check.** Every part kept as text must be carried or written back; the target's own reader must read the output completely; every carried part that belongs in the text must be there; writing what was read back must give the same text. `Convert` also asks the pinned parser of the target language to accept the output. A failed check gives no translated text: the whole query is carried (reason `not-mapped`, what `self-check`) and `SelfCheck` names the check.
5. **Read-back comparison** (`translate/agree.go`). The plan read back from the output must be the same query as the source plan without its carried parts. The comment on `compare` lists what counts as the same without a note; every other allowed difference needs the note that declares it. A result that differs gets the note `not-confirmed`.
6. **Grade.**

| Grade | Asserts |
| --- | --- |
| `exact` | Nothing that affects the result is carried, and there is no note. A result that read back as another query is never `exact`. |
| `notes` | Nothing that affects the result is carried; each assumption is named by a note. |
| `partial` | At least one part loses meaning. Public conversion returns an error and no output. |
| `unread` | A native explicit syntax-failure marker or internal reader failure blocks conversion before target writing. Ordinary reader-coverage gaps can be carried. |

The grade is a statement about query text. Nothing here executes a SIEM. Some internal outcomes cannot be compared (no attempted text, or a filter of which only some conditions are written); `Agreement` is then empty. At the public response boundary, any incomplete translation becomes `status: error`, with empty `Output` and `Beside` and no target `Place` ranges. Source-local carrier details and the internal fidelity grade remain available; suppressing output does not close the gap.

### Note codes

From `plan/result.go`. The page and the server do not enumerate them, so a new code needs no change there.

| Code | Meaning |
| --- | --- |
| `missing-values` | Rows in which a field is missing may be kept or dropped differently. |
| `term-match` | A whole-term test was written as a substring test, or the reverse. |
| `case-sensitivity` | The target cannot match the source's letter-case rule here. |
| `regex-dialect` | The target dialect may read the regular expression differently. |
| `row-order` | Which rows a step keeps depends on an order that the query does not fix or that the result does not keep. |
| `result-limit` | The target caps this step. |
| `approximate-distinct` | The distinct count is an estimate in one language and exact in the other. |
| `assignment-order` | Values assigned in one step may see each other differently. |
| `time-format` | A time format or time zone rule differs. |
| `assumed-definition` | A well-known macro or function was read by its published definition. |
| `function-nuance` | A function differs in a named detail. |
| `missing-condition` | Only some conditions of a filter are translated; the whole step is carried beside them. |
| `not-query-text` | Text around the query that is not in the query language was kept as a comment. |
| `not-checked` | The result is larger than the syntax checker's limit. |
| `time-range` | A test on the event time is kept beside the query: set it as the search's time range. |
| `repaired-input` | The reader corrected a character that cannot be meant, such as typographic quotes. |
| `event-text` | A value is read from the event text (`_raw`): replace it with the column that holds that text. |
| `column-name` | The target cannot name an aggregation result as the source does. |
| `flat-lists` | The target has no list inside a list; an inner list is joined in. |
| `result-shape` | Columns or order set at the end of the source are not set; the step is carried as display. |
| `stored-json` | A JSON member is written as the stored event field of that name. |
| `group-count` | The result lists group keys together with their row counts. |
| `group-limit` | The target lists no more than a fixed number of groups. |
| `list-order` | The same rows are listed in another order. |
| `not-confirmed` | The result did not compare as the same query when read back. |
| `sequence-matching` | An event sequence is matched the target's own way, with its own result rows. |

`Convert` adds `invalid-source` when the completeness check finds that the source's own names contradict each other.

### KQL local scalar functions

The native function path supports ordered local scalar declarations, nested calls, lexical captures and literal defaults within its represented expression set. Binding uses exact identifier case and the pinned Kusto built-in inventory. A built-in takes precedence over a same-spelling local function; translating an unsupported built-in remains a coverage gap.

A proven argument-count violation in a supported local scalar declaration, or the verified one-argument `abs` signature, produces `invalid-source` before target writing and before same-language identity output. Unsupported signatures, default expressions and unrelated parser errors do not establish general vendor invalidity.

Native lowering and finalization share a cumulative per-read resource gate: 4,096 expression nodes, 16,384 logical slots and 262,144 work units, plus the reader's existing source-byte, depth and context limits. For a query that expands a native function, finalization also counts ordinary prefix copies in the same gate. Exhaustion produces a resource error with no target output. These limits and source checks do not prove execution equivalence in a SIEM.

### Carried reasons

| Reason | Meaning | Makes the result partial |
| --- | --- | --- |
| `no-equivalent` | The target language cannot say this. | yes |
| `not-mapped` | No rule is written for this yet. Work to do. | yes |
| `unreadable` | A reader-coverage gap that can be carried; explicit syntax failures and internal reader failures block conversion. | yes |
| `resource-limit` | The reader reached a resource or time limit. | Blocks conversion |
| `invalid-source` | A positive native semantic fact establishes invalid source. | Blocks conversion |
| `external` | It needs a definition that is not in the query. | yes |
| `metadata` | Rule metadata. | no |
| `comment` | A comment of the source. | no |
| `source` | The data-source selector; the target gets a placeholder. | no |
| `display` | A step that only changes presentation. | no |
| `no-effect` | A step that changes nothing by its usual definition. | no |
| `time-range` | A time test for a target that takes the time range beside the query. | no |

## Go API

Use `converter.Convert` for a request as the page makes it: it applies the input limits, the completeness check and the same-language rule, and runs the pinned parser of the target language on the output. Use `translate.Translate` for the bare translation.

The examples below are functions of one program that imports:

```go
import (
	"fmt"

	converter "github.com/craftedsignal/query-converter/engine"
	"github.com/craftedsignal/query-converter/engine/carry"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)
```

### `converter.Convert`

```go
response := converter.Convert(converter.Request{
	ID: 1, Source: "spl", Target: "kql",
	Query: "index=windows EventCode=4625 | transaction host maxspan=5m",
})
fmt.Println(response.Status, response.Fidelity, response.Tier, response.Reportable)
fmt.Println(response.Output)
for _, part := range response.Carried {
	fmt.Printf("%s lossy=%t %q\n", part.Reason, part.Lossy, part.Text)
}
for _, d := range response.Diagnostics {
	fmt.Println(d.Severity, d.Code)
}
```

```
error partial 2 true

source lossy=false "index=windows"
no-equivalent lossy=true "transaction host maxspan=5m"
error unsupported-translation
```

`Response` fields:

| Field | Content |
| --- | --- |
| `ID` | The request's `ID`. |
| `Status` | `empty`, `success`, `warning`, `incomplete` (the source is still being typed) or `error` (including unreadable or unsupported conversion). |
| `Output` | The complete translated text; empty for errors. |
| `Diagnostics` | `Severity`, `Code`, `Message`, and `Line` and `Column` where known. Notes are repeated here as warnings. |
| `Reportable` | Whether the report collector may receive this source. |
| `Versions` | Parser versions from the compiled Go dependency metadata. Missing metadata is `unknown`; an unversioned local replacement is `(devel)`. |
| `Fidelity` | `exact`, `notes`, `partial` or `unread`. |
| `Notes` | `Code`, `Message`, and `Start` and `End` as byte offsets into the source. |
| `Carried` | `Language`, `Text`, `Reason`, `What`, `Lossy`, `Why`, `Start`, `End` (source byte offsets) and `Place` (byte range in complete `Output`; always nil for errors). |
| `Beside` | Non-lossy context beside a complete LEQL or FQL translation; empty for errors. |
| `Tier` | 2 for the total translation, 1 where the proven subset answered. |

A request with the same source and target language returns a readable source unchanged with grade `exact`, or `notes` when a readable source has a semantic contradiction. Native syntax failures, internal reader failures and unsupported cross-language conversions return an error and no target output. A readable source that the completeness parser finds contradictory otherwise retains the `invalid-source` warning, is never `exact` and is never reportable. An unsupported-conversion error is reportable only when the independent source-completeness check accepts it; reporting remains explicit and consented.

### `converter.ConvertWith`

`ConvertWith` returns the response and the `translate.Outcome` behind it (nil when the response is not made from one).

| `Engines` value | Which engine answers |
| --- | --- |
| `converter.Total` | The total translation, with the completeness check beside it. This is `Convert`. |
| `converter.ProvenFirst` | The proven subset first, the total translation for what it refuses. |
| `converter.TotalOnly` | The total translation without the completeness check; unsupported-conversion errors are never reportable. |

```go
request := converter.Request{ID: 2, Source: "kql", Target: "spl",
	Query: "SecurityEvent | where EventID == 4625"}
for _, choice := range []converter.Engines{converter.Total, converter.ProvenFirst, converter.TotalOnly} {
	response, outcome := converter.ConvertWith(request, choice)
	fmt.Println(response.Tier, response.Status, response.Fidelity, outcome != nil)
}
```

```
2 success exact true
1 warning exact false
2 success exact true
```

The **proven subset** is a narrower engine that refuses what it cannot prove, and it never returns a partial translation. It is kept to measure one engine against the other. Its refusals and rules do not describe what `Convert` does.

### `converter.CheckCompleteness`

The report collector's gate. It requires a known language, bounded nonempty UTF-8 input, conservative finished-source checks and a source-parser result without errors, an incomplete marker or a known contradiction. It does not say that the query can be translated.

```go
for _, query := range []string{"SecurityEvent | where EventID == 4625", "SecurityEvent | where"} {
	complete, diagnostics := converter.CheckCompleteness("kql", query)
	fmt.Println(complete, len(diagnostics))
	for _, d := range diagnostics {
		fmt.Println(d.Code, d.Message)
	}
}
fmt.Println(converter.SourceByteLimit("kql"))
```

```
true 0
false 1
incomplete-source Source appears unfinished; close quotes/groups and complete the final expression.
131072
```

### `translate.Translate`

`translate.Translate(source, target, query, accepts)` returns an internal `translate.Outcome`, including attempted partial text for analysis. Use `converter.Convert` or `ConvertJSON` for the public complete-output-or-error policy. `accepts` is a `translate.Check`, an independent syntax check of the target language; nil skips it. A check returns `translate.ErrUnchecked` (wrapped) when it cannot judge a text, which adds the note `not-checked`. A text that holds several queries gives one translated query each.

| `Outcome` field | Content |
| --- | --- |
| `Draft` | The source is still being typed. Nothing else is set. |
| `Text` | The translation, with carriers where the language has comments. |
| `Fidelity` | `translate.Exact`, `translate.Notes`, `translate.Partial` or `translate.Unread`. |
| `Notes` | `[]plan.Note`: `Code`, `Message`, `Span`. |
| `Carried` | `[]plan.Carried`: `Lang`, `Text`, `Reason`, `What`, `Span`. |
| `Steps`, `Native` | Steps of the source that affect results, and how many are written natively. |
| `SelfCheck` | `""`, or the name of the failed check. `translate.Explain` turns it into a sentence. |
| `Places` | `Places[i]` is the span in `Text` of the carrier of `Carried[i]`, empty when it is not in the text. |
| `Agreement`, `Difference` | `translate.Same`, `translate.Differs` or `""` (not compared); the first line that differs. |

```go
out := translate.Translate(plan.SPL, plan.KQL, "index=windows EventCode=4625 | stats count by host", nil)
fmt.Println(out.Fidelity, out.Agreement, out.Steps, out.Native)
fmt.Println(out.Text)
fmt.Printf("notes=%d carried=%d places=%v selfcheck=%q difference=%q\n",
	len(out.Notes), len(out.Carried), out.Places, out.SelfCheck, out.Difference)
```

```
exact same 2 2
// DATA SOURCE (spl): replace the placeholder with your data source.
// > index=windows
Source
| where EventCode == 4625
| where isnotempty(host)
| summarize count = count() by host
notes=0 carried=1 places=[{0 87}] selfcheck="" difference=""
```

### `translate.Read`, `translate.Write`, `translate.Agree`, `carry.Beside`, `carry.Explain`

- `translate.Read(lang, text)` returns the `*plan.Query`. A language without a reader, or a reader that fails, gives one opaque step.
- `translate.Write(lang, query)` returns a `plan.Result` (`Text`, `Carried`, `Notes`). `Text` has no partial-translation header, and no self-check or comparison runs.
- `translate.Agree(source, query, target, text, declared...)` compares a text written elsewhere with a query, under the note codes in `declared`. It returns `""` when either side is unfinished, holds several queries or has a part its reader does not read.
- `carry.Beside(target, carried)` returns the carried parts as one text for LEQL and FQL, and `""` for the other targets.
- `carry.Explain(target, reason)` returns the sentence for a reason, or `""`.
- `translate.Languages()` returns the languages that have a reader and a writer.

```go
query := translate.Read(plan.KQL, "SecurityEvent | where EventID == 4625 | summarize count() by Computer")
result := translate.Write(plan.FQL, query)
fmt.Println(result.Text)
fmt.Println(carry.Beside(plan.FQL, result.Carried))
fmt.Println(carry.Explain(plan.FQL, plan.NoEquivalent))

agreement, difference := translate.Agree(plan.SPL, "index=main a=1", plan.KQL, "Source\n| where a == 2")
fmt.Println(agreement)
fmt.Println(difference)
fmt.Println(translate.Languages())
```

```
EventID:4625
DATA SOURCE (kql): replace the placeholder with your data source.
> SecurityEvent
NOT TRANSLATED (kql, no-equivalent, aggregate): FQL has no equivalent for this step.
> summarize count() by Computer
FQL has no equivalent for this step.
differs
source: filter (eq $a 1)
result: filter (eq $a 2)
[eql fql kql leql sigma spl]
```

## Adding or changing a translation

Each language has one package, `lang/<language>`, with `Read(text) *plan.Query` and `Write(*plan.Query) plan.Result`. The table in `translate/languages.go` lists them. [lang/README.md](lang/README.md) holds the rules for readers and writers; `plan/plan.go` is the model and `emit` has shared writer helpers.

- Write the expected result before the code, from the vendor's documentation and independently of what the code prints. Do not change an expectation to match the output. Parse or round-trip success alone is not semantic proof.
- A reader keeps what it does not fully understand as an `Opaque` node. A writer carries what its language cannot say. Neither drops or guesses.
- A writer that writes something that differs from the source must add the note for that difference. The comparison allows a difference only when its note is present.
- The self-check and the read-back comparison are gates: a change must not add self-check failures or read-back differences.
- Measure with the coverage tool.

### Coverage

`cmd/coverage` converts every query of the corpora into the other languages. It reports, per pair, the grades, statuses, native steps, carried parts by reason and kind, note codes, read-back differences, self-check failures, and the share of KQL↔SPL conversions with a lossy part against its 2% bar.

```sh
GOWORK=off go run ./cmd/coverage -corpus kql=queries.jsonl -differences differences.txt
```

Without `-corpus` it reads the `*.jsonl` files (`lang` and `query` per line) in `-corpora`, by default `../docs/superpowers/evidence/corpora`, which git ignores. `-corpus LANG=FILE` accepts a JSON array or one object per line with the text under `query` or `rule`, gzip when the name ends in `.gz`. Other flags: `-source`, `-target`, `-sample`, `-one-target`, `-engine convert|both|total`, `-read-proven`, `-out`, `-results`, `-workers`. `make coverage` in the repository root writes `coverage.json`.

Exit code 1 means a conversion panicked, timed out, failed in the engine or did not pass its self-check. Exit code 2 means it could not measure. A read-back difference or a `not-mapped` part does not change the exit code; read the report.

## WASM bridge

`ConvertJSON(string) string` takes a JSON object with `id`, `source`, `target` and `query` and returns the `Response` as JSON. Unknown fields, trailing JSON, invalid Unicode and oversized input give `status` `error` with the code `invalid-request`. It performs no network, filesystem, persistence or logging I/O. `cmd/wasm` exports it as `globalThis.convertQuery` and sets `globalThis.queryConverterReady = true`.

## Limits

`limits.json` is shared with the frontend and embedded by Go. KQL, SPL, FQL and LEQL source budgets are 128 KiB of UTF-8; EQL and Sigma have 1 MiB (`MaxSourceBytes`). The raw JSON request may occupy 6 MiB + 64 KiB to hold escaped source text. `diagnosticMessageBytes` (1024) is the byte limit of a report diagnostic message: the server enforces it and the page cuts a longer note message on a character boundary and marks the cut. The pinned parsers keep their token, depth and work budgets.

Each call into a pinned parser for the completeness check, the output syntax check or the proven subset gets a five-second context. The FQL parser has input and depth limits instead of a context. The total translation's readers and writers take no context. The hosting worker enforces a 15-second conversion deadline and a 60-second initialization deadline.

## Verification

From the repository root:

```sh
cd engine
GOWORK=off go test -race ./...
GOWORK=off go vet ./...
GOWORK=off go mod verify
cd ..
./scripts/build-wasm.sh
node engine/wasm-smoke.cjs
```

`GOWORK=off` keeps this module independent of the surrounding workspace. The build script writes the ignored files `public/engine.wasm` and `public/wasm_exec.js`, with the runtime copied from the compiling Go toolchain and the locked Binaryen optimizer installed by `npm ci`.

`scripts/run-semantic-corpus.py` exercises the proven subset: it freezes a source snapshot, compiles one native test executable and runs sharded, resumable generated cases with source, executable and oracle digests. The complete corpus has 1,376,256 cases in 21 families; `go test` runs 1,512 of them.
