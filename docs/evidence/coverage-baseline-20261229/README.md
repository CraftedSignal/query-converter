# Coverage baseline publication

This directory publishes a bounded conversion baseline and a later independent parser capability ledger snapshot. It records no native-function converter gain. COV-01 remains **PARTIAL** because exhaustive feature inventory, original-cell identity, and specification admission reconciliation are still open.

Run the publisher from this directory with:

```sh
python3 coverage-report.py --coverage inputs/coverage.json --ledger inputs/parser-capabilities.json --out-dir .
```

The conversion source is the strict-complete-translations run at main revision `31db0961f5016754719417255815b50328e3e7e0`; its original full-input SHA-256 is `2d87d5927defd7f91c164e063fb0923b64ed84ea8422b7fca59d8fadbe7e7291`. The independent capability ledger's original full-input SHA-256 is `0114eaf8d8b9cb3cf42fd8269b1bab6a69b8e92f1de221523dfcecf55ab6ba16`. The files under `inputs/` are minimal reporter projections, with their derived hashes and recursive field-exclusion inventory in [projection-manifest.json](projection-manifest.json). Full corpus queries, source text, examples, and counterexamples are omitted. These projected summaries do not establish that the omitted original evidence is durable here.

The bounded baseline has 56,875 conversion cases, 29,966 exact results (52.69%), and 42,698 cases with output (75.07%). Output presence is not semantic proof. The latest capability ledger is a later independent parser syntax prerequisite; it is not an integrated converter gain. Its capability count is descriptive and is not a feature denominator. The public strict output, internal translation outcomes, and parser ledger use distinct scopes and grades.

The report preserves the two ledger namespaces separately and checks their stable IDs and counts. Source anchors and finite checks help bound evidence, but do not prove general backend execution semantics. `publication-controls.json` records independent expectations before the reporter edit. `provenance.json` records the full source hashes, derived projection hashes, and reporter hashes; `SHA256SUMS` covers the publication files.
