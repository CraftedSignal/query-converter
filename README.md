# CraftedSignal query converter

A small public SIEM query translation tool at `convert.craftedsignal.io`. Static files run on GitHub Pages; the Go engine runs locally in a WebAssembly worker. Cloud Run is used only for deliberately shared reports.

## What it does

Paste a query, pick the source and target language, and read the translation. Every readable query gets a result: what the target language can say is written natively, and every other part is kept as the source's own text, with a reason. Nothing is sent anywhere.

Each result has a grade:

| Grade | Meaning | Shown on the page as |
| --- | --- | --- |
| `exact` | The same query. | Exact |
| `notes` | The same query under assumptions that the notes name. | a note count |
| `partial` | Some part is kept as text. The rest still runs, when the target has words for any of it. | parts kept as text |
| `unread` | A native explicit syntax-failure marker or internal reader failure blocks conversion. No target query is generated. | Not read |

The grade comes from the converter's own checks of the query text. It does not run a SIEM. Verify field names, types and the data source in your environment.

A **carried part** is a piece of the source kept as text. Where the text goes depends on the target:

| Target | Carried parts |
| --- | --- |
| KQL, EQL | `//` comment lines at their place |
| SPL | a triple-backtick comment at its place |
| Sigma | entries under the top-level key `x-untranslated` |
| LEQL, FQL | no comment syntax: shown in a separate block beside the output, with its own copy button |

Not every carried part makes a result partial. A data-source selector, a comment, rule metadata, a time range that the target takes beside the query, and a step that only shapes how results are shown are kept as text without lowering the grade to `partial`.

The data source is never guessed. SPL output uses `index=YOUR_INDEX`, KQL output uses the table `Source` and Sigma output has an empty `logsource`. Field names pass through unchanged. If source and target language are the same, a readable source is returned unchanged.

Notes are tied to the source: each note names a real difference and points to the part of the source it concerns. The page lists the carried parts with their reason and why, marks them in the output (lossy parts more strongly), and lets you show a part in the source or the output. For LEQL and FQL the parts are shown beside the output.

### Example

SPL to KQL. The source:

```
index=windows EventCode=4625 | transaction host maxspan=5m | where eventcount > 3
```

The output (grade `partial`):

```
// PARTIAL TRANSLATION: 1 part is not translated (transaction). Each is kept below in a NOT TRANSLATED comment at its place.
// DATA SOURCE (spl): replace the placeholder with your data source.
// > index=windows
Source
| where EventCode == 4625
// NOT TRANSLATED (spl, no-equivalent, transaction): KQL has no equivalent for this step.
// > transaction host maxspan=5m
| where eventcount > 3
```

In a KQL or SPL result the steps after a carried step are still written. Check them: here `eventcount` is a column that only `transaction` creates.

## Languages

Sigma, Kusto KQL, Splunk SPL, Elastic EQL, classic CrowdStrike Falcon FQL and Rapid7 InsightIDR LEQL, each as source and as target.

The six languages cannot say the same things. KQL and SPL take most constructs from each other, and a step one of them has no words for, such as SPL `transaction` in KQL, is carried. Sigma, EQL, FQL and LEQL are filter or correlation languages with less room. Joins, lookups, computed columns, regular-expression extraction and multivalue expansion have no form in them. Aggregation has no form in EQL or classic FQL; Sigma writes some count thresholds, and LEQL writes one grouping with a calculation. LEQL and FQL cannot say event sequences. Classic FQL has no CIDR test and no regular expressions. A Sigma rule has no row limit. Sigma, EQL, LEQL and FQL return events as they are, so a final sort or column selection is kept as text for display. Sigma, EQL and LEQL take the searched time range beside the query, not in it. A macro, saved function or other definition that is not in the query cannot be translated into another language. A construct with no translation rule yet can be carried as `not-mapped`; an explicit native syntax-failure marker or an internal reader failure blocks conversion before target output is generated. Ordinary reader-coverage gaps marked `unreadable` can still be carried.

For Sigma, the native parser's positive `DetectionKeyTypesRejected` fact blocks conversion when it rejects a detection selector key for a non-string YAML tag or a conflicting merged key tag. This applies before same-language identity output. The fact is specific to selector-key type rejection; its absence and unrelated parser errors do not establish that the source is valid.

For SPL source admission, a recognized native Boolean-option rejection blocks a finished query only when the rejected value has a typed non-template field-name, number or time-span form. Quoted and foreach-template forms remain inconclusive, and this bounded check does not establish general vendor validity.

For LEQL source admission, the native parser’s positive `AllKeyCardinalityRejected` fact blocks a completed singleton `ALL` predicate because LEQL requires at least two keys. The fact does not classify other parser errors, and its absence does not establish general query validity.

Measured on the real corpus (11,375 queries, 56,875 conversions, 2026-12-27): 91.5% of conversions produce output; 75.3% are exact or notes; self-check failures 0; no result graded exact whose read-back differs. kql→spl has a lossy part in 4.2% of queries and spl→kql in 18.6%; the 2% pair target is not met.

## Run locally

Use the pinned devcontainer, or Node 26.15.0 and Go 1.27.5. CI reads Node's exact version from `.devcontainer/Dockerfile` and Go's from `engine/go.mod`.

```sh
make dev
```

Open the displayed local URL. `make dev` installs locked npm dependencies when needed, builds the WASM engine and starts the live-reloading editor. Plain `make` builds the production site in `dist/`; `make preview` builds and serves it locally. `make install` forces a clean dependency install. The existing npm scripts remain available.

Reporting is disabled unless `.env` contains the public configuration in `.env.example`. The site works without Google services or reporting credentials. No query is saved to browser storage or a URL.

## Privacy and reporting

Typing, pausing, leaving the editor, changing languages and encountering an error never upload a query. A result that the engine marks reportable, which needs a partial result and a source that passes the completeness check, exposes **Report issue**. The user reviews the exact snapshot and confirms it is finished and may be shared. Any edit or language change invalidates that preview. The server independently rechecks source completeness using the same pinned parsers. Empty, incomplete, stale, successful and resource-limited results are not reports. A readable source with a semantic contradiction is still translated, but cannot be reported; an explicit native syntax-failure marker or an internal reader failure blocks target output, while ordinary reader-coverage gaps can remain carried.

A report sends status `unsupported` for a partial result. Diagnostic messages are cut on a character boundary to the shared limit in `engine/limits.json` (`diagnosticMessageBytes`, 1024 bytes) and the cut is marked; the server enforces the same limit.

Bot checking loads only after the user presses **Send report** with affirmative consent. It uses score-only reCAPTCHA Enterprise: no visible CAPTCHA, floating badge or challenge overlay. A low score or unavailable check refuses reporting while local conversion remains usable. Sending also requires a host-only `Secure; HttpOnly; SameSite=Strict` CSRF cookie, a matching request token and an exact allowed origin. The cookie contains no identity or query. Revoking consent or replacing a preview cancels pending submission. Reports are private and deduplicated. Full consented reports are stored in private regional Cloud Storage objects; small metadata entries in the private log bucket reference those objects. Objects become eligible for deletion at age 30 days, without versioning or extra soft-delete retention; lifecycle execution is asynchronous. Metadata logs have 30-day retention. The collector can create objects but cannot read, list, overwrite or delete them; direct object-reader grants are limited to explicitly configured readers. No automatic retry occurs after an ambiguous connection failure.

For privacy-sensitive queries, use local conversion without sending a report.

## Performance and browser support

The CodeMirror editor loads separately and provides syntax colors, line numbers, bracket matching, undo and search. Its styles preserve the strict CSP. The engine is fetched only after nonempty input. Locked Binaryen optimization reduces the Go artifact. The build ships a content-hashed, precompressed WASM payload; native streaming decompression feeds streaming compilation while the matching Go runtime loads. Returning conversions reuse the worker.

A modern browser with WebAssembly, module workers, adopted stylesheets, streaming decompression and clipboard support is recommended; clipboard failure falls back to selecting the output. Input follows the pinned source parser's UTF-8 ceiling: 128 KiB for KQL, SPL, FQL and LEQL, and 1 MiB for EQL and Sigma. The pinned parsers also keep their own work budgets, so some shapes reach a resource limit sooner. Input is debounced 250 ms. A 15-second worker deadline terminates non-cooperative work. Oversized pastes remain intact and are rejected. Superseded results cannot replace current output. A 60-second initialization limit bounds failed downloads. The build enforces 7.5 MiB compressed WASM and 130 KiB gzip application JavaScript budgets.

## Verify

```sh
make check test
npx playwright install chromium
make test-browser
```

`make check` runs TypeScript checks and Go vet; `make test` runs frontend, release-tooling and native Go race tests. `make test-browser` builds the site, checks the WASM bridge and runs both browser suites. Go targets set `GOWORK=off` to stay independent of the surrounding parser workspace.

Browser tests intercept the reporting and bot endpoints; they never send test queries to a real collector. They exercise actual WASM for conversion.

The coverage tool converts a corpus of queries into the other languages and reports the grades, the carried parts and the read-back differences:

```sh
cd engine && GOWORK=off go run ./cmd/coverage -corpus kql=queries.jsonl
```

Each line of the file holds one object with the text under `query`. `make coverage` reads the default corpora directory, `docs/superpowers/evidence/corpora`, which git ignores, so it needs a local copy. See [the engine documentation](engine/README.md) for the exit codes.

The normal engine tests include a deterministic 1,512-case semantic subset of the proven subset, an older engine that is kept for measuring. Run the finite 1,376,256-case corpus locally with:

```sh
python3 scripts/run-semantic-corpus.py --shards 16 --jobs 4 --workers 2 --report-dir /tmp/query-corpus --resume
```

The runner freezes the engine sources and executable, records their hashes, and resumes matching completed shards. Reports separate translations, exact native preservation, expected capability refusals and failures. Generated fixtures stay local. A passing run says nothing about full vendor-language coverage.

## Deployment

Terraform in `CraftedSignal/infrastructure/terraform/environments/query-converter-github` owns the public repository, GitHub Pages at `convert.craftedsignal.io`, DNS and build variables. The adjacent `query-converter` root owns the dedicated reporting project, private report objects and metadata logs, score key and Cloud Run service with native domain mapping. No WAF, load balancer or reserved public IP is provisioned. The application workflow publishes only a verified static artifact and has no GCP credentials.

Repository variables `REPORT_ENDPOINT` and `BOT_SITE_KEY` become public build configuration. Build the backend container from a reviewed app revision, then deploy its immutable digest through the infrastructure Terraform root. The final image uses `FROM scratch`, a statically linked Go binary, the pinned builder's CA bundle and numeric nonroot user 65532; no shell or distribution runtime is included. The frontend remains useful before the reporting backend is enabled.

The reporting service scales to zero and avoids fixed edge charges. Cloud Run, storage, registry and bot assessments can still incur usage charges outside free tiers. Native Cloud Run mapping has platform availability/TLS limits documented in the infrastructure root. GitHub Pages remains subject to GitHub's free-service limits.

## Dependency updates and releases

Dependabot monitors npm, both Go modules, GitHub Actions, the collector base images and the real devcontainer images. Terraform providers are monitored in the infrastructure repository. Parser version reporting reads actual compiled dependency metadata, so reports follow Go module updates automatically.

Verified main builds publish GitHub Pages and then run semantic-release. Conventional commits select the semantic version; GitHub releases include generated notes and source archives. Release jobs refuse pull requests, forks and non-main branches. Dependencies and Actions are pinned; updates run the same checks before release.

## License

AGPL-3.0, matching the CraftedSignal parsers. Self-hosted font licenses are in `src/fonts` and included in the static build's `licenses` directory.
