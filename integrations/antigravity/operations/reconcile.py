"""Review interrupted Pro turns using operator-verified, operation-scoped evidence."""
import argparse
from contextlib import closing, contextmanager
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


@contextmanager
def locked_ledger(store):
    # The executing ACP holds this flock, including across a companion crash.
    uri = (store / ".persona-pro-sessions.sqlite").resolve().as_uri() + "?mode=rw"
    with (store / ".persona-agy.lock").open("a+b") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        with closing(sqlite3.connect(uri, uri=True)) as db, db:
            db.execute("BEGIN IMMEDIATE")
            yield db


def read_evidence(path):
    content = path.read_bytes()
    return json.loads(content), dict(path=str(path.resolve()), sha256=hashlib.sha256(content).hexdigest())


def delivery_conflict(db, raw, request, decision):
    if decision != "undelivered":
        return
    # All operation rows come from post-dispatch ACP session/update notifications.
    row = db.execute("SELECT kind,status FROM operations WHERE raw=? AND request=? LIMIT 1",
                     (raw, request)).fetchone()
    if row:
        return f"never_sent conflicts with recorded operation {row[0]}/{row[1]}"


def reconcile(store, raw, request, generation, evidence_path):
    with locked_ledger(store) as db:
        value, source = read_evidence(evidence_path)
        if (value.get("raw"), value.get("request"), value.get("generation")) != (raw, request, generation):
            raise ValueError("evidence identifies a different operation")
        result = decide(value)
        conflict = delivery_conflict(db, raw, request, result)
        if conflict:
            raise ValueError(conflict)
        row = db.execute("SELECT state FROM turns WHERE raw=? AND request=? AND generation=?",
                         (raw, request, generation)).fetchone()
        reference = json.dumps(source)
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


def confirm_all(store, evidence_path):
    """Review an offline snapshot. Only individually verified turns can leave inflight."""
    manifest, reference = read_evidence(evidence_path)
    if not isinstance(manifest, list):
        raise ValueError("expected a JSON array of turn evidence")
    reviewed = {}
    for entry in manifest:
        if not isinstance(entry, dict):
            raise ValueError("expected an object for each turn")
        key = tuple(entry.get(field) for field in ("raw", "request", "generation"))
        if not all(isinstance(part, str) and part for part in key) or key in reviewed:
            raise ValueError("missing or duplicate turn identity")
        reviewed[key] = decide(entry)
    result = dict(settled=0, retained=0)
    with locked_ledger(store) as db:
        for key in db.execute("SELECT raw, request, generation FROM turns WHERE state='inflight'").fetchall():
            decision = reviewed.get(key)
            conflict = delivery_conflict(db, *key[:2], decision)
            if conflict:
                result.setdefault("conflicts", []).append(dict(raw=key[0], request=key[1], generation=key[2], reason=conflict))
            if conflict or decision not in ("completed", "missing", "undelivered"):
                result["retained"] += 1
                continue
            evidence = json.dumps(dict(reference, source="confirm_all",
                                       outcome="executed" if decision == "completed" else "not_executed"))
            db.execute("UPDATE turns SET state='settled', evidence=? WHERE raw=? AND request=? "
                       "AND generation=? AND state='inflight'", (evidence, *key))
            db.execute("UPDATE starts SET ready=1 WHERE raw=? AND request=? AND ready=0", key[:2])
            result["settled"] += 1
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--confirm-all", action="store_true", help="review all inflight turns with a JSON evidence array")
    parser.add_argument("store", type=Path)
    parser.add_argument("operation", nargs="*", metavar="RAW REQUEST GENERATION")
    parser.add_argument("evidence", type=Path)
    args = parser.parse_args()
    if len(args.operation) != (0 if args.confirm_all else 3):
        parser.error("expected STORE EVIDENCE with --confirm-all, or STORE RAW REQUEST GENERATION EVIDENCE")
    try:
        if args.confirm_all:
            print(json.dumps(confirm_all(args.store, args.evidence)))
        else:
            print(reconcile(args.store, *args.operation, args.evidence))
    except (OSError, ValueError, sqlite3.Error) as error:
        parser.exit(1, f"Pro reconciliation: {error}\n")
