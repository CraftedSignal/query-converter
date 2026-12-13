# Query converter implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task.

**Goal:** Ship a minimal public SIEM conversion tool with local live translation and deliberate low-noise failure reports.

**Architecture:** Static TypeScript/CSS on GitHub Pages, pinned Go parsers in a bounded WASM worker, and a Terraform-managed Cloud Run receiver behind blocking WAF and invisible bot protection. Separate app and infrastructure repositories.

**Tech Stack:** Go, TypeScript, Vite, native Node tests, Playwright, Terraform, Cloud Armor, Cloud Run, Cloud Logging.

**Spec:** ../specs/2026-12-13-query-converter-design.md

## Global Constraints
- No network requests containing queries except explicit previewed/consented reports.
- Maximum source is 16 KiB UTF-8; worker deadline 3 seconds; 250 ms debounce.
- Reject unsupported semantics and incomplete authoritative parses.
- WAF blocking, score-only bot detection, no CAPTCHA overlay, no bypass ingress.
- Terraform provisions resources; infrastructure main checkout and parser repos are untouched.

## Review Focus
- A report preview becomes stale during editing or source/target changes: no submission.
- Parser recovery and EOF diagnostics: do not classify unfinished input as a reportable bug.
- Superseded slow WASM conversions: never show or copy stale output.
- User queries resembling injection attacks: WAF policy must be explicit about false positives and never silently weaken blocking.
- Reporting unavailable or blocked by bot score: local conversion remains usable.

### Task 1: Go engine and WASM bridge
Ownership: `engine/**`, `scripts/build-wasm.*`, parser pin manifest. Interface: spec engine contract, WASM global `convertQuery`. Tests first for Boolean grouping, type preservation, rejection, incomplete inputs, source/target fixtures. Implement source adapters and bounded emitters; run full engine suite and WASM compile. No parser edits.

### Task 2: Collector and Terraform
Ownership: infrastructure worktree, including collector source, HTTP tests, Terraform configuration and deployment documentation. Interface: spec reporting contract. Tests first for consent/completion/unfinished input, bot failures, origins, bounds, dedupe, and structured log writes. Implement blocking edge and private logging, preserve existing CI trust. Run collector tests and Terraform fmt/validate; produce a concrete plan without unexpected changes.

### Task 3: Frontend and publishing
Ownership: app root except Task 1 files. Tests first for query/report state, invalidation, bounds, supersession, and no automatic uploads. Implement two editors, diagnostics, lazy worker, explicit report preview and consent. Pin dependencies/actions, strict CSP, no runtime CDN dependencies for conversion. Write Actions Pages deployment and README.

### Task 4: Integration and review
Integrate worker contracts, execute all relevant suites, build static artifacts and inspect desktop/mobile with actual WASM. Measure initial JS/WASM size and exercise report-unavailable behavior. Freeze changes for independent code/security and visual review; apply material fixes and rerun affected checks. Record shipped design and deployment status accurately.
