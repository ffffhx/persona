#!/usr/bin/env python3
"""Judge named Go tests from `go test -json` output. For the branch verify/follow-ups-2f0839de46 alone; not for
merging.

A named test passes only when the log holds exactly one "run" and exactly one "pass" event of its own, and the same
for each of its sub-tests. A test that is absent (not compiled, misspelt, filtered out), skipped, failed, repeated,
or left without a final event (timeout, panic, killed process) is not a pass. A non-zero `go test` exit status fails
the whole judgement even when every named test passed.

Usage:
  judge_go_tests.py LOG --go-exit N --expect PKG_SUFFIX:TestName[:MIN_PASSED_SUBTESTS] [--expect ...]

PKG_SUFFIX is matched against the end of the event's package path, for example
`internal/assistant/turnread`. It reads one local file and writes only to stdout and, when set, to
$GITHUB_STEP_SUMMARY. It makes no network request.
"""
import argparse
import json
import os
import sys


def parse_expect(value):
    parts = value.split(":")
    if len(parts) not in (2, 3) or not parts[0] or not parts[1].startswith("Test"):
        raise argparse.ArgumentTypeError("expected PKG_SUFFIX:TestName[:MIN_PASSED_SUBTESTS]")
    minimum = 0
    if len(parts) == 3:
        if not parts[2].isdigit():
            raise argparse.ArgumentTypeError("MIN_PASSED_SUBTESTS must be a non-negative integer")
        minimum = int(parts[2])
    return parts[0].strip("/"), parts[1], minimum


def read_events(path):
    events, noise = [], 0
    with open(path, encoding="utf-8", errors="replace") as handle:
        for line in handle:
            line = line.strip()
            if not line:
                continue
            try:
                event = json.loads(line)
            except ValueError:
                noise += 1
                continue
            if isinstance(event, dict) and "Action" in event:
                events.append(event)
            else:
                noise += 1
    return events, noise


def judge(events, package_suffix, name, minimum):
    """Return (verdict, detail). The verdict is PASS only on positive evidence."""
    own, subs = [], {}
    for event in events:
        package = str(event.get("Package", "")).rstrip("/")
        if package != package_suffix and not package.endswith("/" + package_suffix):
            continue
        test = event.get("Test")
        if test == name:
            own.append(event["Action"])
        elif isinstance(test, str) and test.startswith(name + "/"):
            subs.setdefault(test, []).append(event["Action"])
    if "run" not in own:
        return "MISSING", "no run event: not compiled, not selected, or the name does not exist"
    failed = sorted(sub for sub, actions in subs.items() if "fail" in actions)
    skipped = sorted(sub for sub, actions in subs.items() if "skip" in actions)
    if "fail" in own or failed:
        return "FAILED", "failed" + (": " + ", ".join(failed) if failed else "")
    if "skip" in own or skipped:
        return "SKIPPED", "skipped" + (": " + ", ".join(skipped) if skipped else "")
    if "pass" not in own:
        return "INCOMPLETE", "started but has no final event: timeout, panic or killed process"
    unfinished = sorted(sub for sub, actions in subs.items() if "pass" not in actions)
    if unfinished:
        return "INCOMPLETE", "sub-tests without a pass event: " + ", ".join(unfinished)
    # Exactly one run and one pass each: a test that ran or passed more than once is not the single result
    # this judgement is about.
    if own.count("run") != 1 or own.count("pass") != 1:
        return "REPEATED", f"{own.count('run')} run and {own.count('pass')} pass events, exactly 1 of each required"
    repeated = sorted(sub for sub, actions in subs.items() if actions.count("run") != 1 or actions.count("pass") != 1)
    if repeated:
        return "REPEATED", "sub-tests without exactly 1 run and 1 pass event: " + ", ".join(repeated)
    passed = len(subs)
    if passed < minimum:
        return "MISSING", f"{passed} sub-tests passed, at least {minimum} required"
    return "PASS", f"ran once and passed, {passed} sub-tests"


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("log")
    parser.add_argument("--go-exit", type=int, required=True, help="exit status of the go test command")
    parser.add_argument("--expect", action="append", type=parse_expect, required=True)
    args = parser.parse_args(argv)

    lines = []
    try:
        events, noise = read_events(args.log)
    except OSError as error:
        events, noise = [], 0
        lines.append(f"cannot read {args.log}: {error}")
    ok = bool(events)
    if not events:
        lines.append("no test events in the log: nothing ran")
    for package_suffix, name, minimum in args.expect:
        verdict, detail = judge(events, package_suffix, name, minimum)
        ok = ok and verdict == "PASS"
        lines.append(f"{verdict:<10} {package_suffix} {name}: {detail}")
    if args.go_exit != 0:
        ok = False
        lines.append(f"go test exited {args.go_exit}: not a pass, whatever the named tests show")
    if noise:
        lines.append(f"{noise} non-JSON or non-event lines ignored")
    lines.append("RESULT: " + ("all named tests ran and passed" if ok else "NOT PASSED"))
    text = "\n".join(lines)
    print(text)
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a", encoding="utf-8") as handle:
            handle.write("```\n" + text + "\n```\n")
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
