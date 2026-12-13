# Query converter

<!-- impeccable:product-schema 1 -->

## Platform
web

## Stack
Static TypeScript and CSS with Go WebAssembly; GitHub Actions publishes GitHub Pages. Infrastructure is Terraform in the infrastructure repository.

## Users
Security engineers converting SIEM detection filters between the CraftedSignal parser languages.

## Product Purpose
A public, simple language conversion utility using the existing Go parsers, with live local translation and clear warnings/errors.

## Capabilities and Constraints
- Two editors, language selectors, Copy, inline diagnostics, and one small CraftedSignal marketing footer.
- Conversion is local in a bounded WASM Web Worker; queries are never sent during typing, blur, pauses, or language changes.
- Explicit Report issue, exact-query preview, and affirmative sharing consent are required before uploading. Empty, known incomplete, stale, successful, and resource-limited results are ineligible.
- Conversions preserve a declared supported subset and reject unsupported semantics. No vendor execution equivalence claim.
- Public repository under CraftedSignal; GitHub Pages hosts static files. Cloud Run receives reports and private Cloud Logging stores them.
- Terraform owns provisioning. Reporting is protected by a blocking WAF and invisible bot detection; no visible CAPTCHA or challenge overlay.
- Performance, accessibility, privacy, dependency and deployment security are part of the implementation.

## Brand Commitments
CraftedSignal identity, restrained tool UI, and a footer linking to the public website. No marketing hero or invented claims.

## Product Principles
- The editors are the main interface.
- Incomplete drafts stay local.
- Refuse translations whose meaning cannot be represented safely.
- Conversion continues when reporting is disabled or unavailable.
