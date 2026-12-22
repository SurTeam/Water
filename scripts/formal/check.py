"""Run from the Water root using ~/.venv/bin/python scripts/formal/check.py.

Discovers and runs:
  1. All `//go:build formal` Z3/SMT proof tests (`go test -tags=formal`).
  2. All pure-Go bounded exhaustive `*_proof_test.go` tests (without `-tags=formal`,
     verifying they run in standard `go test` with zero Z3 dependency).
"""
import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess

MODULE_PREFIX = "github.com/SurTeam/Water/"
GO_TEST_TIMEOUT = 120


def load_inventory():
    out = subprocess.check_output(
        ["go", "run", "scripts/formal/inventory.go"], text=True, timeout=60
    )
    return json.loads(out)


def run_go_suite(label, expected, tags=None):
    if not expected:
        raise SystemExit(f"{label}: no matching proof tests discovered")
    names = "|".join(sorted({name for _, name in expected}))
    packages = sorted({"./" + pkg for pkg, _ in expected})
    cmd = ["go", "test", "-count=1", "-json"]
    if tags:
        cmd.append(f"-tags={tags}")
    cmd.extend(["-run", f"^({names})$", *packages])
    run = subprocess.run(
        cmd,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
        timeout=GO_TEST_TIMEOUT,
    )
    passed = set()
    failed = []
    for line in run.stdout.splitlines():
        if not line.strip():
            continue
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            print(line)
            continue
        action = event.get("Action")
        if action in ("output", "build-output"):
            output = event.get("Output", "")
            if output:
                print(output, end="")
        elif action == "fail" and "Test" in event:
            pkg = event.get("Package", "").removeprefix(MODULE_PREFIX)
            failed.append((pkg, event["Test"]))
        elif action == "build-fail":
            failed.append((event.get("ImportPath", "<build>"), "<build>"))
        elif action == "pass" and "Test" in event:
            pkg = event.get("Package", "").removeprefix(MODULE_PREFIX)
            passed.add((pkg, event["Test"]))
    missing = sorted(expected - passed)
    if run.returncode or missing or failed:
        raise SystemExit(
            f"{label} failed (rc={run.returncode}, failed={failed}, missing={missing})"
        )
    print(f"{label}: verified {len(passed)} tests across {len(packages)} packages", flush=True)
    return len(passed)


def main():
    parser = argparse.ArgumentParser(description="Run Water formal SMT and bounded Go proof suites.")
    parser.add_argument(
        "--inventory",
        action="store_true",
        help="Print a summary of formal, bounded-proof, and regular Go test counts.",
    )
    parser.add_argument(
        "--allow-missing-z3",
        action="store_true",
        help="Skip //go:build formal Z3 proofs when z3 is absent unless WATER_REQUIRE_FORMAL=1.",
    )
    args = parser.parse_args()

    entries = load_inventory()
    formal_tests = set()
    bounded_proof_tests = set()
    regular_count = 0

    for path, meta in entries.items():
        pkg = str(Path(path).parent)
        tests = meta["tests"]
        if meta["formal_tag"]:
            for name in tests:
                formal_tests.add((pkg, name))
        elif path.endswith("_proof_test.go"):
            for name in tests:
                bounded_proof_tests.add((pkg, name))
        else:
            regular_count += len(tests)

    require_formal = os.environ.get("WATER_REQUIRE_FORMAL") == "1"
    z3_found = shutil.which("z3") is not None
    if z3_found:
        z3_passed = run_go_suite("Z3/SMT formal proofs (-tags=formal)", formal_tests, tags="formal")
    elif args.allow_missing_z3 and not require_formal:
        z3_passed = 0
        print(
            "SKIP Z3/SMT formal proofs: z3 not found in PATH "
            "(set WATER_REQUIRE_FORMAL=1 to require)",
            flush=True,
        )
    else:
        raise SystemExit("z3 not found in PATH; required for //go:build formal SMT proofs")

    bounded_passed = run_go_suite(
        "Pure-Go bounded proofs (default build)", bounded_proof_tests, tags=None
    )

    if args.inventory:
        print(
            f"Inventory: {len(formal_tests)} Z3 formal, "
            f"{len(bounded_proof_tests)} pure-Go bounded proofs, "
            f"{regular_count} standard Go unit/integration tests",
            flush=True,
        )
    z3_note = f"{z3_passed} Z3 SMT proofs (-tags=formal)" if z3_found else "0 Z3 SMT proofs (skipped: z3 missing)"
    print(f"PASS formal: {z3_note}, {bounded_passed} pure-Go bounded proofs", flush=True)


if __name__ == "__main__":
    try:
        main()
    except subprocess.TimeoutExpired as exc:
        raise SystemExit(f"timed out after {exc.timeout}s: {' '.join(exc.cmd)}")
