#!/usr/bin/env python3
"""Summarize frozen parser conversion coverage and capability-ledger counts."""

from __future__ import annotations

import argparse
import hashlib
import json
import sys
from pathlib import Path
from typing import Any

LANGUAGES = ("eql", "fql", "kql", "leql", "sigma", "spl")
FIDELITY_BUCKETS = ("exact", "notes", "partial", "none", "unread")


def load_json(path: Path) -> Any:
    with path.open("r", encoding="utf-8") as source:
        return json.load(source)


def sha256(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as source:
        for chunk in iter(lambda: source.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def percent(numerator: int, denominator: int) -> str:
    return f"{100 * numerator / denominator:.1f}%" if denominator else "—"


def top_blockers(entries: list[dict[str, Any]], limit: int = 3) -> str:
    # Preserve the source's reason and what labels; do not infer new categories.
    ranked = sorted(entries, key=lambda item: (-int(item.get("queries", 0)), str(item.get("reason", "")), str(item.get("what", ""))))
    labels = []
    seen = set()
    for item in ranked:
        label = f"{item.get('reason', 'unknown')}:{item.get('what') or '(unspecified)'}"
        if label not in seen:
            labels.append(f"{label} ({int(item.get('queries', 0))})")
            seen.add(label)
        if len(labels) == limit:
            break
    return "; ".join(labels) if labels else "—"


def reference_subset(entry: dict[str, Any], keys: tuple[str, ...]) -> dict[str, Any]:
    """Keep stable references and short evidence labels, omitting large payloads."""
    return {key: entry[key] for key in keys if key in entry and entry[key] not in (None, "", [], {})}


def build_gap_register(coverage: dict[str, Any], ledger: dict[str, Any], coverage_path: Path, ledger_path: Path) -> tuple[dict[str, Any], str]:
    languages = LANGUAGES
    issues: list[str] = []
    categories: dict[tuple[str, str, str, str], dict[str, int]] = {}
    input_category_count = 0
    for direction, entries in coverage.get("blockers", {}).items():
        parts = direction.split(" → ")
        if len(parts) != 2:
            issues.append(f"invalid blocker direction {direction!r}")
            continue
        source, target = parts
        if source not in languages or target not in languages or source == target:
            issues.append(f"invalid blocker source/target in {direction!r}")
        for item in entries:
            input_category_count += 1
            reason = str(item.get("reason", ""))
            what = str(item.get("what", ""))
            key = (source, target, reason, what)
            occurrence = categories.setdefault(key, {"queries": 0, "sole": 0})
            occurrence["queries"] += int(item.get("queries", 0))
            occurrence["sole"] += int(item.get("sole", 0))

    expected_pairs = {f"{source} → {target}" for source in languages for target in languages if source != target}
    actual_pairs = set(coverage.get("blockers", {}))
    if len(actual_pairs) != 30 or actual_pairs != expected_pairs:
        issues.append(f"blocker direction set is not the 30-pair matrix (found {len(actual_pairs)} directions)")

    corpus_rows = []
    for source, target, reason, what in sorted(categories):
        identity = [source, target, reason, what]
        suffix = hashlib.sha256(json.dumps(identity, ensure_ascii=False, separators=(",", ":")).encode("utf-8")).hexdigest()[:16]
        corpus_rows.append({
            "id": f"corpus-blocker:{source}-to-{target}:{suffix}",
            "namespace": "coverage.blockers",
            "source": source,
            "target": target,
            "reason": reason,
            "what": what,
            "occurrences": categories[(source, target, reason, what)],
            "status": "needs-spec-admission",
        })

    completed = ledger.get("completed_gaps", [])
    closed = ledger.get("closed_candidates", [])
    if not isinstance(completed, list):
        issues.append("completed_gaps must be a list")
        completed = []
    if not isinstance(closed, list):
        issues.append("closed_candidates must be a list")
        closed = []
    ledger_rows: dict[str, list[dict[str, Any]]] = {}
    for namespace, entries in (("completed_gaps", completed), ("closed_candidates", closed)):
        ids = [entry.get("id") for entry in entries]
        if any(not isinstance(value, str) or not value for value in ids):
            issues.append(f"{namespace} contains a missing or invalid stable id")
        if len(ids) != len(set(ids)):
            issues.append(f"{namespace} contains duplicate stable ids")
        rows = []
        for entry in entries:
            rows.append({
                "id": entry.get("id"),
                "scope": entry.get("scope"),
                "evidence_refs": reference_subset(entry, (
                    "evidence", "evidence_files", "report", "root_proof", "integration_report",
                    "root_proof_sha256", "report_sha256", "artifact_hashes", "primary_sources",
                )),
                "publication_refs": reference_subset(entry, (
                    "pr", "prs", "toolkit_pr", "approved_head", "head", "tree", "approved_tree",
                    "main", "main_sha", "main_tree", "sha",
                )),
            })
        ledger_rows[namespace] = rows

    ledger_languages = ledger.get("languages", [])
    if not isinstance(ledger_languages, list):
        issues.append("languages must be a list")
        ledger_languages = []
    ledger_names = [item.get("language") for item in ledger_languages if isinstance(item, dict)]
    if len(ledger_names) != len(ledger_languages) or len(ledger_names) != len(set(ledger_names)):
        issues.append("languages contains a malformed entry or duplicate language identity")
    if set(ledger_names) != set(LANGUAGES) or len(ledger_names) != len(LANGUAGES):
        issues.append(f"language identities differ from the supported six-language set: {sorted(str(x) for x in ledger_names)}")
    languages_with_claims = sum(len(item.get("capabilities", [])) for item in ledger_languages if isinstance(item, dict) and isinstance(item.get("capabilities", []), list))

    corpus_ids = [row["id"] for row in corpus_rows]
    if len(corpus_ids) != len(set(corpus_ids)):
        issues.append("corpus_blockers contains duplicate stable ids")
    source_ids = {
        "completed_gaps": [entry.get("id") for entry in completed if isinstance(entry, dict)],
        "closed_candidates": [entry.get("id") for entry in closed if isinstance(entry, dict)],
    }
    for name in ("completed_gaps", "closed_candidates"):
        output_ids = [row["id"] for row in ledger_rows[name]]
        if output_ids != source_ids[name] or len(output_ids) != len(source_ids[name]):
            issues.append(f"{name} output does not preserve every input stable id in order")

    register = {
        "schema_version": 1,
        "inputs": {
            "coverage_file": str(coverage_path),
            "coverage_file_sha256": sha256(coverage_path),
            "ledger_file": str(ledger_path),
            "ledger_file_sha256": sha256(ledger_path),
        },
        "reconciliation": {
            "cov_01_status": "PARTIAL",
            "feature_inventory_complete": False,
            "native_overall_coverage_percent": None,
            "corpus_grades_are_separate": True,
            "corpus_blocker_occurrences_are_overlapping": True,
            "corpus_blockers_are_not_unique_semantic_defects": True,
            "ledger_namespaces_are_separate_denominators": True,
            "automatic_corpus_row_closure": False,
            "exact_original_cell_identity_reconciled": False,
            "spec_admission_reconciled": False,
        },
        "counts": {
            "languages": 6,
            "capability_claims": languages_with_claims,
            "directional_pairs": len(actual_pairs),
            "raw_coverage_blocker_categories": input_category_count,
            "corpus_blocker_rows": len(corpus_rows),
            "completed_gap_entries": len(completed),
            "closed_candidates": len(closed),
        },
        "validation": {
            "ok": not issues,
            "issues": issues,
            "checks": {
                "30_unique_directional_pairs": len(actual_pairs) == 30 and actual_pairs == expected_pairs,
                "all_input_categories_represented_once": input_category_count == sum(len(items) for items in coverage.get("blockers", {}).values()) and len(corpus_rows) == len(categories),
                "no_duplicate_ids_within_namespace": (
                    len(corpus_ids) == len(set(corpus_ids))
                    and all(len(source_ids[name]) == len(set(source_ids[name])) for name in source_ids)
                ),
                "six_language_identities_unique": len(ledger_names) == len(LANGUAGES) and len(ledger_names) == len(set(ledger_names)) and set(ledger_names) == set(LANGUAGES),
                "completed_gap_ids_preserved": [row["id"] for row in ledger_rows["completed_gaps"]] == source_ids["completed_gaps"],
                "closed_candidate_ids_preserved": [row["id"] for row in ledger_rows["closed_candidates"]] == source_ids["closed_candidates"],
                "ledger_namespace_counts_preserved": len(ledger_rows["completed_gaps"]) == len(completed) and len(ledger_rows["closed_candidates"]) == len(closed),
            },
        },
        "namespaces": {
            "coverage_blockers": corpus_rows,
            "completed_gaps": ledger_rows["completed_gaps"],
            "closed_candidates": ledger_rows["closed_candidates"],
        },
    }

    def cell(value: Any) -> str:
        return str(value if value is not None else "—").replace("|", "\\|").replace("\n", " ")

    lines = [
        "# Gap register and denominator backlog",
        "",
        "COV-01 remains **PARTIAL**. The full machine register is [gap-register.json](gap-register.json) and contains all blocker categories plus the complete completed-gap and closed-candidate namespaces.",
        "",
        "## Counters and unknowns",
        "",
        f"- {languages_with_claims} capability claims across 6 languages and 30 directional pairs.",
        f"- {len(corpus_rows)} directional corpus blocker categories; {input_category_count} input category entries.",
        f"- {len(completed)} completed-gap entries and {len(closed)} closed candidates, retained as separate ledger namespaces.",
        "- Feature inventory is incomplete; native overall coverage is unknown (`null`). Exact original cell identity and spec admission reconciliation remain open. Corpus grades remain separate.",
        "",
        "## Status policy",
        "",
        "Corpus rows are directional occurrence categories with status `needs-spec-admission`. Occurrences overlap across queries and categories and are not unique semantic defects or the completed-gap denominator. The projected ledger preserves completed and closed IDs in separate namespaces with a limited safe subset of publication references. Scopes and original evidence payloads are omitted. No corpus row closes through lexical similarity or count matching.",
        "",
        "## Top 20 corpus categories by overlapping query occurrences",
        "",
        "| Stable ID | Direction | Reason | What | Queries / sole |",
        "|---|---|---|---|---:|",
    ]
    top_categories = sorted(corpus_rows, key=lambda row: (-int(row["occurrences"]["queries"]), -int(row["occurrences"]["sole"]), row["id"]))[:20]
    for row in top_categories:
        occurrences = row["occurrences"]
        lines.append(f"| {row['id']} | {row['source']} → {row['target']} | {cell(row['reason'])} | {cell(row['what'] or '(unspecified)')} | {occurrences['queries']:,} / {occurrences['sole']:,} |")
    lines.extend([
        "",
        f"Complete register: [gap-register.json](gap-register.json) ({len(corpus_rows)} corpus categories, {len(completed)} completed gaps, {len(closed)} closed candidates). Coverage input SHA-256: `{register['inputs']['coverage_file_sha256']}`. Ledger input SHA-256: `{register['inputs']['ledger_file_sha256']}`.",
        "",
    ])
    return register, "\n".join(lines)


def build_reports(coverage_path: Path, ledger_path: Path) -> tuple[dict[str, Any], str]:
    coverage = load_json(coverage_path)
    ledger = load_json(ledger_path)
    pairs = coverage.get("pairs", [])
    total = coverage.get("total", {})
    names = [item.get("pair") for item in pairs]
    issues: list[str] = []
    if len(names) != len(set(names)):
        issues.append("conversion pair names are not unique")
    if len(pairs) != 30:
        issues.append(f"expected 30 ordered nonidentity pairs, found {len(pairs)}")

    expected_pair_names = {f"{src} → {dst}" for src in LANGUAGES for dst in LANGUAGES if src != dst}
    actual_pair_names = set(names)
    if actual_pair_names != expected_pair_names:
        missing = sorted(expected_pair_names - actual_pair_names)
        extra = sorted(actual_pair_names - expected_pair_names)
        issues.append(f"pair matrix mismatch (missing={missing}, extra={extra})")

    pair_conversions = sum(int(item.get("conversions", 0)) for item in pairs)
    pair_output = sum(int(item.get("output", 0)) for item in pairs)
    total_conversions = int(total.get("conversions", 0))
    total_output = int(total.get("output", 0))
    if pair_conversions != total_conversions:
        issues.append(f"pair conversions sum {pair_conversions} != total {total_conversions}")
    if pair_output != total_output:
        issues.append(f"pair output sum {pair_output} != total {total_output}")

    summed_fidelity = {
        bucket: sum(int(item.get("fidelity", {}).get(bucket, 0)) for item in pairs)
        for bucket in FIDELITY_BUCKETS
    }
    total_fidelity = {bucket: int(total.get("fidelity", {}).get(bucket, 0)) for bucket in FIDELITY_BUCKETS}
    for bucket in FIDELITY_BUCKETS:
        if summed_fidelity[bucket] != total_fidelity[bucket]:
            issues.append(f"pair {bucket} sum {summed_fidelity[bucket]} != total {total_fidelity[bucket]}")
    if sum(total_fidelity.values()) != total_conversions:
        issues.append(f"total fidelity buckets sum {sum(total_fidelity.values())} != conversions {total_conversions}")

    source_queries = coverage.get("run", {}).get("queries", {})
    if set(source_queries) != set(LANGUAGES):
        issues.append(f"source-query language set differs: {sorted(source_queries)}")
    source_query_count = sum(int(count) for count in source_queries.values())
    languages = ledger.get("languages", [])
    ledger_names = [entry.get("language") for entry in languages if isinstance(entry, dict)]
    if len(ledger_names) != len(languages) or len(ledger_names) != len(set(ledger_names)) or set(ledger_names) != set(LANGUAGES) or len(ledger_names) != len(LANGUAGES):
        issues.append(f"ledger language identities differ from the supported six-language set: {sorted(str(x) for x in ledger_names)}")
    capability_claims = sum(len(entry.get("capabilities", [])) for entry in languages if isinstance(entry, dict) and isinstance(entry.get("capabilities", []), list))

    summary = {
        "schema_version": 1,
        "inputs": {
            "coverage_file": str(coverage_path),
            "coverage_file_sha256": sha256(coverage_path),
            "ledger_file": str(ledger_path),
            "ledger_file_sha256": sha256(ledger_path),
        },
        "scope": "Bounded corpus conversion and capability-ledger report. These counts are not full language, native, or backend coverage.",
        "coverage": {
            "languages": list(LANGUAGES),
            "source_queries_by_language": {name: int(source_queries.get(name, 0)) for name in LANGUAGES},
            "source_queries": source_query_count,
            "ordered_nonidentity_pairs": len(pairs),
            "conversion_cases": total_conversions,
            "cases_with_output": total_output,
            "fidelity": total_fidelity,
            "panics": int(coverage.get("panics", 0)),
            "timeouts": int(coverage.get("timeouts", 0)),
            "engine_failures": int(coverage.get("engineFailures", 0)),
        },
        "ledger": {
            "capability_claims": capability_claims,
            "completed_gap_entries": len(ledger.get("completed_gaps", [])),
            "closed_candidates": len(ledger.get("closed_candidates", [])),
        },
        "validation": {
            "ok": not issues,
            "issues": issues,
            "checks": {
                "pair_names_unique": len(names) == len(set(names)),
                "pair_matrix_is_complete": actual_pair_names == expected_pair_names,
                "pair_conversions_match_total": pair_conversions == total_conversions,
                "pair_outputs_match_total": pair_output == total_output,
                "pair_fidelity_matches_total": summed_fidelity == total_fidelity,
                "fidelity_buckets_sum_to_conversions": sum(total_fidelity.values()) == total_conversions,
                "six_language_identities_unique": len(ledger_names) == len(LANGUAGES) and len(ledger_names) == len(set(ledger_names)) and set(ledger_names) == set(LANGUAGES),
            },
        },
    }

    ordered_pairs = sorted(pairs, key=lambda item: (str(item.get("pair", "")).split(" → ")[0], str(item.get("pair", "")).split(" → ")[1] if " → " in str(item.get("pair", "")) else ""))
    lines = [
        "# Bounded parser conversion coverage matrix",
        "",
        f"This frozen run covers **{source_query_count:,} source queries** from six corpora and **{total_conversions:,} conversion cases** across {len(pairs)} ordered nonidentity language pairs. {total_output:,} cases produced output.",
        "",
        "| Direction | Cases | Exact | Notes | Partial | None + unread | Output | Top existing blocker codes |",
        "|---|---:|---:|---:|---:|---:|---:|---|",
    ]
    for item in ordered_pairs:
        fidelity = item.get("fidelity", {})
        count = int(item.get("conversions", 0))
        unavailable = int(fidelity.get("none", 0)) + int(fidelity.get("unread", 0))
        blocker_text = top_blockers(coverage.get("blockers", {}).get(item.get("pair"), []))
        lines.append(
            f"| {item.get('pair', 'unknown')} | {count:,} | {percent(int(fidelity.get('exact', 0)), count)} | "
            f"{percent(int(fidelity.get('notes', 0)), count)} | {percent(int(fidelity.get('partial', 0)), count)} | "
            f"{percent(unavailable, count)} | {percent(int(item.get('output', 0)), count)} | {blocker_text} |"
        )
    lines.extend([
        "",
        "## Scope and limits",
        "",
        f"The ledger contains {capability_claims} capability claims, {len(ledger.get('completed_gaps', []))} completed-gap entries, and {len(ledger.get('closed_candidates', []))} closed candidates. Corpus membership and fidelity grades are bounded; output presence is not semantic proof. The capability ledger is a bounded source-evidence sample, not exhaustive conformance evidence. Blocker counts are overlapping occurrence counts, not unique defects or a gap denominator. The adjacent provenance records the converter revision and independent parser ledger snapshot used for this report.",
        "",
        f"Coverage input SHA-256: `{summary['inputs']['coverage_file_sha256']}`. Ledger input SHA-256: `{summary['inputs']['ledger_file_sha256']}`.",
        "",
    ])
    return summary, "\n".join(lines)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--coverage", required=True, type=Path, help="frozen conversion coverage JSON")
    parser.add_argument("--ledger", required=True, type=Path, help="parser capability ledger JSON")
    parser.add_argument("--out-dir", required=True, type=Path, help="directory for coverage-summary.json and coverage-matrix.md")
    args = parser.parse_args()

    try:
        summary, markdown = build_reports(args.coverage, args.ledger)
        register, backlog = build_gap_register(load_json(args.coverage), load_json(args.ledger), args.coverage, args.ledger)
    except (OSError, json.JSONDecodeError, KeyError, TypeError, ValueError) as error:
        print(f"coverage-report: {error}", file=sys.stderr)
        return 2

    args.out_dir.mkdir(parents=True, exist_ok=True)
    (args.out_dir / "coverage-summary.json").write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    (args.out_dir / "coverage-matrix.md").write_text(markdown, encoding="utf-8")
    (args.out_dir / "gap-register.json").write_text(json.dumps(register, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    (args.out_dir / "gap-backlog.md").write_text(backlog, encoding="utf-8")
    for issue in summary["validation"]["issues"]:
        print(f"validation mismatch: {issue}", file=sys.stderr)
    for issue in register["validation"]["issues"]:
        print(f"gap-register validation mismatch: {issue}", file=sys.stderr)
    print(f"wrote coverage and gap reports to {args.out_dir}")
    return 0 if summary["validation"]["ok"] and register["validation"]["ok"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
