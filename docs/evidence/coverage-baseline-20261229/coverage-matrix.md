# Bounded parser conversion coverage matrix

This frozen run covers **11,375 source queries** from six corpora and **56,875 conversion cases** across 30 ordered nonidentity language pairs. 42,698 cases produced output.

| Direction | Cases | Exact | Notes | Partial | None + unread | Output | Top existing blocker codes |
|---|---:|---:|---:|---:|---:|---:|---|
| eql → fql | 1,269 | 22.1% | 35.3% | 41.2% | 1.3% | 57.4% | no-equivalent:sequence (243); no-equivalent:one-char-wildcard (192); no-equivalent:regex (29) |
| eql → kql | 1,269 | 75.2% | 21.8% | 1.7% | 1.3% | 97.0% | not-mapped:sequence (10); unreadable:(unspecified) (6); not-mapped:descendant_of (3) |
| eql → leql | 1,269 | 74.5% | 1.6% | 22.6% | 1.3% | 76.0% | no-equivalent:sequence (243); no-equivalent:dedup (21); no-equivalent:field-reference (8) |
| eql → sigma | 1,269 | 89.5% | 1.6% | 7.6% | 1.3% | 91.1% | no-equivalent:sequence (51); no-equivalent:sort (20); no-equivalent:computed-value (6) |
| eql → spl | 1,269 | 75.8% | 21.9% | 0.9% | 1.3% | 97.7% | unreadable:(unspecified) (6); not-mapped:descendant_of (3); not-mapped:after-sequence (2) |
| fql → eql | 29 | 41.4% | 34.5% | 24.1% | 0.0% | 75.9% | not-mapped:time-literal (4); no-equivalent:fn:now (1); no-equivalent:index (1) |
| fql → kql | 29 | 58.6% | 37.9% | 3.4% | 0.0% | 96.6% | not-mapped:text-match (1) |
| fql → leql | 29 | 41.4% | 34.5% | 24.1% | 0.0% | 75.9% | no-equivalent:time-literal (4); no-equivalent:fn:ago (1); no-equivalent:missing-value-test (1) |
| fql → sigma | 29 | 41.4% | 37.9% | 20.7% | 0.0% | 79.3% | no-equivalent:time-comparison (4); no-equivalent:fn:now (1); not-mapped:text-match (1) |
| fql → spl | 29 | 51.7% | 44.8% | 3.4% | 0.0% | 96.6% | not-mapped:text-match (1) |
| kql → eql | 3,306 | 2.4% | 31.8% | 65.3% | 0.5% | 34.2% | no-equivalent:aggregate (1081); no-equivalent:extend (651); no-equivalent:join (523) |
| kql → fql | 3,306 | 0.7% | 31.1% | 67.8% | 0.5% | 31.8% | no-equivalent:aggregate (1081); no-equivalent:extend (661); no-equivalent:join (523) |
| kql → leql | 3,306 | 19.0% | 24.5% | 56.0% | 0.5% | 43.5% | no-equivalent:extend (640); no-equivalent:join (523); no-equivalent:subquery (298) |
| kql → sigma | 3,306 | 5.7% | 28.4% | 65.4% | 0.5% | 34.1% | no-equivalent:aggregate (807); no-equivalent:extend (656); no-equivalent:join (523) |
| kql → spl | 3,306 | 44.6% | 51.2% | 3.7% | 0.5% | 95.8% | unreadable:prose (11); unreadable:where (10); no-equivalent:fn:base64_decode_tostring (8) |
| leql → eql | 730 | 15.2% | 2.1% | 82.6% | 0.1% | 17.3% | no-equivalent:aggregate (530); no-equivalent:free-text (128); no-equivalent:extract (61) |
| leql → fql | 730 | 9.7% | 4.4% | 85.8% | 0.1% | 14.1% | no-equivalent:aggregate (530); no-equivalent:free-text (128); no-equivalent:extract (61) |
| leql → kql | 730 | 32.5% | 63.0% | 4.4% | 0.1% | 95.5% | external:variable (17); not-mapped:timeslice (4); unreadable:where (4) |
| leql → sigma | 730 | 23.4% | 4.2% | 72.2% | 0.1% | 27.7% | no-equivalent:aggregate (505); no-equivalent:extract (61); no-equivalent:sort (30) |
| leql → spl | 730 | 45.5% | 50.1% | 4.2% | 0.1% | 95.6% | external:variable (17); not-mapped:timeslice (4); unreadable:where (4) |
| sigma → eql | 5,610 | 90.5% | 4.8% | 4.5% | 0.2% | 95.3% | no-equivalent:free-text (128); no-equivalent:aggregate (42); unreadable:duplicate-key (14) |
| sigma → fql | 5,610 | 14.7% | 73.2% | 11.9% | 0.2% | 87.9% | no-equivalent:field-name (200); no-equivalent:regex (186); no-equivalent:free-text (117) |
| sigma → kql | 5,610 | 94.3% | 4.1% | 1.4% | 0.2% | 98.4% | unreadable:duplicate-key (14); no-equivalent:regex (13); unreadable:condition (12) |
| sigma → leql | 5,610 | 96.5% | 1.3% | 2.0% | 0.2% | 97.8% | no-equivalent:filter-after-aggregate (30); unreadable:duplicate-key (14); no-equivalent:regex-dialect (13) |
| sigma → spl | 5,610 | 97.0% | 1.6% | 1.2% | 0.2% | 98.7% | unreadable:duplicate-key (14); unreadable:condition (12); unreadable:nested-value (8) |
| spl → eql | 431 | 5.6% | 13.0% | 81.0% | 0.5% | 18.6% | no-equivalent:aggregate (253); no-equivalent:extend (119); no-equivalent:project (54) |
| spl → fql | 431 | 0.9% | 15.3% | 83.3% | 0.5% | 16.2% | no-equivalent:aggregate (257); no-equivalent:extend (122); no-equivalent:project (54) |
| spl → kql | 431 | 23.9% | 57.1% | 18.6% | 0.5% | 81.0% | unreadable:foreign-comment (10); no-equivalent:wildcard-rename (9); no-equivalent:transaction (6) |
| spl → leql | 431 | 13.7% | 10.0% | 75.9% | 0.5% | 23.7% | no-equivalent:extend (120); no-equivalent:multiple-aggregates (94); not-mapped:step (41) |
| spl → sigma | 431 | 15.1% | 6.5% | 78.0% | 0.5% | 21.6% | no-equivalent:aggregate (222); no-equivalent:extend (120); no-equivalent:top (50) |

## Scope and limits

The ledger contains 38 capability claims, 121 completed-gap entries, and 96 closed candidates. Corpus membership and fidelity grades are bounded; output presence is not semantic proof. The capability ledger is a bounded source-evidence sample, not exhaustive conformance evidence. Blocker counts are overlapping occurrence counts, not unique defects or a gap denominator. The adjacent provenance records the converter revision and independent parser ledger snapshot used for this report.

Coverage input SHA-256: `80160952bdf2278938e61430eedbde9a6a0556910bdf25efac4ba69ad328c92a`. Ledger input SHA-256: `b4eecc8a94cf6e8a3d310baffe7e86c94ffdaa79bdd76c330ed5934cb4b5b101`.
