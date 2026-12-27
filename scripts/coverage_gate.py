"""Compare Go statement coverage without rounding either percentage."""

import argparse
from fractions import Fraction
from pathlib import Path
import re
import sys


# Measured with go test -race -count=1 on the original main (1b86156).
FLOOR = (1611, 2074)
BLOCK = re.compile(r"(.+:[0-9]+\.[0-9]+,[0-9]+\.[0-9]+) ([0-9]+) ([0-9]+)")


def read_profile(path):
    covered = total = 0
    seen = set()
    with path.open(encoding="utf-8") as f:
        if f.readline().strip() != "mode: atomic":
            raise ValueError(f"{path} must be a Go atomic coverage profile")
        for line, row in enumerate(f, 2):
            block = BLOCK.fullmatch(row.rstrip("\n"))
            if not block or block[1] in seen:
                raise ValueError(f"{path} line {line} is invalid or duplicated")
            seen.add(block[1])
            statements, visits = int(block[2]), int(block[3])
            total += statements
            if visits:
                covered += statements
    if not total:
        raise ValueError(f"{path} contains no statements")
    return covered, total


def compare(current, baseline):
    value = Fraction(*current)
    limit = max(Fraction(*FLOOR), Fraction(*baseline))
    passed = value >= limit
    print("### Go statement coverage\n")
    print("| Revision | Statements | Coverage |")
    print("| --- | ---: | ---: |")
    for label, pair in [("Floor", FLOOR), ("Base", baseline), ("Candidate", current)]:
        print(f"| {label} | {pair[0]}/{pair[1]} | {float(Fraction(*pair)):.4%} |")
    print(f"\n**{'Pass' if passed else 'Fail'}** ({float(value - limit) * 100:+.6f} pp vs required)")
    return passed


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("profile", type=Path)
    parser.add_argument("--base", type=Path, help="Profile of the target revision")
    args = parser.parse_args()
    try:
        baseline = read_profile(args.base) if args.base else FLOOR
        return 0 if compare(read_profile(args.profile), baseline) else 1
    except (OSError, ValueError) as error:
        print(f"Coverage check failed: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
