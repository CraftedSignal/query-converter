# CraftedSignal query converter

A small public SIEM filter conversion tool. Static files run on GitHub Pages; the existing Go parsers run locally in a WebAssembly worker. Cloud Run is used only for deliberately shared failure reports.

## Run locally

Use the pinned devcontainer, or Node 26.15.0 and Go 1.27.5. CI reads Node's exact version from `.devcontainer/Dockerfile` and Go's from `engine/go.mod`.

```sh
make dev
```

Open the displayed local URL. `make dev` installs locked npm dependencies when needed, builds the WASM engine and starts the live-reloading editor. Plain `make` builds the production site in `dist/`; `make preview` builds and serves it locally. `make install` forces a clean dependency install. The existing npm scripts remain available.

Reporting is disabled unless `.env` contains the public configuration in `.env.example`. The site works without Google services or reporting credentials. No query is saved to browser storage or a URL.

## What converts

The first release supports a deliberately bounded subset: positive scalar equality with grouped AND/OR, bounded integers, and exact strings where both dialects can represent them. Six source/target selectors use the real, pinned Sigma, Kusto KQL, Elastic EQL, Splunk SPL, classic Falcon FQL and InsightIDR LEQL parsers. Unsupported constructs produce diagnostics instead of partial output.

This is not a full query migration engine. Data-source and field mappings, scalar/non-null assumptions, backend coercion, arrays, case folding, time windows, joins, pipelines, aggregation, negation and unsupported modifiers require separate policies. See [the exact engine contract](engine/README.md). Warnings must be reviewed before using output against a SIEM; parser acceptance does not prove vendor execution equivalence.

## Privacy and reporting

Typing, pausing, leaving the editor, changing languages and encountering an error never upload a query. An eligible failure exposes **Report issue**. The user reviews the exact snapshot and confirms it is finished and may be shared. Any edit invalidates that preview. The server independently rechecks source completeness using the same pinned parsers. Empty, incomplete, stale, successful and resource-limited results are not reports.

Bot checking loads only after the user presses **Send report** with affirmative consent. It uses score-only reCAPTCHA Enterprise: no visible CAPTCHA, floating badge or challenge overlay. A low score or unavailable check refuses reporting while local conversion remains usable. Sending also requires a host-only `Secure; HttpOnly; SameSite=Strict` CSRF cookie, a matching request token and an exact allowed origin. The cookie contains no identity or query. Revoking consent or replacing a preview cancels pending submission. Reports are private, deduplicated and retained in the application's log bucket for 30 days. No automatic retry occurs after an ambiguous connection failure.

For privacy-sensitive queries, use local conversion without sending a report.

## Performance and browser support

The initial UI JavaScript is approximately 6 KiB gzip, with self-hosted fonts. The CraftedSignal CodeMirror editor loads separately (about 110 KiB gzip) and provides the same syntax colors, line numbers, bracket matching, undo and search. Its styles preserve the strict CSP. The six-parser engine is approximately 5 MiB gzip (31 MiB uncompressed), fetched only after nonempty input. The build ships a content-hashed, precompressed WASM payload; native streaming decompression feeds streaming compilation. The Go runtime comes from the same toolchain. Returning conversions reuse the worker.

A modern browser with WebAssembly, module workers, adopted stylesheets, streaming decompression and clipboard support is recommended; clipboard failure falls back to selecting the output. Input is bounded at 16 KiB UTF-8, debounced 250 ms, and each conversion has a three-second worker deadline. Oversized pastes remain intact and are rejected. Superseded results cannot replace current output. A 20-second initialization limit bounds failed downloads. The build enforces 6 MiB compressed WASM and 130 KiB gzip application JavaScript budgets.

## Verify

```sh
make check test
npx playwright install chromium
make test-browser
```

`make check` runs TypeScript checks and Go vet; `make test` runs frontend, release-tooling and native Go race tests. `make test-browser` builds the site, checks the WASM bridge and runs both browser suites. Go targets set `GOWORK=off` to stay independent of the surrounding parser workspace.

Browser tests intercept the reporting and bot endpoints; they never send test queries to a real collector. They exercise actual WASM for conversion.

## Deployment

Terraform in `CraftedSignal/infrastructure/terraform/environments/query-converter-github` owns the public repository, GitHub Pages at `convert.craftedsignal.io`, DNS and build variables. The adjacent `query-converter` root owns the dedicated reporting project, private logs, score key and Cloud Run service with native domain mapping. No WAF, load balancer or reserved public IP is provisioned. The application workflow publishes only a verified static artifact and has no GCP credentials.

Repository variables `REPORT_ENDPOINT` and `BOT_SITE_KEY` become public build configuration. Build the backend container from a reviewed app revision, then deploy its immutable digest through the infrastructure Terraform root. The frontend remains useful before the reporting backend is enabled.

The reporting service scales to zero and avoids fixed edge charges. Cloud Run, storage, registry and bot assessments can still incur usage charges outside free tiers. Native Cloud Run mapping has platform availability/TLS limits documented in the infrastructure root. GitHub Pages remains subject to GitHub's free-service limits.

## Dependency updates and releases

Dependabot monitors npm, both Go modules, GitHub Actions, the collector base images and the real devcontainer images. Terraform providers are monitored in the infrastructure repository. Parser version reporting reads actual compiled dependency metadata, so reports follow Go module updates automatically.

Verified main builds publish GitHub Pages and then run semantic-release. Conventional commits select the semantic version; GitHub releases include generated notes and source archives. Release jobs refuse pull requests, forks and non-main branches. Dependencies and Actions are pinned; updates run the same checks before release.

## License

AGPL-3.0, matching the CraftedSignal parsers. Self-hosted font licenses are in `src/fonts` and included in the static build's `licenses` directory.
