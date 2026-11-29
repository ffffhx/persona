import json
from pathlib import Path
import sqlite3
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

    def test_decision_is_bound_to_original_generation_and_consumed_once(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            db = sqlite3.connect(root / ".persona-pro-sessions.sqlite")
            with db:
                db.execute("CREATE TABLE turns(raw,request,generation,state,evidence)")
                db.execute("INSERT INTO turns VALUES('s','t','g','inflight',NULL)")
            file = root / "evidence.json"
            evidence = dict(raw="s", request="t", generation="g", old_job="running")
            file.write_text(json.dumps(evidence))
            self.assertEqual(reconcile(root, "s", "t", "g", file), "wait")
            with self.assertRaises(ValueError):
                reconcile(root, "s", "t", "wrong", file)
            evidence.update(old_job="terminated", files="matched", receipt="matched", references=["job-42"],
                            all_effects_checked=True, conflict=False)
            file.write_text(json.dumps(evidence))
            self.assertEqual(reconcile(root, "s", "t", "g", file), "completed")
            evidence.update(files="absent", receipt="absent", preconditions_match=True)
            file.write_text(json.dumps(evidence))
            self.assertEqual(reconcile(root, "s", "t", "g", file), "completed")
            db.close()


if __name__ == "__main__":
    unittest.main()
