"""Behavioral revert-to-red tests for LarkX IM Reliability Wave 2:
1. Edited message adding @me re-evaluation/re-trigger (live & history_only, muted groups, privacy exclusions, unrelated edits)
   and message recall cleanup (stripping mention/reply status, inbox settlement, reconnect non-resurrection, archive safety).
2. WS disconnect / silent stall / sustained 429 rate-limit / auth-expiry health observability (non-sensitive, grace window, reset).
"""
import asyncio
import contextlib
import io
import json
import os
import sys
import tempfile
import threading
import time
import types
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from test_connector import ME, Backend, Hub, message  # noqa: E402
from test_ws_receive import (  # noqa: E402
    FakeAuthExpired, LifecycleClient, _backend, _fake_modules, _frame, _message_raw, _packet, _push_request, _text_content,
)

from larkx_persona import real  # noqa: E402
from larkx_persona.connector import Connector  # noqa: E402
from larkx_persona.real import RateLimitedError  # noqa: E402
from larkx_persona.store import Store  # noqa: E402


class _FakeClock:
    def __init__(self, start=1700000000.0):
        self.now = float(start)

    def time(self):
        return self.now

    def advance(self, seconds):
        self.now += float(seconds)


class Wave2EditAndRecallTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.backend = Backend()
        self.hub = Hub()
        self.store = Store(os.path.join(self.dir.name, "larkx.db"))
        self.c = Connector(self.backend, self.store, self.hub)
        self.c._ready.set()
        self.backend.poll = "done"
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.addCleanup(self.c.close)

    def test_edit_adding_at_me_on_live_message_updates_preserves_seq_and_admits_muted_group(self):
        now = time.time()
        self.backend.chats["g_muted"] = {"name": "Muted Team", "last_position": 10, "mute": "muted"}
        self.backend.chats["g_other"] = {"name": "Other Team", "last_position": 1, "mute": "normal"}

        # 1. Ordinary live message stored in muted group; not admitted to inbox.
        self.assertTrue(self.c.on_message(message("m1", "g_muted", 10, kind="group", text="hello everyone", at=now - 20)))
        orig = self.store.message("m1")
        orig_seq = orig["seq"]
        self.assertFalse(orig["at_me"])
        self.assertFalse(orig["edited"])
        # Another chat advances seq further so we verify in-place seq preservation.
        self.assertTrue(self.c.on_message(message("m_other", "g_other", 1, kind="group", text="later", at=now - 10)))
        self.assertGreater(self.store.message("m_other")["seq"], orig_seq)
        # Mark muted group already read at position 10 before the edit (no active open thing).
        self.assertEqual([t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g_muted"], [])
        self.store.mark_chat_read("g_muted", 10)
        self.assertEqual(
            [t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g_muted" and not t.get("done")],
            [],
        )

        # 2. Message m1 is edited to add @me via structured mentions (display name).
        self.c._dirty.clear()
        edited = message("m1", "g_muted", 10, kind="group", text="@Alex please review this", at=now - 20)
        edited["mentions"] = [{"id": ME, "start": 0, "end": 5, "label": "@Alex"}]
        edited["edited"] = True
        edited["edited_at"] = now - 5
        self.assertFalse(self.c.on_message(edited))
        self.assertTrue(self.c._dirty.is_set(), "editing a stored message must wake hub collection")

        updated = self.store.message("m1")
        self.assertEqual(updated["seq"], orig_seq, "live edit must preserve monotonic seq in place")
        self.assertTrue(updated["at_me"])
        self.assertTrue(updated["edited"])
        self.assertGreater(updated["edited_at"], 0)
        self.assertGreater(updated["mention_added_at"], 0)
        self.assertEqual(updated["text"], "@Alex please review this")
        self.assertEqual(updated["mentions"][0]["id"], ME)

        # 3. Inbox admission re-evaluates and emits mention + stable ":mention" event even for muted & previously-read group.
        things = [t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g_muted"]
        self.assertEqual(len(things), 1)
        thing = things[0]
        self.assertEqual(thing["kind"], "mention")
        self.assertTrue(thing.get("mentioned"))
        self.assertEqual(thing["last"], "10")
        self.assertEqual(thing["last_text"], "@Alex please review this")
        self.assertEqual([e["id"] for e in thing.get("mention_events") or []], ["10:mention"])
        self.assertEqual(thing["mention_events"][0]["text"], "@Alex please review this")

    def test_edit_adding_at_me_on_history_only_message_promotes_with_fresh_seq(self):
        now = time.time()
        self.backend.chats["g_hist"] = {"name": "Archive Group", "last_position": 20, "mute": "muted"}
        self.store.touch_chat("g_hist", "group", now - 30)
        self.store.mute_chat("g_hist", "muted", now - 30)
        # Seed history_only=1 ordinary message + advance live archive cursor past another message.
        self.assertTrue(self.store.add_message(
            message("m_hist", "g_hist", 20, kind="group", text="old note", at=now - 30),
            "Alice", False, history_only=True,
        ))
        self.assertTrue(self.c.on_message(message("m_live", "d_other", 1, kind="dm", text="hi", at=now - 25)))
        arch1 = self.c.archive_changes({"cursor": "", "limit": 20})
        cursor_before = int(arch1["next"])
        self.assertEqual([t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g_hist"], [])

        # Live edit arrives adding @me -> promotes out of history_only with fresh seq > cursor_before.
        edited = message("m_hist", "g_hist", 20, kind="group", text="@Alex check old note", at=now - 30, at_me=True)
        edited["mentions"] = [{"id": ME, "start": 0, "end": 5, "label": "@Alex"}]
        self.assertTrue(self.c.on_message(edited))

        row = self.store.message("m_hist")
        self.assertEqual(row["history_only"], 0)
        self.assertGreater(row["seq"], cursor_before)
        self.assertTrue(row["at_me"])
        self.assertTrue(row["edited"])
        self.assertEqual(row["text"], "@Alex check old note")

        things = [t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g_hist"]
        self.assertEqual(len(things), 1)
        self.assertEqual(things[0]["kind"], "mention")
        self.assertTrue(things[0].get("mentioned"))

        # Archive cursor strictly advances and sees the promoted edited message.
        arch2 = self.c.archive_changes({"cursor": str(cursor_before), "limit": 20})
        archived_ids = [m["id"] for b in arch2["batches"] for m in b["messages"]]
        self.assertIn("m_hist", archived_ids)
        self.assertGreater(int(arch2["next"]), cursor_before)

    def test_edit_adding_at_me_respects_fail_closed_privacy_exclusions(self):
        now = time.time()
        self.c.inbox_exclude_chats = frozenset({"g_excl"})
        self.c.inbox_exclude_direct_chats = True
        self.backend.chats["g_excl"] = {"name": "Private Group", "last_position": 5, "mute": "muted"}
        self.backend.chats["c_unk"] = {"name": "Unknown Chat", "last_position": 6, "mute": "normal"}

        self.c.on_message(message("me1", "g_excl", 5, kind="group", text="draft", at=now - 10))
        unk_msg = message("me2", "c_unk", 6, kind="group", text="draft", at=now - 10)
        unk_msg["chat_kind_unknown"] = True
        self.c.on_message(unk_msg)

        # Edit both to add @me.
        self.c.on_message(message("me1", "g_excl", 5, kind="group", text="@Alex secret", at=now - 10, at_me=True))
        unk_edit = message("me2", "c_unk", 6, kind="group", text="@Alex secret", at=now - 10, at_me=True)
        unk_edit["chat_kind_unknown"] = True
        self.c.on_message(unk_edit)

        self.assertEqual(self.c.inbox_collect({})["things"], [])
        settled = self.c.inbox_settle({"threads": ["g_excl", "c_unk"]})["settled"]
        self.assertEqual(settled.get("g_excl"), "excluded")
        self.assertEqual(settled.get("c_unk"), "excluded")

    def test_unrelated_edits_do_not_trigger_spurious_mention_events(self):
        now = time.time()
        self.backend.chats["g1"] = {"name": "Normal Group", "last_position": 1, "mute": "normal"}
        self.backend.chats["g2"] = {"name": "Already Mentioned", "last_position": 2, "mute": "normal"}

        # Case A: ordinary message edited without adding @me.
        self.c.on_message(message("m1", "g1", 1, kind="group", text="typo", at=now - 10))
        self.c.on_message(message("m1", "g1", 1, kind="group", text="typo fixed", at=now - 10))
        row1 = self.store.message("m1")
        self.assertTrue(row1["edited"])
        self.assertFalse(row1["at_me"])
        self.assertEqual(row1["mention_added_at"], 0.0)
        t1 = [t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g1"][0]
        self.assertEqual(t1["kind"], "group")
        self.assertNotIn("mentioned", t1)
        self.assertNotIn("mention_events", t1)

        # Case B: initially @me message edited for a typo -> no ":mention" re-trigger event.
        self.c.on_message(message("m2", "g2", 2, kind="group", text="@Alex typo", at=now - 10, at_me=True))
        self.c.on_message(message("m2", "g2", 2, kind="group", text="@Alex typo fixed", at=now - 10, at_me=True))
        row2 = self.store.message("m2")
        self.assertTrue(row2["edited"])
        self.assertTrue(row2["at_me"])
        self.assertEqual(row2["mention_added_at"], 0.0)
        t2 = [t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g2"][0]
        self.assertEqual(t2["kind"], "mention")
        self.assertTrue(t2.get("mentioned"))
        self.assertNotIn("mention_events", t2)

    def test_recall_of_at_me_message_strips_mention_settles_inbox_and_blocks_reconnect_resurrection(self):
        now = time.time()
        self.backend.chats["g_rec"] = {"name": "Recall Group", "last_position": 10, "mute": "muted"}
        self.c.on_message(message("m10", "g_rec", 10, kind="group", text="@Alex urgent", at=now - 10, at_me=True))
        self.assertEqual(len([t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g_rec"]), 1)

        # Realtime recall arrives for m10.
        self.c._dirty.clear()
        recalled_msg = message("m10", "g_rec", 10, kind="group", text="@Alex urgent", at=now - 10, at_me=True)
        recalled_msg["recalled"] = True
        self.assertFalse(self.c.on_message(recalled_msg))
        self.assertTrue(self.c._dirty.is_set())

        row = self.store.message("m10")
        self.assertTrue(row["recalled"])
        self.assertFalse(row["at_me"])
        self.assertEqual(row["mentions"], [])
        self.assertEqual(row["mention_added_at"], 0.0)

        # No longer in inbox_collect or snapshot_get; inbox_settle closes open thread; archive_changes skips recalled row cleanly.
        self.assertEqual([t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g_rec"], [])
        snap = self.c.snapshot_get({})["chats"]
        self.assertEqual([c for c in snap["at_me"] if c["name"] == "Recall Group"], [])
        self.assertEqual(self.c.inbox_settle({"threads": ["g_rec"]})["settled"].get("g_rec"), "recalled")

        arch = self.c.archive_changes({"cursor": "", "limit": 20})
        archived_ids = [m["id"] for b in arch["batches"] for m in b["messages"]]
        self.assertNotIn("m10", archived_ids)
        self.assertEqual(int(arch["next"]), row["seq"])

        # Reconnect / sync replay (even a stale non-recalled copy) must never resurrect the recalled @me.
        self.c.on_message(
            message("m10", "g_rec", 10, kind="group", text="@Alex urgent", at=now - 10, at_me=True),
            from_history_sync=True,
        )
        row_after = self.store.message("m10")
        self.assertTrue(row_after["recalled"])
        self.assertFalse(row_after["at_me"])
        self.assertEqual([t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g_rec"], [])

    def test_recall_of_reply_to_me_in_muted_group_clears_direct_reply_admission(self):
        now = time.time()
        self.backend.chats["g_rep"] = {"name": "Muted Reply", "last_position": 2, "mute": "muted"}
        self.c.on_message(message("m1", "g_rep", 1, kind="group", sender=ME, text="my update", at=now - 30))
        self.c.on_message(message("m2", "g_rep", 2, kind="group", sender="u_a", parent="m1", text="wait a sec", at=now - 20))
        self.assertEqual(len([t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g_rep" and not t.get("done")]), 1)

        # Recall the direct reply m2.
        rec = message("m2", "g_rep", 2, kind="group", sender="u_a", parent="m1", text="wait a sec", at=now - 20)
        rec["recalled"] = True
        self.c.on_message(rec)

        active = [t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g_rep" and not t.get("done")]
        self.assertEqual(active, [])
        self.assertEqual(self.c.inbox_settle({"threads": ["g_rep"]})["settled"].get("g_rep"), "replied")

    def test_archive_history_excludes_recalled_and_deleted_and_legacy_db_scrub(self):
        """W2-R1-01 & W2-R1-14: archive_history must skip recalled/deleted rows while preserving positions,
        and opening a legacy DB scrubs stale mention metadata on already-recalled/deleted rows."""
        now = time.time()
        self.backend.chats["g_hist_rec"] = {"name": "Confidential", "last_position": 3, "mute": "normal"}
        self.c.on_message(message("m1", "g_hist_rec", 1, kind="group", text="TOP_SECRET_RECALLED", at=now - 30))
        self.c.on_message(message("m2", "g_hist_rec", 2, kind="group", text="TOP_SECRET_DELETED", at=now - 20))
        self.c.on_message(message("m3", "g_hist_rec", 3, kind="group", text="public note", at=now - 10))
        self.store.mark_recalled("m1")
        self.store.mark_deleted("m2")

        res = self.c.archive_history({"chat": "g_hist_rec", "before": "4", "limit": 10})
        exported_ids = [m["id"] for m in res["messages"]]
        exported_text = " ".join(m.get("text") or "" for m in res["messages"])
        self.assertEqual(exported_ids, ["m3"])
        self.assertNotIn("TOP_SECRET_RECALLED", exported_text)
        self.assertNotIn("TOP_SECRET_DELETED", exported_text)
        self.assertTrue(res.get("local_only"), "recalled/deleted positions must still count as covered locally")
        res_newest = self.c.archive_history({"chat": "g_hist_rec", "limit": 10})
        self.assertEqual([m["id"] for m in res_newest["messages"]], ["m3"])

        # W2-R1-14: simulate a legacy DB with stale at_me=1 on a recalled row and reopen Store.
        legacy_path = os.path.join(self.dir.name, "legacy_recalled.db")
        s1 = Store(legacy_path)
        s1.add_message(message("leg1", "g1", 1, kind="group", text="@Alex old", at=now - 10, at_me=True), "Alice", False)
        s1._do("UPDATE messages SET recalled = 1, at_me = 1, mentions = '[{\"id\":\"me\"}]' WHERE id = 'leg1'")
        s1.close()
        s2 = Store(legacy_path)
        self.addCleanup(s2.close)
        scrubbed = s2.message("leg1")
        self.assertTrue(scrubbed["recalled"])
        self.assertFalse(scrubbed["at_me"])
        self.assertEqual(scrubbed["mentions"], [])

    def test_recalling_latest_message_emits_recalled_cursors_on_surviving_message(self):
        """W2-R1-02 (Python half): recalling msg 101 behind ordinary msg 100 reports recalled_cursors=['101']."""
        now = time.time()
        self.backend.chats["g_norm"] = {"name": "Normal Group", "last_position": 101, "mute": "normal"}
        self.c.on_message(message("m100", "g_norm", 100, kind="group", text="ordinary earlier", at=now - 20))
        self.c.on_message(message("m101", "g_norm", 101, kind="group", text="@Alex urgent", at=now - 10, at_me=True))
        rec = message("m101", "g_norm", 101, kind="group", text="@Alex urgent", at=now - 10, at_me=True)
        rec["recalled"] = True
        self.c.on_message(rec)

        things = [t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g_norm"]
        self.assertEqual(len(things), 1)
        self.assertEqual(things[0]["last"], "100")
        self.assertEqual(things[0]["kind"], "group")
        self.assertEqual(things[0].get("recalled_cursors"), ["101"])

    def test_edit_adding_at_me_after_earlier_owner_reply_is_not_settled_until_post_edit_reply(self):
        """W2-R1-04: an owner message posted before an edit added @me must not settle the new mention."""
        now = time.time()
        self.backend.chats["g_ord"] = {"name": "Order Group", "last_position": 2, "mute": "muted"}
        # 10:00 ordinary message, 10:01 owner message, 10:02 Alice edits 10:00 message to add @me.
        self.c.on_message(message("m1", "g_ord", 1, kind="group", sender="u_a", text="status", at=now - 120))
        orig_seq = self.store.message("m1")["seq"]
        orig_at = self.store.message("m1")["at"]
        self.c.on_message(message("m2", "g_ord", 2, kind="group", sender=ME, text="ack earlier", at=now - 60))

        edited = message("m1", "g_ord", 1, kind="group", sender="u_a", text="@Alex need your input", at=now - 120, at_me=True)
        edited["edited"] = True
        edited["edited_at"] = now - 10
        self.c.on_message(edited)

        row = self.store.message("m1")
        self.assertEqual(row["seq"], orig_seq)
        self.assertEqual(row["at"], orig_at)
        self.assertGreater(row["mention_added_at"], now - 60)

        things = [t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g_ord"]
        self.assertEqual(len(things), 1)
        self.assertEqual(things[0]["kind"], "mention")
        self.assertNotIn("done", things[0])
        self.assertTrue(things[0].get("mentioned"))
        self.assertEqual([e["id"] for e in things[0].get("mention_events") or []], ["1:mention"])
        self.assertEqual(self.c.inbox_settle({"threads": ["g_ord"]})["settled"], {})

        # Once the owner replies AFTER the edit (10:03), both collect and settle close it cleanly.
        self.c.on_message(message("m3", "g_ord", 3, kind="group", sender=ME, text="on it now", at=now))
        things_after = [t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g_ord"]
        self.assertEqual(len(things_after), 1)
        self.assertEqual(things_after[0].get("done"), "replied")
        self.assertEqual(self.c.inbox_settle({"threads": ["g_ord"]})["settled"].get("g_ord"), "replied")

    def test_edit_adding_at_me_survives_immediate_remote_read_state_settle_until_post_edit_ack(self):
        """W2-R1-05: an existing read_position at the edited message must not cancel the new @me on settle."""
        now = time.time()
        self.backend.chats["g_read"] = {"name": "Read Group", "last_position": 10, "mute": "muted"}
        self.c.on_message(message("m10", "g_read", 10, kind="group", text="old", at=now - 60))
        self.store.mark_chat_read("g_read", 10)

        edited = message("m10", "g_read", 10, kind="group", text="@Alex please look", at=now - 60, at_me=True)
        edited["edited"] = True
        edited["edited_at"] = now + 5
        self.c.on_message(edited)

        things = [t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g_read"]
        self.assertEqual(len(things), 1)
        self.assertEqual(things[0]["kind"], "mention")
        self.assertNotIn("done", things[0])

        # Immediate settle refreshes remote read state still reporting read_position=10, last_position=10, unread=0.
        remote_state = {
            "g_read": {
                "id": "g_read", "kind": "group", "mute": "muted",
                "read_position": 10, "last_position": 10, "unread": 0, "done": False, "last_at": now - 60,
            }
        }
        self.backend.chat_read_states = lambda ids: dict(remote_state)
        self.assertEqual(self.c.inbox_settle({"threads": ["g_read"]})["settled"], {})
        # A subsequent collect after remote read_state refresh must STILL keep the mention open.
        things2 = [t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g_read"]
        self.assertEqual(len(things2), 1)
        self.assertNotIn("done", things2[0])

        # Once read_position advances past the pre-edit receipt (post-edit acknowledgement), settle closes it.
        remote_state["g_read"]["read_position"] = 11
        remote_state["g_read"]["last_position"] = 11
        self.assertEqual(self.c.inbox_settle({"threads": ["g_read"]})["settled"].get("g_read"), "read")

    def test_reconnect_reconciles_edited_at_me_without_position_gap_and_protects_against_stale_preview(self):
        """W2-R1-07: reconnect must pull has_at_me chats even when last_position==sync_position, and an
        unversioned stale feed preview must never overwrite a confirmed newer edited mention."""
        now = time.time()
        self.backend.chats["g_recon"] = {"name": "Reconnect Group", "last_position": 101, "mute": "muted"}
        self.c.on_message(message("m100", "g_recon", 100, kind="group", text="ordinary 100", at=now - 40))
        self.c.on_message(message("m101", "g_recon", 101, kind="group", text="ordinary 101", at=now - 30))
        self.assertEqual(self.store.sync_position("g_recon"), 101)
        self.assertEqual(self.store.sync_gaps("g_recon"), [])

        # Offline, m100 is edited to add @me; feed reports last_position=101 (no gap!) and has_at_me=True.
        edited_100 = message("m100", "g_recon", 100, kind="group", text="@Alex edited offline", at=now - 40, at_me=True)
        edited_100["edited"] = True
        edited_100["edited_at"] = now - 5
        pulled_calls = []

        def fake_history(chat, positions):
            pulled_calls.append((chat, list(positions)))
            return [edited_100]

        self.backend.history = fake_history
        self.backend.feed_cards = lambda **kw: {
            "chats": [{
                "id": "g_recon", "name": "Reconnect Group", "kind": "group", "mute": "muted",
                "last_position": 101, "read_position": 99, "unread": 2, "has_at_me": True, "last_at": now - 5,
            }],
            # Include a stale unversioned preview for m100 with original text & at_me=False to test protection!
            "messages": [message("m100", "g_recon", 100, kind="group", text="ordinary 100", at=now - 40, at_me=False)],
        }
        self.c._sync_feed_on_connect()
        self.assertTrue(pulled_calls, "reconnect must pull recent window when feed indicates has_at_me with no local mention")
        row = self.store.message("m100")
        self.assertTrue(row["at_me"], "unversioned stale preview must not overwrite confirmed edited @me")
        self.assertEqual(row["text"], "@Alex edited offline")
        self.assertGreater(row["mention_added_at"], 0)

    def test_excluded_chat_edited_at_me_is_hidden_from_local_and_remote_mention_search(self):
        """W2-R1-10: excluded chats must not leak via local or remote larkx_search_messages(at_me=True)."""
        now = time.time()
        self.c.inbox_exclude_chats = frozenset({"g_secret"})
        self.backend.chats["g_secret"] = {"name": "Secret", "last_position": 1, "mute": "normal"}
        self.backend.chats["g_public"] = {"name": "Public", "last_position": 1, "mute": "normal"}
        self.c.on_message(message("ms1", "g_secret", 1, kind="group", text="draft", at=now - 20))
        self.c.on_message(message("ms1", "g_secret", 1, kind="group", text="@Alex secret ping", at=now - 20, at_me=True))
        self.c.on_message(message("mp1", "g_public", 1, kind="group", text="@Alex public ping", at=now - 10, at_me=True))

        local_res = json.loads(self.c.tools_call({
            "name": "larkx_search_messages",
            "args": {"at_me": True, "cursor": "local:0"},
        })["text"])
        self.assertEqual([h["chat"] for h in local_res["hits"]], ["g_public"])

        self.backend.search_messages = lambda *a, **kw: {
            "hits": [
                {"id": "ms1", "chat": "g_secret", "position": 1, "sender": "u_a", "text": "@Alex secret ping", "at": now - 20},
                {"id": "mp1", "chat": "g_public", "position": 1, "sender": "u_a", "text": "@Alex public ping", "at": now - 10},
            ],
            "more": False,
        }
        remote_res = json.loads(self.c.tools_call({
            "name": "larkx_search_messages",
            "args": {"at_me": True},
        })["text"])
        self.assertEqual([h["chat"] for h in remote_res["hits"]], ["g_public"])

        direct_excl = json.loads(self.c.tools_call({
            "name": "larkx_search_messages",
            "args": {"chat": "g_secret", "at_me": True},
        })["text"])
        self.assertEqual(direct_excl["hits"], [])

    def test_recalled_owner_parent_does_not_qualify_child_reply_in_muted_group(self):
        """W2-R1-11: a child reply whose owner parent message was recalled must not qualify as reply_to_me."""
        now = time.time()
        self.backend.chats["g_par"] = {"name": "Muted Parent", "last_position": 2, "mute": "muted"}
        self.c.on_message(message("mp", "g_par", 1, kind="group", sender=ME, text="my msg", at=now - 30))
        self.c.on_message(message("mc", "g_par", 2, kind="group", sender="u_a", parent="mp", text="reply", at=now - 20))
        self.store.mark_recalled("mp")
        self.assertEqual([t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g_par"], [])


class _HangingWS:
    """Async WS that connects cleanly and yields no frames while advancing a virtual clock on stall checks."""
    def __init__(self, clock, advance_per_wait=200.0):
        self._clock = clock
        self._advance = advance_per_wait

    async def __aenter__(self):
        return self

    async def __aexit__(self, *args):
        return False

    def __aiter__(self):
        return self

    async def __anext__(self):
        await asyncio.sleep(10)
        raise StopAsyncIteration


class Wave2ConnectionHealthTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.clock = _FakeClock()

    def _new_connector(self, backend=None):
        be = backend or Backend()
        hub = Hub()
        store = Store(os.path.join(self.dir.name, "health_%d.db" % int(self.clock.now)))
        c = Connector(be, store, hub)
        c._now = self.clock.time
        c._ready.set()
        be.poll = "done"
        self.assertTrue(c.login_step({"step": "scan"})["done"])
        self.addCleanup(c.close)
        return c, be

    def test_prolonged_ws_disconnect_respects_grace_window_and_resets_on_recovery(self):
        c, _ = self._new_connector()
        st_ok = c.status({})
        self.assertIn("sync_health", st_ok)
        self.assertEqual(st_ok["sync_health"][0]["state"], "healthy")

        # Brief disconnect (30s < WS_DISCONNECT_GRACE_SECONDS): non-sustained.
        grace = getattr(real, "WS_DISCONNECT_GRACE_SECONDS", 120)
        c._on_link("down")
        self.clock.advance(30)
        st_brief = c.status({})
        sh = st_brief["sync_health"][0]
        self.assertEqual(sh["channel"], "im")
        self.assertEqual(sh["stage"], "inbox_account")
        self.assertEqual(sh["state"], "partial_failure")
        self.assertEqual(sh["code"], "failed")
        self.assertFalse(sh.get("sustained", False))
        self.assertIn("failure_since", sh)

        # Prolonged disconnect (>= WS_DISCONNECT_GRACE_SECONDS): becomes sustained.
        self.clock.advance(grace)
        st_long = c.status({})
        sh_long = st_long["sync_health"][0]
        self.assertEqual(sh_long["state"], "partial_failure")
        self.assertEqual(sh_long["code"], "failed")
        self.assertTrue(sh_long.get("sustained"))

        # Recovery resets health cleanly.
        c._on_link("up")
        st_rec = c.status({})
        sh_rec = st_rec["sync_health"][0]
        self.assertEqual(sh_rec["state"], "healthy")
        self.assertNotIn("code", sh_rec)
        self.assertNotIn("failure_since", sh_rec)
        self.assertFalse(sh_rec.get("sustained", False))

    def test_real_backend_silent_stall_breaks_socket_and_surfaces_timeout(self):
        modules, _, _ = _fake_modules()
        backend = _backend()
        backend._now = self.clock.time
        backend._ws_stall_seconds = 180
        client = LifecycleClient()
        backend._client = client
        ws = _HangingWS(self.clock)
        modules["websockets"] = types.SimpleNamespace(connect=lambda url: ws)
        stop = threading.Event()
        real_sleep = asyncio.sleep

        async def fast_sleep(delay):
            if delay <= 0.5:
                self.clock.advance(60)
                await real_sleep(0)
            else:
                await real_sleep(delay)

        with mock.patch.dict(sys.modules, modules), \
             mock.patch.object(real.asyncio, "sleep", side_effect=fast_sleep), \
             contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(TimeoutError):
                backend._run(client, lambda m: asyncio.sleep(0), stop)

        self.assertTrue(client.heartbeat_stopped.is_set(), "heartbeat task must be cancelled cleanly on silent stall")
        health = backend.connection_health()
        self.assertEqual(health["state"], "stalled")
        self.assertEqual(health["code"], "timeout")
        self.assertTrue(health["sustained"])
        self.assertGreater(health["failure_since"], 0)

        # Connector wraps backend health into SyncHealth without leaking any secret data.
        c, _ = self._new_connector()
        c.backend = backend
        st = c.status({})
        sh = st["sync_health"][0]
        self.assertEqual(sh["state"], "partial_failure")
        self.assertEqual(sh["code"], "timeout")
        self.assertTrue(sh["sustained"])

        # Receiving a frame after reconnect clears the stall cleanly.
        backend._note_ws_connected()
        backend._note_ws_frame()
        self.assertEqual(backend.connection_health()["state"], "healthy")
        self.assertEqual(c.status({})["sync_health"][0]["state"], "healthy")

    def test_sustained_rate_limit_429_and_recovery(self):
        backend = _backend()
        backend._now = self.clock.time

        class _RateLimit429(Exception):
            def __init__(self):
                super().__init__("HTTP 429 rate limit cookie=SECRET_COOKIE token=SECRET_TOKEN")
                self.response = types.SimpleNamespace(status_code=429, headers={"Retry-After": "30"})

        calls = {"fail": True}

        def fake_api(req_name, payload):
            if calls["fail"]:
                raise _RateLimit429()
            return {"ok": True}

        backend._client = types.SimpleNamespace(api=fake_api)

        # First transient 429: active but not yet sustained.
        with self.assertRaises(RateLimitedError):
            backend._api_call("messages.PullMessagesByPositionsRequest", {})
        h1 = backend.connection_health()
        self.assertEqual(h1["state"], "rate_limited")
        self.assertEqual(h1["code"], "rate_limited")
        self.assertFalse(h1["sustained"])

        # Repeated 429s past grace window -> sustained rate limit.
        rl_grace = getattr(real, "RATE_LIMIT_GRACE_SECONDS", 120)
        self.clock.advance(rl_grace + 5)
        with self.assertRaises(RateLimitedError):
            backend._api_call("messages.PullMessagesByPositionsRequest", {})
        h2 = backend.connection_health()
        self.assertEqual(h2["state"], "rate_limited")
        self.assertTrue(h2["sustained"])

        c, _ = self._new_connector()
        c.backend = backend
        st = c.status({})
        sh = st["sync_health"][0]
        self.assertEqual(sh["state"], "partial_failure")
        self.assertEqual(sh["code"], "rate_limited")
        self.assertTrue(sh["sustained"])
        raw_status = json.dumps(st, ensure_ascii=False)
        for secret in ("SECRET_COOKIE", "SECRET_TOKEN"):
            self.assertNotIn(secret, raw_status)

        # Healthy API call clears rate-limit state cleanly.
        calls["fail"] = False
        backend._api_call("messages.PullMessagesByPositionsRequest", {})
        self.assertEqual(backend.connection_health()["state"], "healthy")
        self.assertEqual(c.status({})["sync_health"][0]["state"], "healthy")

    def test_ws_push_sid_and_batch_copy_429_surface_rate_limit_health_and_clear_on_success(self):
        """W2-R1-08: repeated 429s during WS PullPacketsBySidsRequest / PullMessagesByIdsRequest must surface
        sustained rate_limited health and clear once a pull succeeds."""
        modules, P, L = _fake_modules()
        backend = _backend()
        backend._now = self.clock.time

        class _RateLimit429(Exception):
            def __init__(self):
                super().__init__("HTTP 429 rate limit")
                self.response = types.SimpleNamespace(status_code=429, headers={"Retry-After": "30"})

        fail_mode = {"fail": True}

        class _PullClient:
            def api(self, req_name, payload):
                if fail_mode["fail"]:
                    raise _RateLimit429()
                return {"packets": {}, "messages": {}}

        client = _PullClient()
        sid_payload = b"\x0a\x06s_rl_1"  # field 1 string "s_rl_1"
        batch_payload = b"\x08\x63"      # field 1 varint message id 99

        async def run_both():
            await backend._handle_push_sid(sid_payload, client, lambda m: asyncio.sleep(0), L)
            h1 = backend.connection_health()
            self.assertEqual(h1["state"], "rate_limited")
            self.assertFalse(h1["sustained"])

            self.clock.advance(getattr(real, "RATE_LIMIT_GRACE_SECONDS", 120) + 5)
            await backend._handle_batch_copy(batch_payload, client, lambda m: asyncio.sleep(0), L)
            h2 = backend.connection_health()
            self.assertEqual(h2["state"], "rate_limited")
            self.assertEqual(h2["code"], "rate_limited")
            self.assertTrue(h2["sustained"])

            fail_mode["fail"] = False
            await backend._handle_push_sid(sid_payload, client, lambda m: asyncio.sleep(0), L)
            h3 = backend.connection_health()
            self.assertEqual(h3["state"], "healthy")

        with mock.patch.dict(sys.modules, modules), contextlib.redirect_stderr(io.StringIO()):
            asyncio.run(run_both())

    def test_single_recovered_reaction_429_clears_and_never_becomes_sustained(self):
        """W2-R1-09 (Python half): one HTTP 429 on reaction lookup that recovers on retry (or never repeats)
        must clear to healthy and never flip sustained=True solely from elapsed time."""
        c, be = self._new_connector()
        c.on_message(message("m1", "c1", 1, kind="dm", text="ping", at=self.clock.now - 10))

        class _Reaction429(Exception):
            def __init__(self):
                super().__init__("429")
                self.response = types.SimpleNamespace(status_code=429, headers={"Retry-After": "5"})

        fail = {"on": True}

        def lookup(ids):
            if fail["on"]:
                raise _Reaction429()
            return {i: [] for i in ids}

        be.owner_reactions = lookup
        with mock.patch("larkx_persona.connector.time.time", side_effect=self.clock.time):
            c.inbox_collect({})
            sh1 = c.status({})["sync_health"][0]
            self.assertEqual(sh1["state"], "partial_failure")
            self.assertEqual(sh1["code"], "rate_limited")
            self.assertFalse(sh1.get("sustained", False))

            # Retry succeeds at T+30s -> clears rate_limit cleanly.
            fail["on"] = False
            self.clock.advance(35)
            c.inbox_collect({})
            self.assertEqual(c.status({})["sync_health"][0]["state"], "healthy")

            # Advance past 120s -> must stay healthy (no delayed false alert).
            self.clock.advance(120)
            self.assertEqual(c.status({})["sync_health"][0]["state"], "healthy")

        # Also verify a single un-retried 429 with 5s Retry-After expires cleanly instead of flipping sustained at T+130s.
        c.record_rate_limit(5000)
        self.assertFalse(c.status({})["sync_health"][0].get("sustained", False))
        self.clock.advance(130)
        sh_expired = c.status({})["sync_health"][0]
        self.assertEqual(sh_expired["state"], "healthy")
        self.assertFalse(sh_expired.get("sustained", False))

    def test_auth_expiry_reports_reconnect_sync_health_without_leaking_secrets(self):
        c, _ = self._new_connector()
        c._account = "SecretDisplayName"
        c._account_id = "u_secret_9999"
        c._on_link("expired")

        st = c.status({})
        self.assertEqual(st["state"], "not_signed_in")
        self.assertIn("sync_health", st)
        sh = st["sync_health"][0]
        self.assertEqual(sh["channel"], "im")
        self.assertEqual(sh["stage"], "inbox_account")
        self.assertEqual(sh["state"], "reconnect")
        self.assertEqual(sh["code"], "login_refused")
        self.assertTrue(sh["sustained"])
        self.assertIn("failure_since", sh)
        raw_status = json.dumps(st, ensure_ascii=False)
        for sensitive in ("SecretDisplayName", "u_secret_9999", "cookie", "session"):
            self.assertNotIn(sensitive, raw_status)


if __name__ == "__main__":
    unittest.main()
