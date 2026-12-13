# CraftedSignal query converter

A small public SIEM filter conversion tool. Static files run on GitHub Pages; the existing Go parsers run locally in a WebAssembly worker. Cloud Run is used only for deliberately shared failure reports.

## Run locally

Requires Node 24+ and Go 1.27.5 (the pinned CI toolchain).

```sh
npm ci --ignore-scripts
npm run build:wasm
npm run dev
```

Open the displayed local URL. Reporting is disabled unless `.env` contains the public configuration in `.env.example`. The site works without Google services or reporting credentials. No query is saved to browser storage or a URL.

## What converts

The first release supports a deliberately bounded subset: positive scalar equality with grouped AND/OR, bounded integers, and exact strings where both dialects can represent them. Six source/target selectors use the real, pinned Sigma, Kusto KQL, Elastic EQL, Splunk SPL, classic Falcon FQL and InsightIDR LEQL parsers. Unsupported constructs produce diagnostics instead of partial output.

This is not a full query migration engine. Data-source and field mappings, scalar/non-null assumptions, backend coercion, arrays, case folding, time windows, joins, pipelines, aggregation, negation and unsupported modifiers require separate policies. See [the exact engine contract](engine/README.md). Warnings must be reviewed before using output against a SIEM; parser acceptance does not prove vendor execution equivalence.

## Privacy and reporting

Typing, pausing, leaving the editor, changing languages and encountering an error never upload a query. An eligible failure exposes **Report issue**. The user reviews the exact snapshot and confirms it is finished and may be shared. Any edit invalidates that preview. The server independently rechecks source completeness using the same pinned parsers. Empty, incomplete, stale, successful and resource-limited results are not reports.

Bot checking loads only after the user presses **Send report** with affirmative consent. It uses score-only reCAPTCHA Enterprise: no visible CAPTCHA or challenge overlay. A low score or unavailable check refuses reporting while local conversion remains usable. Reports are private, deduplicated and retained for 30 days. No automatic retry occurs after an ambiguous connection failure.

For privacy-sensitive queries, use local conversion without sending a report.

## Performance and browser support

The initial UI and worker JavaScript is approximately 5.4 KiB gzip, with self-hosted fonts. The six-parser engine is approximately 5 MiB gzip (31 MiB uncompressed), fetched only after nonempty input. The build ships a content-hashed, precompressed WASM payload; native streaming decompression feeds streaming compilation. The Go runtime comes from the same toolchain. Returning conversions reuse the worker.

A modern browser with WebAssembly, module workers, streaming decompression and clipboard support is recommended; clipboard failure falls back to selecting the output. Input is bounded at 16 KiB UTF-8, debounced 250 ms, and each conversion has a three-second worker deadline. Superseded results cannot replace current output. A 20-second initialization limit bounds failed downloads. The build enforces 6 MiB compressed WASM and 50 KiB gzip application JavaScript budgets.

## Verify

```sh
npm test
npm run build
npx playwright install chromium
npm run test:browser
npm run test:production
cd engine
GOWORK=off go test -race ./...
GOWORK=off go vet ./...
node wasm-smoke.cjs
cd ../server
GOWORK=off go test -race ./...
GOWORK=off go vet ./...
```

Browser tests intercept the reporting and bot endpoints; they never send test queries to a real collector. They exercise actual WASM for conversion.

## Deployment

Terraform in `CraftedSignal/infrastructure/terraform/environments/query-converter-github` owns the public repository, GitHub Pages configuration and build variables. The adjacent `query-converter` root owns the dedicated GCP resources, private log retention, blocking Cloud Armor policy and HTTPS edge. The application workflow publishes only a verified static artifact and has no GCP credentials. Its actions and dependencies are pinned.

Repository variables `REPORT_ENDPOINT` and `BOT_SITE_KEY` become public build configuration. Build the backend container from a reviewed app revision, then deploy its immutable digest through the infrastructure Terraform root. The frontend remains useful before the reporting backend is enabled.

The reporting edge is not free: a dedicated HTTPS load balancer, Cloud Armor policy/rules and public address incur fixed charges plus usage. Consult the infrastructure plan and cost notes before applying. GitHub Pages itself remains within GitHub's published free-service limits.

## License

AGPL-3.0, matching the CraftedSignal parsers. Self-hosted font licenses are in `src/fonts` and included in the static build's `licenses` directory.
