# Security

Report security issues privately through the contact details at https://craftedsignal.io/docs/security/. Do not include production queries or credentials in a public GitHub issue.

## Boundaries

- Query parsing and output rendering happen locally. Source and diagnostics are rendered as text, never HTML or executable code.
- No analytics, query storage, automatic failure uploads, URL query state or browser-cloud credentials.
- Runtime parsing has input, parser and worker limits. Incomplete/recovered parser projections are not authoritative conversion input.
- Explicit reports require snapshot review, affirmative completion/sharing consent and independent server completeness checks. This deliberately misses ambiguous malformed inputs rather than collecting unfinished drafts.
- Public reporting is untrusted. A blocking Cloud Armor edge, per-IP rate enforcement, restricted Cloud Run ingress, score-only server-verified bot tokens, strict JSON schema/size checks, bounded receiver processing and deduplication apply before private log writes.
- Origin checks are browser isolation, not authentication. Invisible bot scores are an abuse signal, not proof of human identity. The receiver fails closed without a valid matching action token.
- The site uses a strict production meta CSP because GitHub Pages does not expose arbitrary response-header configuration. The deployment does not claim header-only CSP features such as `frame-ancestors` through a meta tag.
- Report contents are intentionally opaque to injection signatures where appropriate: they are query-language text, never executed by the receiver. The server validates the envelope, source completeness and resource bounds independently. WAF configuration and exclusions are documented in infrastructure.
- No request-body logging. Collected queries belong only in the restricted report log stream with 30-day retention. Avoid granting broad log-reader roles.

The conversion contract is bounded. Validate schema mappings and resulting detection behavior in your own environment.
