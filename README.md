# CraftedSignal query converter

A small public SIEM query conversion tool. Static files run on GitHub Pages; the existing Go parsers run locally in a WebAssembly worker. Cloud Run is used only for deliberately shared failure reports.

## Run locally

Use the pinned devcontainer, or Node 26.15.0 and Go 1.27.5. CI reads Node's exact version from `.devcontainer/Dockerfile` and Go's from `engine/go.mod`.

```sh
make dev
```

Open the displayed local URL. `make dev` installs locked npm dependencies when needed, builds the WASM engine and starts the live-reloading editor. Plain `make` builds the production site in `dist/`; `make preview` builds and serves it locally. `make install` forces a clean dependency install. The existing npm scripts remain available.

Reporting is disabled unless `.env` contains the public configuration in `.env.example`. The site works without Google services or reporting credentials. No query is saved to browser storage or a URL.

## What converts

Six source/target selectors use the real, pinned Sigma, Kusto KQL, Elastic EQL, Splunk SPL, classic Falcon FQL and InsightIDR LEQL parsers. These are all six language-parser modules in the CraftedSignal workspace; parser-testkit supplies testing utilities rather than another language. Empty editors show valid examples for the selected language, including YAML for Sigma, without inserting or converting a draft.

Conversions support typed comparisons, grouped AND/OR/NOT, membership, exact decimal spelling, field references and case-aware string patterns wherever the target can preserve them. KQL and SPL additionally use ordered plans for branch unions, computed assignments, renames, multiple aggregates, projections and supported joins. KQL literal bindings and complete linear tabular `let` invocations retain lexical scope and evaluation order. Filters retain their stage semantics; proved row filters can distribute across complete union inputs. Finite SPL index scopes support grouped Boolean predicates, bounded negation and inequality, and per-source filters. Sorts carry explicit null placement; limits that can select between rows require an explicit preceding sort with matching total order and tiebreakers. Empty cuts and limits retaining every possible input row need no ordering assumption. Modern Elasticsearch EQL does not inherit the permissive parser's legacy sort/filter pipes or field-to-field comparisons. Source-complete same-language queries pass through unchanged, including native constructs that have no cross-language equivalent.

SPL output is a standalone `search index=YOUR_INDEX | where ...` query, with an explicit instruction to replace the index placeholder. KQL uses a `Source` table placeholder and Sigma an empty `logsource`. Multiple sources receive separate `YOUR_INDEX_1` / `Source_1` placeholders. Repeated branches over one source reuse its mapping and retain duplicate rows. SPL index identities are case-insensitive; KQL table names remain case-sensitive. Quoted KQL source names preserve Unicode, spaces, dots, dashes and leading zeroes, including inside supported LET bindings. Mapping warnings name every source and require matching fields and types; the converter never guesses an index, table or field mapping.

Pure filter/UNION plans can also target Sigma, EQL, classic FQL and LEQL through explicit source metadata mappings. For example, `DeviceEvents | union Foo` becomes a predicate over `YOUR_SOURCE_FIELD` and separate `YOUR_SOURCE_1` / `YOUR_SOURCE_2` values. Replace them with an existing non-null scalar string field and values identifying exactly the disjoint datasets. All inputs and mapped events must share identical complete field schemas, presence, types and null/empty conventions; normalize heterogeneous inputs first. No field is added, and KQL outer-union filling/type suffixes are not supplied by an event filter. Branch-local/common filters remain owned. Repeated-source branches need a proof of disjoint event matches; overlapping branches retain their native-only duplicate-row requirement.

Reads of an original SPL `index` materialize its canonical source value inside each mapped branch. Overwrites and removed fields retain their authored order. Missing and empty strings remain distinct: supported adjacent union filters run on complete branch inputs before KQL fills missing string cells. A string can remain in the output when those filters prove every input missing that field empty; otherwise a closed projection must remove the affected cells. Exposed missing-string outputs need a richer target schema profile. Known string-versus-number predicates and string aggregate inputs require a proved coercion policy; unknown table types cannot override facts established by the query. SEARCH time bounds and other omitted native atoms withhold output until their semantics are represented.

LEQL SELECT preserves returned keys, aliases and order. Pure copies and closed projections can translate after proving which original input keys each filter reads. Dotted LEQL input keys require an explicit mapping for nested access; quoting does not make them flat column names.

Unsupported constructs produce diagnostics and withhold output. Correlation, temporal logic, opaque functions, incompatible result types and endpoint-dependent Falcon text matching need a faithful target policy. Source-specific KQL/SPL/Sigma filter truth policies preserve known null and missing-value differences with explicit guards, including negation. Wildcard lists retain their source dialect's rules. CIDR SEARCH and ambiguous string escapes are refused across languages. Field types, numeric precision and backend behavior still need review against the target schema. See [the engine capability contract](engine/README.md); parser acceptance does not prove vendor execution equivalence or complete language coverage.

## Privacy and reporting

Typing, pausing, leaving the editor, changing languages and encountering an error never upload a query. An eligible failure exposes **Report issue**. The user reviews the exact snapshot and confirms it is finished and may be shared. Any edit invalidates that preview. The server independently rechecks source completeness using the same pinned parsers. Empty, incomplete, stale, successful and resource-limited results are not reports.

Bot checking loads only after the user presses **Send report** with affirmative consent. It uses score-only reCAPTCHA Enterprise: no visible CAPTCHA, floating badge or challenge overlay. A low score or unavailable check refuses reporting while local conversion remains usable. Sending also requires a host-only `Secure; HttpOnly; SameSite=Strict` CSRF cookie, a matching request token and an exact allowed origin. The cookie contains no identity or query. Revoking consent or replacing a preview cancels pending submission. Reports are private and deduplicated. Full consented reports are stored in private regional Cloud Storage objects; small metadata entries in the private log bucket reference those objects. Objects become eligible for deletion at age 30 days, without versioning or extra soft-delete retention; lifecycle execution is asynchronous. Metadata logs have 30-day retention. The collector can create objects but cannot read, list, overwrite or delete them; direct object-reader grants are limited to explicitly configured readers. No automatic retry occurs after an ambiguous connection failure.

For privacy-sensitive queries, use local conversion without sending a report.

## Performance and browser support

The initial UI JavaScript is approximately 6 KiB gzip, with self-hosted fonts. The CraftedSignal CodeMirror editor loads separately (about 110 KiB gzip) and provides the same syntax colors, line numbers, bracket matching, undo and search. Its styles preserve the strict CSP. The six-parser engine is approximately 5 MiB gzip (26 MiB uncompressed), fetched only after nonempty input. Locked Binaryen optimization reduces the normal Go artifact without disabling Go inlining. The build ships a content-hashed, precompressed WASM payload; native streaming decompression feeds streaming compilation while the matching Go runtime loads concurrently. Returning conversions reuse the worker.

A modern browser with WebAssembly, module workers, adopted stylesheets, streaming decompression and clipboard support is recommended; clipboard failure falls back to selecting the output. Input follows the pinned source parser’s UTF-8 ceiling: 128 KiB for KQL, SPL, FQL and LEQL, and 1 MiB for EQL and Sigma. Native depth, token, node and cumulative work budgets still apply, so some shapes reach a resource limit sooner. Input is debounced 250 ms. Source and target parsing each have their own five-second context; a 15-second worker deadline also terminates non-cooperative work. Oversized pastes remain intact and are rejected. Superseded results cannot replace current output. A 60-second initialization limit bounds failed downloads. The build enforces 6 MiB compressed WASM and 130 KiB gzip application JavaScript budgets.

## Verify

```sh
make check test
npx playwright install chromium
make test-browser
```

`make check` runs TypeScript checks and Go vet; `make test` runs frontend, release-tooling and native Go race tests. `make test-browser` builds the site, checks the WASM bridge and runs both browser suites. Go targets set `GOWORK=off` to stay independent of the surrounding parser workspace.

Browser tests intercept the reporting and bot endpoints; they never send test queries to a real collector. They exercise actual WASM for conversion.

The normal engine tests include a deterministic 1,512-case semantic subset. Run the finite 1,376,256-case corpus locally with:

```sh
python3 scripts/run-semantic-corpus.py --shards 16 --jobs 4 --workers 2 --report-dir /tmp/query-corpus --resume
```

The runner freezes the engine sources and executable, records their hashes, and resumes matching completed shards. Reports separate translations, exact native preservation, expected capability refusals and failures. Generated fixtures stay local. A passing million-case sample is not a claim of full vendor-language coverage; assignments, aggregates and joins also have separate authored regression and small-table semantic tests.

## Deployment

Terraform in `CraftedSignal/infrastructure/terraform/environments/query-converter-github` owns the public repository, GitHub Pages at `convert.craftedsignal.io`, DNS and build variables. The adjacent `query-converter` root owns the dedicated reporting project, private report objects and metadata logs, score key and Cloud Run service with native domain mapping. No WAF, load balancer or reserved public IP is provisioned. The application workflow publishes only a verified static artifact and has no GCP credentials.

Repository variables `REPORT_ENDPOINT` and `BOT_SITE_KEY` become public build configuration. Build the backend container from a reviewed app revision, then deploy its immutable digest through the infrastructure Terraform root. The final image uses `FROM scratch`, a statically linked Go binary, the pinned builder’s CA bundle and numeric nonroot user 65532; no shell or distribution runtime is included. The frontend remains useful before the reporting backend is enabled.

The reporting service scales to zero and avoids fixed edge charges. Cloud Run, storage, registry and bot assessments can still incur usage charges outside free tiers. Native Cloud Run mapping has platform availability/TLS limits documented in the infrastructure root. GitHub Pages remains subject to GitHub's free-service limits.

## Dependency updates and releases

Dependabot monitors npm, both Go modules, GitHub Actions, the collector base images and the real devcontainer images. Terraform providers are monitored in the infrastructure repository. Parser version reporting reads actual compiled dependency metadata, so reports follow Go module updates automatically.

Verified main builds publish GitHub Pages and then run semantic-release. Conventional commits select the semantic version; GitHub releases include generated notes and source archives. Release jobs refuse pull requests, forks and non-main branches. Dependencies and Actions are pinned; updates run the same checks before release.

## License

AGPL-3.0, matching the CraftedSignal parsers. Self-hosted font licenses are in `src/fonts` and included in the static build's `licenses` directory.
