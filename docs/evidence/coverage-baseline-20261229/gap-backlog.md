# Gap register and denominator backlog

COV-01 remains **PARTIAL**. The full machine register is [gap-register.json](gap-register.json) and contains all blocker categories plus the complete completed-gap and closed-candidate namespaces.

## Counters and unknowns

- 38 capability claims across 6 languages and 30 directional pairs.
- 844 directional corpus blocker categories; 844 input category entries.
- 121 completed-gap entries and 96 closed candidates, retained as separate ledger namespaces.
- Feature inventory is incomplete; native overall coverage is unknown (`null`). Exact original cell identity and spec admission reconciliation remain open. Corpus grades remain separate.

## Status policy

Corpus rows are directional occurrence categories with status `needs-spec-admission`. Occurrences overlap across queries and categories and are not unique semantic defects or the completed-gap denominator. The projected ledger preserves completed and closed IDs in separate namespaces with a limited safe subset of publication references. Scopes and original evidence payloads are omitted. No corpus row closes through lexical similarity or count matching.

## Top 20 corpus categories by overlapping query occurrences

| Stable ID | Direction | Reason | What | Queries / sole |
|---|---|---|---|---:|
| corpus-blocker:kql-to-fql:a5a9de747fb6fc72 | kql → fql | no-equivalent | aggregate | 1,081 / 473 |
| corpus-blocker:kql-to-eql:5d863e67eb530bca | kql → eql | no-equivalent | aggregate | 1,081 / 469 |
| corpus-blocker:kql-to-sigma:a25d3d89342a9aba | kql → sigma | no-equivalent | aggregate | 807 / 375 |
| corpus-blocker:kql-to-fql:3dc4a14ff52c9580 | kql → fql | no-equivalent | extend | 661 / 159 |
| corpus-blocker:kql-to-sigma:1d4e96e5bc5fff1e | kql → sigma | no-equivalent | extend | 656 / 124 |
| corpus-blocker:kql-to-eql:7fe852387d1f405b | kql → eql | no-equivalent | extend | 651 / 155 |
| corpus-blocker:kql-to-leql:b84605f939baff6c | kql → leql | no-equivalent | extend | 640 / 255 |
| corpus-blocker:leql-to-fql:d0d23180edf39e1a | leql → fql | no-equivalent | aggregate | 530 / 369 |
| corpus-blocker:leql-to-eql:be32d7d004136399 | leql → eql | no-equivalent | aggregate | 530 / 363 |
| corpus-blocker:kql-to-leql:0c22669fdda89dee | kql → leql | no-equivalent | join | 523 / 151 |
| corpus-blocker:kql-to-eql:ab7f1e1bba4704f4 | kql → eql | no-equivalent | join | 523 / 104 |
| corpus-blocker:kql-to-fql:e7e9dce041094540 | kql → fql | no-equivalent | join | 523 / 94 |
| corpus-blocker:kql-to-sigma:48de63a563c26c04 | kql → sigma | no-equivalent | join | 523 / 87 |
| corpus-blocker:leql-to-sigma:ae51c6810240150d | leql → sigma | no-equivalent | aggregate | 505 / 402 |
| corpus-blocker:kql-to-sigma:976a7fa59e61d92d | kql → sigma | no-equivalent | subquery | 373 / 198 |
| corpus-blocker:kql-to-leql:fe88fdbef1934f32 | kql → leql | no-equivalent | subquery | 298 / 242 |
| corpus-blocker:kql-to-eql:43f7430b1150ddd4 | kql → eql | no-equivalent | subquery | 293 / 195 |
| corpus-blocker:kql-to-fql:ce09f2bc95dac5ee | kql → fql | no-equivalent | sub-query | 289 / 193 |
| corpus-blocker:kql-to-leql:256e0e1514d0dcc8 | kql → leql | no-equivalent | union | 286 / 219 |
| corpus-blocker:kql-to-sigma:325f15a802a52f1d | kql → sigma | no-equivalent | union | 286 / 187 |

Complete register: [gap-register.json](gap-register.json) (844 corpus categories, 121 completed gaps, 96 closed candidates). Coverage input SHA-256: `80160952bdf2278938e61430eedbde9a6a0556910bdf25efac4ba69ad328c92a`. Ledger input SHA-256: `b4eecc8a94cf6e8a3d310baffe7e86c94ffdaa79bdd76c330ed5934cb4b5b101`.
