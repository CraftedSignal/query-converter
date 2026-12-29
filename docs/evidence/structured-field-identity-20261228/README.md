# Structured-field identity replay

This bundle checks a bounded conversion contract: a structured selector keeps
its base field name and ordered typed member/index segments through the public
KQL reader, converter, and SPL reader. It checks literal value selection and
the frozen Boolean equality controls against the fixture's JSON records.

From the converter `engine/` directory, replay the frozen oracle with:

```sh
GOWORK=off go run -mod=readonly ../docs/evidence/structured-field-identity-20261228/main.go ../docs/evidence/structured-field-identity-20261228/expectations-v2.json
```

`main.go` is byte-identical to the independent frozen runner. The fixture v2
repairs only the location of the literal `b.c` collision key in the
`three_member_chain` record; its selector, selected values, collision value,
and controls are unchanged. V1 and the earlier mutable-worktree observation
remain preserved outside this bundle.

The immutable main snapshot result is red by design. Its two minimal queries
`T | where ["p"]["n"] == 1` and `T | where ["p.n"] == 1` both read back as the
same flat `p.n` selector and produce identical SPL. The raw output and summary
are `main6711-v2-stdout.json` and `main6711-v2-result.json`.

The candidate replay is green: `candidate-recovery-v3-result.json` records
observed child exit 0, seven truth cases, two minimal-pair cases, and zero
assertion failures. `candidate-recovery-v3-stdout.json` and
`candidate-recovery-v3-stderr.txt` preserve the raw streams. The run used
candidate freeze v3
(`b06f5d3c5bcd9f25efc7fed03b87084ac241b5e496e8b0a8fc5fb1ce6f78da01`) and
recorded 377/377 source-file matches both before and after.

The first candidate wrapper run captured the same complete JSON output but
exited 1 while assigning zsh's read-only `status` variable, so the child exit
was unobserved. That receipt is retained as
`candidate-status-capture-failure.json`; it is not counted as a process pass.
The unchanged runner and fixture were replayed once with corrected status
capture. `recover-status-capture.py` is the capture script used for that
recovery. [manifest-v2.json](manifest-v2.json) records the final file hashes
and bounded result counts; `manifest-v1.json` is retained as the earlier
pending-state receipt.

The companion selected-corpus evidence is bounded:
[selected-corpus-v2.json](selected-corpus-v2.json),
[selected-coverage-v3.json](selected-coverage-v3.json),
[selected-coverage-v3-results.tsv](selected-coverage-v3-results.tsv), and
[selected-coverage-v3-bars.json](selected-coverage-v3-bars.json). The selected
coverage receipt has 45 conversions with zero self-check, panic, timeout,
engine, or exact-readback failures; its distribution is 5 exact, 9 notes, and
31 partial. These counts do not claim that every target supports the feature.
[extremal-v3-receipt.json](extremal-v3-receipt.json) records the focused
40-case extremal gate.

The primary documentation establishes the source accessor and target JSON
shapes, not live backend execution:

- [Kusto dynamic accessors](https://learn.microsoft.com/en-us/kusto/query/scalar-data-types/dynamic?view=microsoft-fabric) describe dictionary string subscripts, array indices, nested dynamic results, and cast guidance.
- [Kusto entity names](https://learn.microsoft.com/en-us/kusto/query/schema-entities/entity-names?view=azure-data-explorer) describes quoted identifiers and names containing dots.
- [Splunk Enterprise SPL 10.2 JSON functions](https://help.splunk.com/en/splunk-enterprise/spl-search-reference/10.2/evaluation-functions/json-functions) distinguishes path extraction from literal-key extraction and documents native return values.

The runner recognizes only `Field`, literal string/integer `Index` chains,
and explicit `toint`, `tostring`, and SPL `parse_json` wrappers. Its standard
JSON evaluator handles literal object-member lookup and nonnegative array
indices. The evidence says nothing about live Kusto or Splunk execution,
missing/null/coercion behavior, arbitrary Kusto dynamic-to-JSON equivalence,
depth/resource limits, or universal parser coverage. SPL fidelity notes and
carried source text remain visible in each raw result.
