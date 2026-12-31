#!/usr/bin/env python3
"""Verdict for one cell of the targeted verification run.

Reads the `go test -json` stream of one command and its exit code, and decides the cell from the events of the
tests that were expected, never from the absence of a failure:

  packages mode  every top-level test the source of the given package directories declares must report exactly
                 one pass; every package must report its own pass. A test in a file with a build constraint fails
                 the cell unless --allow-constraints is given, and that flag is for a command run without -tags only:
                 then every file compiles, so the constraint excludes nothing.
  named mode     every expected <package dir>:<TestName> must be declared in that directory's source and report
                 exactly one pass; every package that holds one must report its own pass.

In both modes a failed or skipped test or subtest, a name without a result, a package without a result, an empty
expectation, a non-zero exit code and an unreadable stream each fail the cell. Standard library only.
"""
from __future__ import annotations

import argparse
import json
import os
import re
import sys
from collections import Counter
from pathlib import Path

FUNC = re.compile(r"^func (Test[A-Za-z0-9_]*)\(\s*\w+\s+\*testing\.T\s*\)", re.M)


def module_path(src: Path) -> str:
    for line in (src / "server" / "go.mod").read_text().splitlines():
        if line.startswith("module "):
            return line.split()[1]
    raise SystemExit("verdict: no module line in server/go.mod")


def declared(src: Path, rel: str) -> dict[str, list[str]]:
    """Top-level test names a package directory declares, with the files that put a build constraint on them."""
    names: dict[str, list[str]] = {}
    directory = src / "server" / rel
    for path in sorted(directory.glob("*_test.go")):
        text = path.read_text()
        constrained = [path.name] if re.search(r"^//go:build ", text, re.M) else []
        for name in FUNC.findall(text):
            if name != "TestMain":
                names.setdefault(name, []).extend(constrained)
    return names


def package_dirs(src: Path, roots: list[str]) -> list[str]:
    """The package directories under each root that hold a test file (`root/...` as go lists it)."""
    found = []
    for root in roots:
        base = src / "server" / root
        if not base.is_dir():
            raise SystemExit(f"verdict: {root} is not a directory of the tested commit")
        for directory in sorted({p.parent for p in base.rglob("*_test.go")}):
            found.append(str(directory.relative_to(src / "server")))
    return found


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--src", required=True, help="checkout of the tested commit")
    ap.add_argument("--json", required=True, help="the go test -json stream")
    ap.add_argument("--rc", required=True, help="file holding go test's exit code")
    ap.add_argument("--label", required=True, help="what this cell is, for the result lines")
    ap.add_argument("--packages", nargs="*", default=[], help="packages mode: roots, each read as root/...")
    ap.add_argument("--expect", nargs="*", default=[], help="named mode: <package dir>:<TestName>")
    ap.add_argument("--pin", nargs="*", default=[], help="<name prefix>=<number of declared tests with it>")
    ap.add_argument("--allow-constraints", action="store_true",
                    help="tests may sit in files with a build constraint; packages mode only when the command runs "
                         "without -tags (every file compiles), named mode when the tags compile the file")
    args = ap.parse_args()
    if bool(args.packages) == bool(args.expect):
        raise SystemExit("verdict: give --packages or --expect, not both and not neither")

    src = Path(args.src)
    module = module_path(src)
    problems: list[str] = []
    expected: dict[tuple[str, str], None] = {}

    if args.packages:
        for rel in package_dirs(src, args.packages):
            for name, constrained in declared(src, rel).items():
                if constrained and not args.allow_constraints:
                    problems.append(f"CONSTRAINED {rel} {name}: {','.join(constrained)} has a build constraint")
                expected[(f"{module}/{rel}", name)] = None
    else:
        for item in args.expect:
            rel, _, name = item.partition(":")
            names = declared(src, rel) if (src / "server" / rel).is_dir() else {}
            if name not in names:
                problems.append(f"MISSING-IN-SOURCE {rel} {name}")
            elif names[name] and not args.allow_constraints:
                problems.append(f"CONSTRAINED {rel} {name}: {','.join(names[name])} has a build constraint")
            expected[(f"{module}/{rel}", name)] = None

    if not expected:
        problems.append("EMPTY nothing was expected, so nothing can have passed")

    for pin in args.pin:
        prefix, _, want = pin.partition("=")
        have = sum(1 for _, name in expected if name.startswith(prefix))
        if str(have) != want:
            problems.append(f"PIN {prefix}: the source declares {have}, the plan says {want}")

    rc = "missing"
    if os.path.isfile(args.rc) and os.path.getsize(args.rc):
        rc = Path(args.rc).read_text().strip()

    results: Counter[tuple[str, str, str]] = Counter()      # (package, top-level test, action)
    sub_bad: list[str] = []
    package_result: dict[str, str] = {}
    unreadable = 0
    events = 0
    if os.path.isfile(args.json):
        with open(args.json, encoding="utf-8", errors="replace") as stream:
            for line in stream:
                line = line.strip()
                if not line:
                    continue
                try:
                    event = json.loads(line)
                except ValueError:
                    unreadable += 1
                    continue
                if not isinstance(event, dict):
                    unreadable += 1
                    continue
                events += 1
                action, package, test = event.get("Action"), event.get("Package", ""), event.get("Test")
                if action not in ("pass", "fail", "skip"):
                    continue
                if not test:
                    package_result[package] = action
                elif "/" in test:
                    if action != "pass":
                        sub_bad.append(f"SUBTEST-{action.upper()} {package} {test}")
                else:
                    results[(package, test, action)] += 1
    else:
        problems.append("NO-STREAM the go test output file does not exist")

    if rc != "0":
        problems.append(f"EXIT go test ended with {rc}")
    if unreadable:
        problems.append(f"UNREADABLE {unreadable} lines of the stream are not JSON events (a build error prints such lines)")
    problems.extend(sub_bad)

    lines = []
    for (package, name) in expected:
        passed, failed, skipped = (results[(package, name, a)] for a in ("pass", "fail", "skip"))
        state = "OK"
        if failed:
            state = "FAILED"
        elif skipped:
            state = "SKIPPED"
        elif passed == 0:
            state = "NO-RESULT"
        elif passed != 1:
            state = "WRONG-COUNT"
        lines.append(f"{state} {package.removeprefix(module + '/')} {name} pass={passed} fail={failed} skip={skipped}")
        if state != "OK":
            problems.append(lines[-1])

    for package in sorted({package for package, _ in expected}):
        result = package_result.get(package, "none")
        if result != "pass":
            problems.append(f"PACKAGE {package.removeprefix(module + '/')} result={result}")

    # A test that ran and is not expected is only possible in packages mode when the source reading is wrong.
    if args.packages:
        for (package, name, action), n in sorted(results.items()):
            if (package, name) not in expected:
                problems.append(f"UNEXPECTED {package.removeprefix(module + '/')} {name} {action} x{n}")

    verdict = "OK" if not problems else "NOT-OK"
    head = (f"RESULT {args.label} verdict={verdict} exit={rc} expected={len(expected)} "
            f"ok={sum(1 for l in lines if l.startswith('OK '))} events={events} problems={len(problems)}")
    out = [head, *[f"  {p}" for p in problems]]
    print("\n".join(out))
    if verdict == "OK":
        print("\n".join(f"  {l}" for l in lines))
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a", encoding="utf-8") as f:
            f.write("```\n" + "\n".join(out[:60]) + "\n```\n")
    return 0 if verdict == "OK" else 1


if __name__ == "__main__":
    sys.exit(main())
