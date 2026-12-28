import hashlib
import json
import os
from pathlib import Path
import subprocess
import time

a = Path(__file__).resolve().parent
c = Path('/Users/niels/Source/craftedsignal/.worktrees/query-converter-structured-field-20261228')
freeze = a.parent / 'candidate-freeze-v3.json'
assert hashlib.sha256(freeze.read_bytes()).hexdigest() == 'b06f5d3c5bcd9f25efc7fed03b87084ac241b5e496e8b0a8fc5fb1ce6f78da01'
expected = json.loads(freeze.read_text())['files']
def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()
def matches():
    return all(sha(c / path) == digest for path, digest in expected.items())
runner = a / 'main.go'
fixture = a / 'expectations-v2.json'
assert sha(runner) == 'ea93bab1b61301eb7b1c4d7df92bd04e00a4455f4fd912edccf6dc416265c1da'
assert sha(fixture) == 'a980fa2ab1cc656e7748653ae1cb9c09bccfadfa2eed013ced2c39b012e5b4e9'
assert matches()
command = ['/opt/homebrew/bin/go', 'run', '-mod=readonly', str(runner), str(fixture)]
receipt_path = a / 'candidate-recovery-v3-result.json'
stdout_path = a / 'candidate-recovery-v3-stdout.json'
stderr_path = a / 'candidate-recovery-v3-stderr.txt'
assert not receipt_path.exists() and not stdout_path.exists() and not stderr_path.exists()
start = time.monotonic()
with stdout_path.open('wb') as stdout, stderr_path.open('wb') as stderr:
    result = subprocess.run(command, cwd=c / 'engine', env={**os.environ, 'GOWORK': 'off'}, stdout=stdout, stderr=stderr)
report = json.loads(stdout_path.read_text())
receipt = {'classification': 'observed-child-status-recovery-after-shell-recorder-failure', 'prior_harness_failure': 'The first zsh wrapper exited 1 assigning its read-only status variable after the runner emitted complete JSON. Child status was unobserved, not a passing process claim. That evidence is retained separately.', 'command': command, 'cwd': str(c / 'engine'), 'environment': {'GOWORK': 'off'}, 'child_exit_code': result.returncode, 'elapsed_seconds': round(time.monotonic() - start, 3), 'failure_count': report['failure_count'], 'truth_cases': len(report['cases']), 'minimal_pair_cases': len(report['minimal_pair']), 'source_before_matches_freeze': True, 'source_after_matches_freeze': matches(), 'freeze_sha256': sha(freeze), 'oracle_sha256': sha(runner), 'fixture_sha256': sha(fixture), 'stdout_sha256': sha(stdout_path), 'stderr_sha256': sha(stderr_path), 'capture_script_sha256': sha(Path(__file__))}
receipt_path.write_text(json.dumps(receipt, indent=2) + '\n')
print(json.dumps(receipt))
assert result.returncode == 0 and report['failure_count'] == 0 and receipt['source_after_matches_freeze']
