"""Run identical offline Go benchmarks against two checkouts on one machine."""

import argparse
import json
import math
from pathlib import Path
from statistics import median
import subprocess
import tempfile


ROOT = Path(__file__).resolve().parents[1]
BENCH = Path("internal/app/search_bench_test.go")
CASES = ("Fusion/2x10", "Fusion/8x20", "Search/Hit", "Search/HitParallel", "Search/Refresh")
ROUNDS = 4


def parse(output):
    measurements = {}
    for line in output.splitlines():
        if not line.startswith("Benchmark"):
            continue
        name, iterations, ns, unit, size, byte_unit, allocs, alloc_unit = line.split()
        case = name.removeprefix("Benchmark").removesuffix("-4")
        elapsed = float(ns)
        if (not name.endswith("-4") or int(iterations) < 1 or case in measurements
                or not math.isfinite(elapsed) or elapsed <= 0
                or (unit, byte_unit, alloc_unit) != ("ns/op", "B/op", "allocs/op")):
            raise ValueError(f"invalid benchmark row: {line}")
        measurements[case] = elapsed, int(size), int(allocs)
    if measurements.keys() != set(CASES):
        raise ValueError(f"unexpected benchmark cases: {sorted(measurements)}")
    return measurements


def collect(base, output, work):
    # Use the candidate's fixture even if the base predates this benchmark.
    # Go's overlay leaves the checkout used for coverage untouched.
    overlay = work / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(base / BENCH): str(ROOT / BENCH)}}))
    for label, source in [("base", base), ("candidate", ROOT)]:
        cmd = ["go", "test", "-c", "-o", str(work / label)]
        if label == "base":
            cmd.append(f"-overlay={overlay}")
        subprocess.run(cmd + ["./internal/app"], cwd=source, check=True)

    samples = {"base": [], "candidate": []}
    for i in range(ROUNDS):
        # Reverse each pair to reduce warm-up and machine-load bias.
        for label in (("base", "candidate") if i % 2 == 0 else ("candidate", "base")):
            cmd = [str(work / label), "-test.run=^$", "-test.bench=^Benchmark(Fusion|Search)$",
                   "-test.benchmem", "-test.benchtime=250ms", "-test.cpu=4", "-test.timeout=90s"]
            log = output / f"{label}-{i+1}.txt"
            with log.open("w") as f:
                run = subprocess.run(cmd, cwd=work, stdout=f)
            if run.returncode:
                print(log.read_text())
                run.check_returncode()
            samples[label].append(parse(log.read_text()))
    return samples


def metrics(runs, case):
    return [median(values) for values in zip(*(run[case] for run in runs))]


def report(samples):
    print(f"### Search benchmarks (median of {ROUNDS} runs, GOMAXPROCS=4)\n")
    print("| Case | Base µs/op | Candidate µs/op | Time change | B/op (base → new) | Allocs/op (base → new) |")
    print("| --- | ---: | ---: | ---: | ---: | ---: |")
    for case in CASES:
        old, size, allocs = metrics(samples["base"], case)
        new, new_size, new_allocs = metrics(samples["candidate"], case)
        print(f"| {case} | {old/1000:.2f} | {new/1000:.2f} | {new/old-1:+.1%} | "
              f"{size:g} → {new_size:g} | {allocs:g} → {new_allocs:g} |")
    print("\nTiming is informational. Parallel time per operation measures inverse throughput.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    args.output.mkdir(exist_ok=True, parents=True)
    with tempfile.TemporaryDirectory() as tmp:
        report(collect(args.base.resolve(), args.output.resolve(), Path(tmp)))
