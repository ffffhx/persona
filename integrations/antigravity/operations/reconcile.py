"""Review one interrupted Pro turn using operator-verified, operation-scoped evidence."""
import argparse
import fcntl
import hashlib
import json
from pathlib import Path
import sqlite3


def decide(evidence):
    if evidence.get("old_job") == "running" or evidence.get("receipt") == "pending":
        return "wait"
    references = evidence.get("references")
    if not isinstance(references, list) or not references or not all(isinstance(ref, str) and ref.strip() for ref in references):
        return "review"
    if evidence.get("old_job") != "terminated":
        return "review"
    if evidence.get("conflict") is not False or evidence.get("all_effects_checked") is not True:
        return "review"
    observed = (evidence.get("files"), evidence.get("receipt"))
    if evidence.get("delivery") == "never_sent":
        return "undelivered" if observed == ("absent", "absent") and evidence.get("preconditions_match") is True else "review"
    if observed == ("matched", "matched"):
        return "completed"
    if observed == ("absent", "absent") and evidence.get("preconditions_match") is True:
        return "missing"
    return "review"


def reconcile(store, raw, request, generation, evidence_path):
    # The reviewed journal is never modified under another companion's executing child.
    # Acquire the same lock first; the losing side never opens the account or submits work.
    with (store / ".persona-agy.lock").open("a+b") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        evidence = evidence_path.read_bytes()
        value = json.loads(evidence)
        if (value.get("raw"), value.get("request"), value.get("generation")) != (raw, request, generation):
            raise ValueError("evidence identifies a different operation")
        result = decide(value)
        uri = (store / ".persona-pro-sessions.sqlite").resolve().as_uri() + "?mode=rw"
        db = sqlite3.connect(uri, uri=True)
        try:
            with db:
                row = db.execute("SELECT state FROM turns WHERE raw=? AND request=? AND generation=?",
                                 (raw, request, generation)).fetchone()
                reference = json.dumps(dict(path=str(evidence_path.resolve()), sha256=hashlib.sha256(evidence).hexdigest()))
                if not row:
                    start = db.execute("SELECT raw,ready FROM starts WHERE request=? AND generation=?", (request, generation)).fetchone()
                    if not start or (start[0] or "-") != raw or start[1] == 1:
                        raise ValueError("unknown pending start or generation")
                    if result == "undelivered" and value.get("inventory_checked") is True:
                        if db.execute("SELECT 1 FROM turns WHERE request=? AND raw=?", (request, raw)).fetchone():
                            raise ValueError("a turn exists; reconcile its own generation first")
                        db.execute("INSERT INTO start_reviews(request,generation,evidence) VALUES(?,?,?)",
                                   (request, generation, reference))
                        if start[0] is None:
                            db.execute("DELETE FROM starts WHERE request=? AND ready=0", (request,))
                        else:
                            db.execute("UPDATE starts SET ready=-1 WHERE request=? AND ready=0", (request,))
                        return "undelivered"
                    return "wait" if result == "wait" else "review"
                if row[0] != "inflight":
                    db.execute("UPDATE starts SET ready=1 WHERE raw=? AND request=? AND ready=0", (raw, request))
                    return row[0]
                state = result if result in ("completed", "missing", "undelivered") else "inflight"
                db.execute("UPDATE turns SET state=?, evidence=? WHERE raw=? AND request=? AND generation=? AND state='inflight'",
                           (state, reference, raw, request, generation))
                if state != "inflight":
                    db.execute("UPDATE starts SET ready=1 WHERE raw=? AND request=? AND ready=0", (raw, request))
                return result
        finally:
            db.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("store", "raw", "request", "generation", "evidence"):
        parser.add_argument(name, type=Path if name in ("store", "evidence") else str)
    args = parser.parse_args()
    try:
        print(reconcile(args.store, args.raw, args.request, args.generation, args.evidence))
    except (OSError, ValueError, sqlite3.Error) as error:
        parser.exit(1, f"Pro reconciliation: {error}\n")
