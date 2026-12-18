# Conversion engine

This module uses the real CraftedSignal parsers pinned by `go.mod` and `go.sum`.
Parser versions come from compiled Go dependency metadata, so module updates also
update native and WASM report provenance. Missing metadata is `unknown`; an
unversioned local replacement is `(devel)` without its filesystem path. Parser
source is neither modified nor vendored.

Cross-language conversion supports typed scalar equality and inequality, ordered
comparisons, decimal/exponent numbers, field references, AND/OR, independent NOT,
and supported membership lists. Membership becomes an explicit OR of equality
predicates. Strings retain their value and case policy; supported substring,
prefix, suffix and glob patterns use explicit target matching syntax. Arbitrary
regex dialects are refused; the converter recognizes its own small anchored
literal/glob regex grammar. Quoted numbers and Booleans remain strings. Native
Booleans are supported except in LEQL comparisons.

Every cross-language result carries a schema warning. Comparisons require matching
scalar types and logical field mappings. The KQL/SPL/Sigma filter policies below
preserve known scalar null behavior; other backend profiles still require
present/non-null verification. Case rules, numeric range/precision, field naming
and endpoint capabilities need deployment-specific verification. Exact numeric equality checks use normalized coefficient/exponent keys without
expanding powers of ten. SPL receives bounded exact plain-decimal spelling;
its opaque digit-word tokens are never guessed to be scientific numbers.
Preserving numeric text and reparsing it is not proof
of backend arithmetic precision. These tests do not execute SIEMs.

| Dialect | Cross-language envelope and stages |
| --- | --- |
| Elastic EQL | Event filter; a named category maps explicitly to logical field `event.category`. The target profile is modern Elasticsearch EQL: no field-to-field comparison, sort or filter pipe. Legacy source pipes can be represented in other targets; parser acceptance does not certify modern service support. Sequences/correlation and opaque/computed value expressions remain unimplemented. |
| Kusto KQL | Plain sources, branch UNION, ordered WHERE, TAKE/LIMIT, SORT/ORDER BY, PROJECT/project-away, typed EXTEND and project-rename, count and numeric aggregates. Literal scalar bindings and complete linear tabular `let` invocation graphs preserve lexical identity and evaluation order. Supported explicit inner/leftouter joins retain row multiplicity and duplicate key columns. Unowned branch bindings, unmodeled options and native functions are refused. |
| Splunk SPL | Finite initial index scopes support grouped AND/OR/NOT, equality/inequality, membership and source-local predicates. Source selection scans each canonical physical index once; explicit UNION retains duplicate rows. SEARCH/WHERE retain their matching context and stage order. Typed EVAL, RENAME, numeric STATS, HEAD, SORT, TABLE and supported UNION/APPEND/JOIN branches translate to KQL. Opaque scalar/search expressions and unmodeled command/options are refused. |
| Falcon FQL, classic | Numeric/Boolean comparisons and documented singleton bracketed exact strings. Scalar text matching, tokenization, wildcards, multivalue brackets, free-text searches and pipes depend on endpoint semantics and are refused across languages. |
| InsightIDR LEQL | Strict WHERE filters and explicit SELECT keys/aliases. WHERE reads input keys before selection; pure field copies and closed projections can be lowered after proving their dependencies. LIMIT remains native-only because this adapter has no explicit source sort. FROM, loose matching, calculations and other result clauses are unimplemented. |
| Sigma | One detection document with typed comparisons, field references, case-aware string patterns and explicit null tests. Timeframes, correlation, processing modifiers and collection/global-filter envelopes are refused. |

LEQL dotted input keys can address nested values, including quoted SELECT keys.
They need an explicit field mapping before being translated as flat target
columns. Quoting alone does not prove that mapping.

KQL rejects repeated `let` declarations in the same scope. The pinned parser can
accept this syntax, so the cross-language and report-completeness gates also
check native lexer statement boundaries and reject duplicate root declarations.
This does not treat nested local bindings as root duplicates or select a
fictional "latest" value for an invalid source query.
Closed projections and explicitly removed columns also constrain later KQL
reads. A provably absent input is a source error; an unknown external schema is
not treated as proof that a field is missing.

Only consecutive filter stages are combined in ordered pipelines. LEQL SELECT
can absorb pure copies/projections only after proving each filter's original
input-key dependency; filters never move across a limit or sort.
Cross-language row limits that can select between rows require an explicit prior sort:
implicit ordering differs between systems. Mapped sort keys must define the same
total order, including unique tiebreakers where needed; accepted limits carry a
specific warning about this deployment assumption. LEQL limits have no explicit
sort in this adapter and therefore remain native-only. SPL's terminal `d`/`desc` reverses each authored sort direction. Its default/nonzero SORT truncation becomes a separate
explicit row limit. KQL's default sort direction is descending. Native/default
and explicit FIRST/LAST null placement is retained per key. SPL places missing
keys last; a uniform nulls-first order uses opposite sort directions followed by
`reverse`, preserving every event field. Mixed nullable-key policies use temporary
numeric ranks only after a projection/aggregation proves the entire input schema,
so helper columns cannot overwrite unmentioned event fields. A prior proof that
a key is non-null makes its null placement immaterial. Cross-language
sort/projection adds a warning to verify matching scalar types, target coercion,
collation, nonfinite numeric values and output fields.
Targets without the corresponding pipeline feature are refused.
Zero-row limits preserve an empty rowset without an ordering assumption; later
aggregates still run on that empty input. They add no row-selection warning.
An ordered stage walk also proves nonselecting positive cuts: a prior zero limit
stays empty through row-preserving stages, and a global aggregate has at most one
row. A cut retaining every possible input row adds no ordering requirement or
selection warning. UNION and joins discard this simple bound until a combined
cardinality proof is available; an earlier selecting cut still needs its sort.
SPL TABLE projection additionally requires the deployment's `truncate_report=0`
profile (the documented default); configured report truncation is an external
execution policy, not represented by the query text.

Explicit EQL/Sigma null tests and KQL/SPL `isnull`/`isnotnull` can translate to
supported null-test syntax. KQL scalar equality/inequality, SPL WHERE, SPL SEARCH
and Sigma event matches retain separate null truth policies. The compiler tracks
true and false conditions through AND/OR/NOT, and emits explicit null guards
where the target differs. For example KQL `x != 1` becomes SPL
`(isnull(x) OR x != 1)`, while SPL WHERE `NOT(x=1)` becomes KQL
`(not(isnull(x)) and not(x == 1))`. A bounded Boolean decision proof verifies the
reparsed target's acceptance function including nulls. EQL/FQL/LEQL backend null
profiles are not fully established by these checks. Scalar null-literal
comparisons remain unimplemented; equality to null is not interchangeable with
`isnull`. Presence remains distinct from non-nullness.

SPL WHERE numeric `IN` and `in(...)` predicates retain signed numeric members
inside grouped Boolean expressions, including negation, field comparisons and
null tests. Each predicate must belong to its complete original filter stage;
multiple WHERE stages and UNION branches keep their separate input scopes.
Mixed-type members and unmodeled membership arguments remain capability gaps.

SPL intrinsic `index` reads use the original canonical physical source name,
materialized per source before its dependent stages. Sequential overwrites,
removed fields, branch multiplicity and leading-zero identities remain distinct.
An index name does not prove intrinsic `sourcetype` or an implicit search context.
KQL string columns cannot represent a missing string separately from `""`.
For supported adjacent UNION filters, the compiler distributes the filter after
each complete input pipeline and specializes proved missing/non-null values using
SPL's true/false/unknown rules. Affected string cells can remain observable when
those filters prove every input missing that field empty and the surviving values
nonnull strings. Otherwise a closed projection must remove them before another
observable read. SPL grouping's null-key rejection can supply the same input
filter proof while the aggregate remains after the combined inputs.
Unobserved overwritten or dropped values
need no substitution. Exposed nullable strings require an explicit schema profile;
`isempty` is never substituted for source `isnull`.
Known literal/computed scalar types survive branch witnesses. A missing or unknown
branch cannot authorize an incompatible KQL predicate or string-to-numeric
aggregate coercion. Native valid SPL remains valid even when that target policy
has not been represented.

SPL SEARCH treats only `*` as a wildcard; `?` is literal. SEARCH membership items
retain that wildcard/case policy individually. CIDR operands denote network
membership and are refused until an explicit target mapping is available. SEARCH
wildcard/backslash forms and backslash-bearing SPL LIKE patterns are refused;
ordinary LIKE `%`/`_` patterns are supported. These SEARCH rules do not apply to
SPL WHERE literal comparisons. EQL pattern lists retain each string pattern and
apply NOT to the complete OR group. Dynamic field-valued substring patterns are
refused rather than treated as literal field names.

SEARCH coverage checks the original public lexer tokens and complete owned
LHS/RHS atoms against the lowered Boolean scope, including reconstructed branch
pipelines. Time bounds or other source policies omitted by native extraction
cannot disappear from a result; they require explicit semantic lowering. Quoted
payloads retain their text, and proved inline comments act as lexical whitespace.

The pinned KQL public model distinguishes parser-derived same-field OR operand
lists by empty `RHS.Source`; authored list operands retain their source spelling.
Tests check valid derived regex lists and refusal of invalid authored scalar regex
lists. Recheck this provenance guarantee when updating that parser dependency.

Field names use native target quoting where the pinned public typed models allow
verification. Opaque EQL quoted-field predicates, computed operands and unsupported
identifier forms are refused. Control characters require native string/matching
syntax and are refused across languages. LEQL strings use a delimiter absent from
the value; ambiguous escapes are refused. FQL exact string output uses the
[documented singleton bracket syntax](https://developer.crowdstrike.com/api-reference/falcon-query-language/).
Supported FQL properties/operators still vary by API collection.

SPL output is a standalone query beginning `search index=YOUR_INDEX`; replace the
explicit placeholder with the matching index. KQL output uses table `Source` and
Sigma output has an empty `logsource`. Warnings name the source scope and explain
the actual target mapping. Source names are never invented as target indexes.
Later SPL index SEARCH stages are refused rather than moved ahead of a limit.

Physical sources use their dialect's dataset identity. KQL bracket-quoted table
names preserve literal dots, spaces, dashes, Unicode and numeric spelling,
including physical roots inside supported LET invocations. Complete native
source tokens and decoded names must agree; database/cluster qualification and
computed source functions still require a richer source model. Source-name rules
follow [Kusto entity names](https://learn.microsoft.com/en-us/kusto/query/schema-entities/entity-names).
SPL `index=001` retains the physical name `001`; `alpha` and `ALPHA` reuse one
mapping. Repeated aliases in an index OR select a dataset once, while explicit
UNION occurrences retain their duplicate rows.

Multi-source conversion is available between KQL and SPL. Leading/infix unions
and branch-local streaming filters and computations retain independent pipeline
ownership. Repeated sources retain bag semantics and reuse one physical mapping.
SPL initial SEARCH is specialized once per named physical index, preserving its
OR-before-AND precedence and each source's residual event predicate. Intersections
and bounded NOT/inequality need no positive-only restriction. Overlapping OR arms
never duplicate a source event. A contradictory source scope becomes an owned
empty input before the common pipeline, so a later global count still returns
zero. An outside-all-named-indices proof must be strictly false: unbounded negative
scopes and index patterns require a source-universe mapping. Common sort/limit
stages remain after the source union, and original atoms are validated before
any source branch can be eliminated.
Native SPL UNION avoids APPEND's caps for distributable streaming branches.
Nonstreaming APPEND/JOIN inputs require a proven result bound within the native
50,000-row cap. Joins additionally require explicit supported kind, known input
schemas and unambiguous collision handling; SPL uses `max=0` to preserve multiple
right-side matches. KQL duplicate right key columns are copied explicitly, while
SPL merged keys become an explicit KQL drop. Unknown caps, options, collisions or
join policies are refused. Other target dialects cannot encode these tabular
plans through the current adapters.
For Sigma/EQL/FQL/LEQL targets, pure filter/UNION plans lower into a native source-discriminator predicate with an explicit existing field placeholder and a distinct value placeholder for each physical source. This is a deployment contract: every mapped event needs that non-null scalar string field, disjoint source identities, identical complete input/output field schemas and presence, and matching null/empty-string conventions. The lowering does not add fields or implement KQL heterogeneous outer-union default filling/type suffixes. Existing per-leaf native target restrictions still apply. A shared bounded acceptance proof permits repeated-source branches only when their matches are disjoint, preserving bag multiplicity. Non-filter tabular stages are never discarded. Expanded literal/field bytes are checked against the native target budget before building repeated output.

KQL outer UNION creates separate type-suffixed columns when branches supply
different types under one name, whereas SPL combines those values. Proven
incompatible scalar output types, including KQL long versus real, require an
explicit type/schema mapping before cross-language output can be emitted.

Computed expressions use a typed AST rather than pasted source syntax. Numeric
operators and supported scalar functions retain stage binding order; KQL
simultaneous assignments are ordered safely before sequential SPL EVAL. Cyclic
assignments retain their shared input snapshot through a complete classic SPL
`json_array` / `json_extract` region, restoring the original holder field
last without introducing a temporary event column. This lowering requires proved
non-null scalar strings or exact integers within ±(2^53−1), including numeric
intermediates, and a deployment supporting both JSON functions. Previously emitted object/exact-key regions remain recognized. Complete owned
regions recover simultaneous KQL assignments across supported linear, union and
join plans; unrelated JSON expressions retain their explicit capability boundary.
String
overloads, classic SPL Boolean result restrictions and function signatures are
validated separately from parser acceptance. Numeric sum/average carry explicit
empty/all-null policies. Runtime numeric ranges, floating-point precision and
SPL rounding behavior still require a matching execution profile.
SPL may write one destination repeatedly in the same EVAL; every sequential write
is retained as a separate KQL EXTEND. Duplicate simultaneous KQL destinations
remain invalid.
KQL WHERE predicates use their native stage identities, including literal Boolean
predicates. An unmodeled scalar predicate remains an explicit capability failure;
it cannot disappear after a limit or aggregate, even in a dead Boolean arm.

Tabular `let` lowering follows complete parser-owned invocation bodies, lexical
declaration/environment IDs and input/output scope edges. Each reached occurrence
is lowered independently; a binding is never implicitly materialized or memoized.
Unused declarations do not add datasets. Unowned branch invocations, unresolved
scalar calculations and explicit materialization remain further implementation
work. Structured property/index access is retained separately from flat quoted
column names and requires an explicit structured schema mapping across languages.

A parser's incomplete or best-effort projection is never translated. Emitted
output must fit the target's native budget, reparse completely, and recover the
same typed predicates and ordered stages, including its selector envelope.
Same-language requests instead preserve the exact source once the source parser
and conservative completeness gate confirm it, including native constructs that
cross-language conversion cannot represent.

## Native and WASM APIs

Import `github.com/craftedsignal/query-converter/engine` as package `converter`.

```go
response := converter.Convert(converter.Request{
    ID: 1, Source: "kql", Target: "spl",
    Query: `SecurityEvent | where EventID >= 4625 | sort by record_id asc | take 7`,
})
// response.Output == "search index=YOUR_INDEX | where EventID >= 4625 | sort 0 -record_id | reverse | head 7"

complete, diagnostics := converter.CheckCompleteness("kql", query)
inputLimit := converter.SourceByteLimit("kql") // 131072 bytes
```

`CheckCompleteness(source, query) (bool, []Diagnostic)` is the collector's shared
gate. It requires a known language, bounded nonempty UTF-8 input, conservative
finished-source checks and an authoritative parser result without errors or an
incomplete marker. Source-complete unsupported constructs, such as a valid KQL
SUMMARIZE, remain reportable. Unknown completeness and skipped Sigma file
envelopes remain local. Completeness does not establish backend validity or
conversion support.

`ConvertJSON(string) string` accepts `id`, `source`, `target`, `query` and returns
`id`, `status`, `output`, `diagnostics`, `reportable`, `versions`. Invalid requests,
unknown fields, trailing JSON and invalid Unicode are rejected. The WASM entrypoint
exports `globalThis.convertQuery` and sets `globalThis.queryConverterReady = true`.
It performs no network, filesystem, persistence or logging I/O.

Only complete, bounded `unsupported` results or target-validation errors can be
reportable. Empty, successful/warning, unknown/incomplete and resource failures
are ineligible. A parser failure is conservatively incomplete.

## Bounds and verification

`limits.json` is shared with the frontend and embedded by Go. KQL, SPL, FQL and
LEQL input/output budgets are 128 KiB UTF-8; EQL and Sigma have 1 MiB. The global
`MaxSourceBytes` is 1 MiB. Raw JSON may occupy 6 MiB + 64 KiB to accommodate escaped
source text. Upstream token, depth, work and output budgets stay enabled; there
are no extra converter depth/leaf limits. Large literals can exhaust native work
budgets before reaching their byte cap.

Each source/target parse gets its own five-second context. FQL exposes synchronous
input/depth limits instead of a context API. The hosting worker enforces a separate
15-second conversion deadline and 60-second initialization deadline. Cooperative
parser cancellation alone is not hard preemption.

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

`GOWORK=off` keeps this public module independent of the surrounding workspace.
The build script emits ignored `public/engine.wasm` and `public/wasm_exec.js`, with
the runtime copied from the compiling Go toolchain and the locked Binaryen
optimizer installed by `npm ci`. Tests include independent
concrete outputs, all 36 language pairs over an authored finite equality truth
function, 672 rich operator truth assignments, ordered pipeline expectations,
null/presence distinctions, literal/quoting cases, refusal boundaries, native
resource gates and the actual WASM bridge. The frontend owns compression,
content hashing and lazy delivery.

`scripts/run-semantic-corpus.py` freezes an immutable source snapshot, compiles
one native test executable, and supports sharded/resumable generated cases with
source, executable and oracle digests. The default complete corpus has
1,376,256 cases in 21 finite families, while normal `go test` runs 1,512 cases.
Use `--wasm public/engine.wasm` for bounded checks against the actual artifact.
Reports count translations, unchanged native requests, expected refusals and
failures separately. They do not execute SIEM backends or certify complete
vendor-language coverage. The branch/assignment/aggregate/join regressions also
evaluate independently authored small-table outcomes.
