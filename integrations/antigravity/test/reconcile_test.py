import fcntl
import json
from pathlib import Path
import sqlite3
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "operations"))
from reconcile import decide, reconcile


class Reconciliation(unittest.TestCase):
    def test_decisions(self):
        complete = dict(old_job="terminated", files="matched", receipt="matched", references=["job-42"],
                        all_effects_checked=True, conflict=False)
        for changes, expected in [
            ({}, "completed"), ({"old_job": "running"}, "wait"), ({"receipt": "pending"}, "wait"),
            ({"delivery": "never_sent", "preconditions_match": True}, "review"),
            ({"files": "absent", "receipt": "absent", "delivery": "never_sent", "preconditions_match": True}, "undelivered"),
            ({"files": "partial"}, "review"), ({"references": []}, "review"), ({"conflict": True}, "review"),
            ({"files": "absent", "receipt": "absent", "preconditions_match": True}, "missing"),
            ({"files": "absent", "receipt": "unknown", "preconditions_match": True}, "review"),
        ]:
            with self.subTest(changes=changes):
                self.assertEqual(decide({**complete, **changes}), expected)

    def test_confirm_all_cli_checks_generation_evidence_and_exclusive_owner(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            db = sqlite3.connect(root / ".persona-pro-sessions.sqlite")
            with db:
                db.execute("CREATE TABLE operations(raw,request,operation,kind,status)")
                db.execute("CREATE TABLE starts(raw,request,generation,ready)")
                db.execute("CREATE TABLE turns(raw,request,generation,state,evidence)")
                for key in ("completed", "missing", "live", "unknown", "wrong-generation", "no-evidence"):
                    db.execute("INSERT INTO turns VALUES('s',?,'g','inflight',NULL)", (key,))
                    db.execute("INSERT INTO starts VALUES('s',?,'g',0)", (key,))
            example = dict(raw="s", generation="g", old_job="terminated", files="matched",
                           receipt="matched", references=["verified job"], all_effects_checked=True, conflict=False)
            manifest = root / "verified.json"
            manifest.write_text(json.dumps([
                dict(example, request="completed"),
                dict(example, request="missing", files="absent", receipt="absent", preconditions_match=True),
                dict(example, request="live", old_job="running"),
                dict(example, request="unknown", old_job="unknown"),
                dict(example, request="wrong-generation", generation="other"),
            ]))
            cli = [sys.executable, str(Path(__file__).resolve().parents[1] / "operations/reconcile.py"),
                   "--confirm-all", str(root), str(manifest)]
            with (root / ".persona-agy.lock").open("a+b") as owner:
                fcntl.flock(owner, fcntl.LOCK_EX)
                self.assertNotEqual(subprocess.run(cli, capture_output=True).returncode, 0)
                self.assertEqual(db.execute("SELECT count(*) FROM turns WHERE state='inflight'").fetchone(), (6,))
            with db:
                db.execute("INSERT INTO turns VALUES('s','conflict','g','inflight',NULL)")
                db.execute("INSERT INTO operations VALUES('s','conflict','cmd','execute','completed')")
            entries = json.loads(manifest.read_text())
            entries.append(dict(example, request="conflict", delivery="never_sent", files="absent",
                                receipt="absent", preconditions_match=True))
            manifest.write_text(json.dumps(entries))
            conflict = dict(raw="s", request="conflict", generation="g",
                            reason="never_sent conflicts with recorded operation execute/completed")
            self.assertEqual(json.loads(subprocess.check_output(cli)), dict(settled=2, retained=5, conflicts=[conflict]))
            self.assertEqual(db.execute("SELECT state,evidence FROM turns WHERE request='conflict'").fetchone(), ("inflight", None))
            self.assertEqual(json.loads(subprocess.check_output(cli)), dict(settled=0, retained=5, conflicts=[conflict]))
            outcomes = {k: json.loads(v)["outcome"] for k, v in db.execute(
                "SELECT request,evidence FROM turns WHERE state='settled'")}
            self.assertEqual(outcomes, dict(completed="executed", missing="not_executed"))
            self.assertEqual(db.execute("SELECT request FROM starts WHERE ready=1 ORDER BY request").fetchall(),
                             [("completed",), ("missing",)])
            db.close()

    def test_lost_start_requires_inventory_before_allowing_original_key(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            db = sqlite3.connect(root / ".persona-pro-sessions.sqlite")
            with db:
                db.execute("CREATE TABLE turns(raw,request,generation,state,evidence)")
                db.execute("CREATE TABLE operations(raw,request,operation,kind,status)")
                db.execute("CREATE TABLE starts(raw,request,generation,ready)")
                db.execute("CREATE TABLE start_reviews(request,generation,evidence)")
                db.execute("INSERT INTO starts VALUES(NULL,'task','owner/1',0)")
            file = root / "evidence.json"
            evidence = dict(raw="-", request="task", generation="owner/1", old_job="terminated",
                            files="absent", receipt="absent", references=["native inventory", "receipts"],
                            all_effects_checked=True, conflict=False, preconditions_match=True, delivery="never_sent")
            file.write_text(json.dumps(evidence))
            self.assertEqual(reconcile(root, "-", "task", "owner/1", file), "review")
            evidence["inventory_checked"] = True
            file.write_text(json.dumps(evidence))
            self.assertEqual(reconcile(root, "-", "task", "owner/1", file), "undelivered")
            self.assertEqual(db.execute("SELECT COUNT(*) FROM starts").fetchone(), (0,))
            self.assertEqual(db.execute("SELECT COUNT(*) FROM start_reviews").fetchone(), (1,))
            db.close()

    def test_decision_is_bound_to_original_generation_and_consumed_once(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            db = sqlite3.connect(root / ".persona-pro-sessions.sqlite")
            with db:
                db.execute("CREATE TABLE operations(raw,request,operation,kind,status)")
                db.execute("CREATE TABLE starts(raw,request,generation,ready)")
                db.execute("INSERT INTO starts VALUES('s','t','start-gen',0)")
                db.execute("CREATE TABLE turns(raw,request,generation,state,evidence)")
                db.execute("INSERT INTO turns VALUES('s','t','g','inflight',NULL)")
            file = root / "evidence.json"
            evidence = dict(raw="s", request="t", generation="g", old_job="running")
            file.write_text(json.dumps(evidence))
            self.assertEqual(reconcile(root, "s", "t", "g", file), "wait")
            self.assertEqual(db.execute("SELECT ready FROM starts").fetchone(), (0,))
            with self.assertRaises(ValueError):
                reconcile(root, "s", "t", "wrong", file)
            evidence.update(old_job="terminated", files="matched", receipt="matched", references=["job-42"],
                            all_effects_checked=True, conflict=False)
            file.write_text(json.dumps(evidence))
            self.assertEqual(reconcile(root, "s", "t", "g", file), "completed")
            self.assertEqual(db.execute("SELECT ready FROM starts").fetchone(), (1,))
            evidence.update(files="absent", receipt="absent", preconditions_match=True)
            file.write_text(json.dumps(evidence))
            self.assertEqual(reconcile(root, "s", "t", "g", file), "completed")
            db.close()


if __name__ == "__main__":
    unittest.main()
