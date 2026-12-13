#!/usr/bin/env python3
"""Read the exact CI Node version from the real developer container image."""

import argparse
from pathlib import Path
import re


def node_version(dockerfile):
    stages = re.findall(r"^FROM\s+(\S+)(?:\s+AS\s+\S+)?\s*$", dockerfile, re.MULTILINE)
    node_stages = [stage for stage in stages if stage.startswith("node:")]
    match = re.fullmatch(
        r"node:((?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*))"
        r"-[a-z][a-z0-9.-]*@sha256:[a-f0-9]{64}",
        node_stages[0] if len(node_stages) == 1 and stages[-1] == node_stages[0] else "",
    )
    if not match:
        raise ValueError("Expected one final Node image with an exact version and SHA-256 digest")
    return match.group(1)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("dockerfile", nargs="?", type=Path,
                        default=Path(__file__).resolve().parents[1] / ".devcontainer/Dockerfile")
    parser.add_argument("--github-output", action="store_true")
    args = parser.parse_args()
    try:
        version = node_version(args.dockerfile.read_text(encoding="utf8"))
    except (OSError, ValueError) as error:
        parser.exit(1, f"{error}\n")
    print(f"version={version}" if args.github_output else version)


if __name__ == "__main__":
    main()
