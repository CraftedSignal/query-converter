# Conversion engine

This module uses the real CraftedSignal parsers pinned by `go.mod` and `go.sum`.
Reported parser versions come from Go's compiled dependency metadata, so module
updates automatically update report provenance in native and WASM builds.
Missing build metadata is reported as `unknown`; a local unversioned replacement
is reported as `(devel)` without disclosing its filesystem path. The engine does
not modify or vendor parser source.

The supported domain is a filter over **present, non-null scalar fields with
matching field types**, composed of positive equality and grouped AND/OR.
Every translation carries a warning about these assumptions and field/data-source
mapping. These checks establish a bounded filter translation; they do not prove
vendor execution equivalence or validate a deployment's schema.

| Source dialect | Accepted filter envelope |
| --- | --- |
| Elastic EQL | `any where ...` or a bare filter; no event category, sequence or pipe |
| Kusto KQL | One plain table followed by WHERE stages; no binding, transform or other stage |
| Splunk SPL | WHERE stages only; SEARCH has different case/wildcard behavior and is refused |
| Falcon FQL, classic | Field filter without free-text search or pipes |
| InsightIDR LEQL | Strict WHERE filter without FROM, loose matching, calculations or result clauses |
| Sigma | One detection document; exact strings require `\|cased`; no timeframe, correlation, global filter or collection |

Strings keep their decoded text and case-sensitive equality. Native Boolean
literals are supported by EQL, KQL, FQL and Sigma; translating them to SPL or LEQL
is refused. Numbers are restricted to base-10 integers within
±9007199254740991. Quoted numbers and Booleans remain strings. Field names must be
plain identifiers or dotted paths. Wildcard/backslash strings targeting Sigma or
FQL and control characters are outside the portable subset.
LEQL strings use a plain single/double quote delimiter absent from the value;
values requiring ambiguous escape forms are refused.

Negation, inequality, null/missing tests, lists, membership, functions, computed
operands, case folding, regex, temporal semantics, aggregations and unsupported
pipeline stages are refused. A parser's incomplete or best-effort projection is
never translated. The target parser must accept the emitted query and recover
the same complete typed Boolean tree before output is returned. Same-language
conversion follows all of these checks.

KQL output uses the placeholder table `Source`. Sigma output uses an empty
`logsource`. Source table/logsource metadata is covered by an explicit additional
mapping warning; the converter does not infer a target schema.

## Native and WASM APIs

Import `github.com/craftedsignal/query-converter/engine` as package `converter`.

```go
response := converter.Convert(converter.Request{
    ID: 1, Source: "eql", Target: "fql",
    Query: `any where EventID == 4625 and LogonType == 3`,
})
// response.Output == "(EventID:4625+LogonType:3)"

complete, diagnostics := converter.CheckCompleteness("eql", query)
```

`CheckCompleteness(source, query) (bool, []Diagnostic)` is the collector's shared
gate. It requires a known language, a bounded nonempty UTF-8 input, conservative
finished-source checks, and an authoritative parser result without errors or an
incomplete marker. It permits source-complete constructs that conversion refuses,
such as a valid KQL `take` stage. Unknown completeness and skipped Sigma file
envelopes remain local. A true result establishes source completeness for this
gate, not conversion support or execution equivalence.

`ConvertJSON(string) string` implements the JSON contract. Requests contain
`id`, `source`, `target`, `query`. Responses contain `id`, `status`, `output`,
`diagnostics`, `reportable`, `versions`. Invalid requests, unknown fields, trailing
JSON and invalid Unicode are rejected. The WASM entrypoint exports
`globalThis.convertQuery` and sets `globalThis.queryConverterReady = true` after
initialization. It performs no network, filesystem, persistence or logging I/O.

Only source-complete, bounded `unsupported` results or target-validation errors
can be reportable. Empty, successful/warning, unknown/incomplete and resource
failures are ineligible. A parser failure is conservatively `incomplete` because
the engine cannot establish that the submitted draft was finished.

## Bounds and verification

Source and emitted output are limited to 16 KiB UTF-8. Raw JSON requests are
limited to 128 KiB. Converter nesting and leaf budgets are 12 and 128; upstream
parser budgets stay enabled. Context-aware parsers share a 1.5 second conversion
deadline. Classic FQL exposes synchronous input/depth limits instead of a context
API. The hosting worker additionally enforces its independent termination
deadline; parser cooperative checks alone are not hard preemption.

From the app root:

```sh
cd engine
GOWORK=off go test -race ./...
GOWORK=off go vet ./...
GOWORK=off go mod verify
cd ..
./scripts/build-wasm.sh
node engine/wasm-smoke.cjs
```

`GOWORK=off` keeps the public modules independent of the surrounding local parser
workspace. The build script emits ignored `public/engine.wasm` and
`public/wasm_exec.js`, with the runtime copied from the exact compiling Go
toolchain. Tests cover independently authored output fixtures, all 36 language
pairs against an authored finite truth function, literal kinds and escaping,
semantic refusal boundaries, incomplete/resource report gates and the real WASM
bridge. These tests do not execute SIEM backends.

With Go 1.27.5, the stripped six-parser WASM measured 31,056,023 bytes raw and
5,203,846 bytes at gzip level 9; the runtime measured 16,992 and 4,352 bytes.
A local Node smoke run initialized in 42 ms and the slowest of 36 example calls
took 135 ms. These measurements exclude network transfer and are not browser
performance guarantees. Production delivery and lazy initialization are owned by
the frontend build.
