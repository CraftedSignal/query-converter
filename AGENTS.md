# Query converter

- Read PRODUCT.md and engine/README.md. Preserve the declared semantic subset.
- Source text stays local until a deliberate, previewed, consented report. Never add automatic query telemetry, persistence, or URL state.
- Edits and language changes invalidate output and report previews. Never treat a debounce or parser recovery as evidence that a draft is complete.
- Keep frontend and server completeness gates and payload contracts aligned. Cloud credentials never belong in frontend CI or browser code.
- Parser commits and Go/runtime versions are pinned. Add independently authored expected results for every supported conversion; parse/round-trip success alone is not semantic proof.
- Preserve worker deadlines, UTF-8 byte limits, compressed artifact budgets, strict CSP, bot fail-closed behavior and blocking WAF. Never add visible challenge UX.
- Infrastructure is managed in CraftedSignal/infrastructure; do not use imperative deploy commands or weaken existing production trust.
- Verify with npm test, npm run build, npm run test:browser; GOWORK=off go test -race ./... and go vet ./... in engine and server. No parser-source changes or unrelated parser re-audits.
