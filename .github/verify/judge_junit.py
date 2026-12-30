#!/usr/bin/env python3
"""Judge the JUnit XML results of one test class by suite and case names. For the branch
verify/follow-ups-2f0839de46 alone; not for merging.

Passes only when the results directory holds exactly one result file, that file holds exactly one suite with the
expected name, the suite lists exactly the expected cases once each, and failures, errors and skips are zero both in
the suite's counters and on every case. None of these is a pass: no result file (the task never ran or was
interrupted), more than one result file or suite, a missing, extra or repeated case, a skip, a failure, an error.

Usage:
  judge_junit.py RESULTS_DIR --suite SUITE_NAME --case "case name" [--case ...]

RESULTS_DIR is the Gradle task's own result directory, for example
android/feature/chat/build/test-results/testDebugUnitTest. Only TEST-*.xml files directly inside it are read.
It writes only to stdout and, when set, to $GITHUB_STEP_SUMMARY. It makes no network request.
"""
import argparse
import glob
import os
import sys
import xml.etree.ElementTree as ET
from collections import Counter


def judge(results_dir, suite, cases):
    if len(set(cases)) != len(cases):
        return False, ["WRONG      the same --case was given twice"]
    files = sorted(glob.glob(os.path.join(results_dir, "TEST-*.xml")))
    if not files:
        return False, [f"MISSING    no TEST-*.xml in {results_dir}: the tests did not run to the end"]
    if len(files) != 1:
        return False, [f"EXTRA      {len(files)} result files in {results_dir}, expected exactly 1: "
                       + ", ".join(os.path.basename(path) for path in files)]
    path = files[0]
    try:
        root = ET.parse(path).getroot()
    except (ET.ParseError, OSError) as error:
        return False, [f"UNREADABLE {path}: {error}"]
    suites = [root] if root.tag == "testsuite" else list(root.iter("testsuite"))
    if len(suites) != 1:
        return False, [f"WRONG      {len(suites)} suites in {os.path.basename(path)}, expected exactly 1"]
    node = suites[0]
    ok, lines = True, [f"result file: {os.path.basename(path)}"]
    if node.get("name") != suite:
        ok = False
        lines.append(f"WRONG      suite is {node.get('name')!r}, expected {suite!r}")
    want = {"tests": len(cases), "failures": 0, "errors": 0, "skipped": 0}
    for key, expected in want.items():
        value = node.get(key)
        if value is None or not value.isdigit():
            ok = False
            lines.append(f"UNREADABLE counter {key}={value!r}")
        elif int(value) != expected:
            ok = False
            lines.append(f"WRONG      {key}={value}, expected {expected}")
    names, bad = Counter(), {}
    for case in node.iter("testcase"):
        name = case.get("name", "")
        names[name] += 1
        marks = [child.tag for child in case if child.tag in ("failure", "error", "skipped")]
        if marks:
            bad[name] = marks[0]
    for name in cases:
        if names[name] == 0:
            ok = False
            lines.append(f"MISSING    {name}")
        elif names[name] > 1:
            ok = False
            lines.append(f"REPEATED   {name}: listed {names[name]} times")
        elif name in bad:
            ok = False
            lines.append(f"{bad[name].upper():<10} {name}")
        else:
            lines.append(f"PASS       {name}")
    for name in sorted(set(names) - set(cases)):
        ok = False
        lines.append(f"EXTRA      {name}")
    return ok, lines


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("results_dir")
    parser.add_argument("--suite", required=True)
    parser.add_argument("--case", action="append", required=True)
    args = parser.parse_args(argv)
    ok, lines = judge(args.results_dir, args.suite, args.case)
    lines.append("RESULT: " + ("all named cases ran once and passed" if ok else "NOT PASSED"))
    text = "\n".join(lines)
    print(text)
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a", encoding="utf-8") as handle:
            handle.write("```\n" + text + "\n```\n")
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
