#!/usr/bin/env python3
"""Run the finite semantic corpus from one immutable compiled test binary.

Examples (from the application root):
  python3 scripts/run-semantic-corpus.py --cases 10000 --shards 1 --report-dir /tmp/corpus-estimate
  python3 scripts/run-semantic-corpus.py --shards 16 --jobs 4 --workers 2 --report-dir /tmp/corpus-full --resume
  python3 scripts/run-semantic-corpus.py --cases 1512 --shards 1 --wasm public/engine.wasm --report-dir /tmp/corpus-wasm

All queries and results stay local. Reports contain only generated fixtures.
Completed shards are resumed only when the executable, artifact, seed, case
count and shard configuration match. Any gap or mismatch makes the run fail.
The million-case denominator includes native preservation and explicit target
capability and unverified-profile refusals, which reports count separately from
actual translations. Known source parser and unverified-profile limits remain
explicit report fields.
"""

import argparse
import concurrent.futures
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time


TOTAL = 1_376_256
SEED = 0x63726166746564
COUNTS = ("cases", "translations", "native_passthroughs", "capability_refusals", "unverified_profile_refusals", "implementation_gaps", "semantic_failures", "execution_failures", "null_domain_cases", "null_domain_assignments")


def sha256(path):
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def add_counts(target, source):
    for key in COUNTS:
        target[key] = target.get(key, 0) + source.get(key, 0)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--cases", type=int, default=TOTAL)
    parser.add_argument("--shards", type=int, default=16)
    parser.add_argument("--jobs", type=int, default=1)
    parser.add_argument("--workers", type=int, default=4)
    parser.add_argument("--seed", type=lambda text: int(text, 0), default=SEED)
    parser.add_argument("--report-dir", type=Path, required=True)
    parser.add_argument("--resume", action="store_true")
    parser.add_argument("--wasm", type=Path)
    parser.add_argument("--runtime", type=Path, default=Path("public/wasm_exec.js"))
    args = parser.parse_args()
    if not (1 <= args.cases <= TOTAL and 1 <= args.shards <= args.cases and 1 <= args.jobs <= 64 and 1 <= args.workers <= 64 and 0 <= args.seed < 2**64):
        parser.error("case, shard, job, worker or uint64 seed bounds are invalid")
    root = Path(__file__).resolve().parent.parent
    output = args.report_dir.resolve()
    output.mkdir(parents=True, exist_ok=True)
    # Freeze all compiled source, including untracked work, before building.
    # Never execute a long corpus against files changing in the shared checkout.
    snapshot = Path(tempfile.mkdtemp(prefix="source-snapshot-", dir=output))
    shutil.copytree(root / "engine", snapshot / "engine", ignore=shutil.ignore_patterns("*.test", "*.wasm", "__pycache__"))
    (snapshot / "scripts").mkdir()
    for name in ("corpus-wasm.cjs", "run-semantic-corpus.py"):
        shutil.copyfile(root / "scripts" / name, snapshot / "scripts" / name)
    manifest = {str(path.relative_to(snapshot)): sha256(path) for path in sorted(snapshot.rglob("*")) if path.is_file()}
    source_hash = hashlib.sha256(json.dumps(manifest, sort_keys=True, separators=(",", ":")).encode()).hexdigest()
    (output / "source-manifest.json").write_text(json.dumps({"SourceSHA256": source_hash, "Snapshot": str(snapshot), "Files": manifest}, indent=2, sort_keys=True) + "\n")
    executable = output / "engine-corpus.test"
    env = dict(os.environ, GOWORK="off")
    subprocess.run(["go", "test", "-c", "-trimpath", "-o", str(executable)], cwd=snapshot / "engine", env=env, check=True)
    executable_hash = sha256(executable)
    artifact = None
    runtime_file = args.runtime.resolve()
    if args.wasm:
        (snapshot / "artifacts").mkdir()
        artifact = snapshot / "artifacts/engine.wasm"
        runtime_snapshot = snapshot / "artifacts/wasm_exec.js"
        shutil.copyfile(args.wasm.resolve(), artifact)
        shutil.copyfile(runtime_file, runtime_snapshot)
        runtime_file = runtime_snapshot
    artifact_hash = sha256(artifact) if artifact else ""
    runtime_hash = sha256(runtime_file) if artifact else ""
    bridge_hash = sha256(snapshot / "scripts/corpus-wasm.cjs") if artifact else ""
    engine = "optimized-wasm" if artifact else "native"
    started = time.monotonic()

    def run_shard(shard):
        report_path = output / f"shard-{shard:04d}.json"
        expected = {
            "SchemaVersion": "5", "Oracle": "authored-finite-query-templates-v5-rich-pipelines",
            "CasesRequested": args.cases, "ShardIndex": shard, "Shards": args.shards,
            "Seed": hex(args.seed), "Engine": engine, "ArtifactSHA256": artifact_hash,
            "ExecutableSHA256": executable_hash,
            "SourceSHA256": source_hash,
            "RuntimeSHA256": runtime_hash, "BridgeSHA256": bridge_hash,
        }
        expected_cases = (args.cases + args.shards - 1 - shard) // args.shards
        if args.resume and report_path.exists():
            previous = json.loads(report_path.read_text())
            if all(previous.get(key) == value for key, value in expected.items()) and previous.get("cases") == expected_cases:
                return previous, "resumed"
        report_path.unlink(missing_ok=True)
        child_env = dict(env, QUERY_CORPUS="1", QUERY_CORPUS_CASES=str(args.cases),
                         QUERY_CORPUS_SHARDS=str(args.shards), QUERY_CORPUS_SHARD=str(shard),
                         QUERY_CORPUS_WORKERS=str(args.workers), QUERY_CORPUS_SEED=hex(args.seed),
                         QUERY_CORPUS_SOURCE_SHA256=source_hash,
                         QUERY_CORPUS_REPORT=str(report_path))
        # Ignore inherited optional bridge settings unless this invocation
        # explicitly selects an artifact, avoiding accidental engine changes.
        child_env.pop("QUERY_CORPUS_WASM", None)
        child_env.pop("QUERY_CORPUS_RUNTIME", None)
        if artifact:
            child_env["QUERY_CORPUS_WASM"] = str(artifact)
            child_env["QUERY_CORPUS_RUNTIME"] = str(runtime_file)
        with (output / f"shard-{shard:04d}.log").open("w") as log:
            result = subprocess.run([str(executable), "-test.run=^TestSemanticCorpusRun$", "-test.v", "-test.timeout=60m"],
                                    cwd=snapshot / "engine", env=child_env, stdout=log, stderr=subprocess.STDOUT)
        if not report_path.exists():
            raise RuntimeError(f"shard {shard} exited {result.returncode} without a complete report; see its log")
        report = json.loads(report_path.read_text())
        if not all(report.get(key) == value for key, value in expected.items()) or report.get("cases") != expected_cases:
            raise RuntimeError(f"shard {shard} report identity/count does not match this run")
        if result.returncode and not report.get("Failures"):
            raise RuntimeError(f"shard {shard} failed outside corpus assertions; see its log")
        return report, "executed"

    summary = {
        "SchemaVersion": "5", "Oracle": "authored-finite-query-templates-v5-rich-pipelines", "Seed": hex(args.seed),
        "CorpusCases": TOTAL, "CasesRequested": args.cases, "Shards": args.shards, "Engine": engine,
        "ExecutableSHA256": executable_hash, "ArtifactSHA256": artifact_hash, "Failures": 0,
        "SourceSHA256": source_hash, "SourceSnapshot": str(snapshot),
        "RuntimeSHA256": runtime_hash, "BridgeSHA256": bridge_hash,
        "Families": {}, "FailureSamples": [], "OracleDigestXORSHA256": "0" * 64,
        "Scope": "Finite authored predicates and rich pipelines (assignment order, aggregate defaults, UNION bags, lexical LET and bounded joins). Independent missing/null truth checks cover KQL, SPL WHERE/SEARCH and Sigma negation; legacy EQL/FQL/LEQL scalar-null profiles remain unverified. Not full language/backend coverage.",
        "KnownCoverageLimits": None,
    }
    with concurrent.futures.ThreadPoolExecutor(max_workers=args.jobs) as pool:
        futures = {pool.submit(run_shard, shard): shard for shard in range(args.shards)}
        for future in concurrent.futures.as_completed(futures):
            report, state = future.result()
            if summary["KnownCoverageLimits"] is None:
                summary["KnownCoverageLimits"] = report["KnownCoverageLimits"]
            elif summary["KnownCoverageLimits"] != report["KnownCoverageLimits"]:
                raise RuntimeError("shard coverage limitations do not match this run")
            add_counts(summary, report)
            summary["Failures"] += report["Failures"]
            summary["ParserVersions"] = report["ParserVersions"]
            summary["OracleDigestXORSHA256"] = f"{int(summary['OracleDigestXORSHA256'], 16) ^ int(report['OracleDigestXORSHA256'], 16):064x}"
            summary["FailureSamples"] = sorted(summary["FailureSamples"] + report["FailureSamples"], key=lambda item: item["Index"])[:20]
            for name, family in report["Families"].items():
                merged = summary["Families"].setdefault(name, {"source_target_matrix": {}, "template_variants": {}, "authored_capability_reasons": {}, "authored_profile_refusal_reasons": {}, "unverified_profile_assumptions": {}, "source_null_policies": {}, "authored_implementation_gaps": {}})
                add_counts(merged, family)
                for pair, counts in family["source_target_matrix"].items():
                    add_counts(merged["source_target_matrix"].setdefault(pair, {}), counts)
                for variant, count in family["template_variants"].items():
                    merged["template_variants"][variant] = merged["template_variants"].get(variant, 0) + count
                for reason, count in family["authored_capability_reasons"].items():
                    merged["authored_capability_reasons"][reason] = merged["authored_capability_reasons"].get(reason, 0) + count
                for category in ("authored_profile_refusal_reasons", "unverified_profile_assumptions", "source_null_policies", "authored_implementation_gaps"):
                    for reason, count in family[category].items():
                        merged[category][reason] = merged[category].get(reason, 0) + count
            print(f"corpus {state} shard={report['ShardIndex']}/{args.shards} cases={report['cases']} failures={report['Failures']} rate={report['CasesPerSecond']:.1f}/s", flush=True)
    summary["ElapsedSeconds"] = time.monotonic() - started
    summary["CasesPerSecond"] = summary["cases"] / summary["ElapsedSeconds"]
    summary["Complete"] = summary["cases"] == args.cases
    if not summary["Complete"]:
        raise RuntimeError("aggregated case count is incomplete")
    temporary = output / "summary.json.tmp"
    temporary.write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")
    temporary.replace(output / "summary.json")
    print(f"corpus complete cases={summary['cases']} translations={summary['translations']} native={summary['native_passthroughs']} capability-refusals={summary['capability_refusals']} unverified-profile-refusals={summary['unverified_profile_refusals']} null-domain-cases={summary['null_domain_cases']} null-assignments={summary['null_domain_assignments']} gaps={summary['implementation_gaps']} semantic-failures={summary['semantic_failures']} report={output / 'summary.json'}", flush=True)
    return 1 if summary["Failures"] else 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, RuntimeError, subprocess.CalledProcessError) as error:
        print(f"corpus runner: {error}", file=sys.stderr)
        sys.exit(2)
