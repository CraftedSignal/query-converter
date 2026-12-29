# Query converter

- Read README.md and engine/README.md. Public conversion returns a complete translation or an error with no target output. Preserve unsupported source parts and their reasons as error details; never offer partial target text. Internal translation outcomes retain their carriers for coverage analysis.
- Never grade `exact` what does not read back as the same query. A note names a real difference. A leniency in the comparison (`engine/translate/agree.go`) is opened by its note, or by a fact about the source that the comment of `compare` states.
- An order that a query does not state is not part of what it asks for. A reader states the order of its language wherever a step reads it: a limit, a dedup, a running value.
- Write each expectation before the code and independently of it, from the vendor's documentation. Never change one to match what the code prints. Parse/round-trip success alone is not semantic proof.
- Page expectations pin the full output text, the status, the fidelity grade and the carried parts. Unsupported conversions pin empty target output and all source-local error details. Do not weaken an expectation to a substring or drop a case.
- Reasons `not-mapped` and `unreadable` mark work to do, not answers.
- Source text stays local until a deliberate, previewed, consented report. Never add automatic query telemetry, persistence, or URL state.
- Edits and language changes invalidate output and report previews. Never treat a debounce or parser recovery as evidence that a draft is complete.
- Keep frontend and server completeness gates and payload contracts aligned. Cloud credentials never belong in frontend CI or browser code.
- Parser commits and Go/runtime versions are pinned. No parser-source changes or unrelated parser re-audits.
- Keep engine/limits.json aligned with native parser budgets across Go, server and browser. Preserve worker deadlines, UTF-8 byte limits, compressed artifact budgets, strict CSP, SameSite/CSRF/origin checks and bot fail-closed behavior. Never add visible challenge UX. The paid WAF is intentionally excluded.
- Infrastructure is managed in CraftedSignal/infrastructure; do not use imperative deploy commands or weaken existing production trust.
- Verify with npm test, npm run build, npm run test:browser; GOWORK=off go test -race ./... and go vet ./... in engine and server.
- For translation changes also run `GOWORK=off go run ./cmd/coverage` in engine (`-corpus LANG=FILE` without local corpora). Bars: zero self-check failures and no read-back difference in a result graded exact.
