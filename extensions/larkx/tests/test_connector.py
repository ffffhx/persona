"""The connector over a backend that records what it is asked: what the protocol test cannot reach (actions.do and inbox.reply
are never called there, and its fixture has no way to fail).
Run them: python3 -m unittest discover -s tests, in extensions/larkx."""
import base64
import json
import os
import re
import sqlite3
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))

from larkx_persona import connector as connector_mod  # noqa: E402
from larkx_persona import main as main_mod  # noqa: E402
from larkx_persona.connector import (  # noqa: E402
    AGENT_SUFFIX,
    ARCHIVE_IDLE_SECONDS,
    DM_UNKNOWN,
    KEEP_DAYS,
    PRUNE_SECONDS,
    Connector,
    _channel_routing,
    mention_request,
    normalize_retention_days,
)
from larkx_persona.real import SendRejectedError, normalize  # noqa: E402
from larkx_persona.store import Store  # noqa: E402
from larkx_persona.wire import RpcError  # noqa: E402

ME = "u_me"


class Expired(Exception):
    pass


class HTTPReactionError(Exception):
    def __init__(self, status_code=None, status=None, code=None, response=None):
        super().__init__("reaction request failed")
        self.status_code = status_code
        self.status = status
        self.code = code
        self.response = response


class ReactionResponse:
    def __init__(self, status_code):
        self.status_code = status_code


class Backend:
    Expired = Expired

    def __init__(self):
        self.sent = []
        self.sent_calls = []
        self.send_result = "m_new"
        self.send_error = None
        self.reactions = []
        self.react_error = None
        self.owner_reacted = {}
        self.reaction_lookups = []
        self.reaction_error = None
        self.chats = {}
        self.external = {}
        self.members = {}
        self.chat_members_calls = []
        self.chat_info_calls = []
        self.older = {}
        self.restored = []
        self.restore_error = None
        self.poll = "waiting"
        self.finish_error = None
        self.saver = None
        self.linked_done = threading.Event()

    def prepare(self):
        pass

    def on_credentials(self, save):
        self.saver = save

    def restore(self, saved):
        self.restored.append(saved)
        if self.restore_error:
            error, self.restore_error = self.restore_error, None
            raise error
        return {"id": ME, "name": "我的账号"}

    def login_start(self):
        return "qr-new"

    def login_qr(self):
        return "qr-same"

    def login_poll(self):
        return self.poll

    def login_finish(self):
        if self.finish_error:
            raise self.finish_error
        return {"id": ME, "name": "我的账号"}, {"cookies": {"session": "s"}}

    def logout(self):
        pass

    def listen(self, on_message, on_link, stop):
        on_link("up")
        self.linked_done.set()
        stop.wait()

    def react(self, msg_id, key):
        if self.react_error:
            raise self.react_error
        self.reactions.append(("+", msg_id, key))

    def unreact(self, msg_id, key):
        self.reactions.append(("-", msg_id, key))

    def owner_reactions(self, msg_ids):
        self.reaction_lookups.append(list(msg_ids))
        if self.reaction_error:
            raise self.reaction_error
        return {i: list(self.owner_reacted.get(i, [])) for i in msg_ids}

    def send(self, chat, text, root, mentions=(), reply_in_thread=True):
        if self.send_error:
            raise self.send_error
        self.sent.append((chat, text, root) if not mentions else (chat, text, root, mentions))
        self.sent_calls.append({"chat": chat, "text": text, "root": root, "mentions": list(mentions),
                                "reply_in_thread": reply_in_thread})
        return self.send_result

    def create_chat(self, user):
        return "c_" + user

    def own_chat(self):
        return "c_me"

    def search(self, query):
        return []

    def history(self, chat, positions):
        return [self.older[p] for p in positions if p in self.older]

    def chat_info(self, chat):
        self.chat_info_calls.append(chat)
        return self.chats.get(chat, {"name": "", "last_position": 0})

    def user_name(self, user, chat):
        return {"u_a": "小明", "7001": "小明"}.get(user)

    def chat_members(self, chat, limit=100):
        self.chat_members_calls.append((chat, limit))
        return list(self.members.get(chat, []))[:limit]

    def sender_external(self, users):
        return {u: self.external[u] for u in users if u in self.external}

    def download(self, msg_id, chat, key, most):
        return "image/png", b"png"


class Hub:
    def __init__(self):
        self.saved = None
        self.deleted = False
        self.events = []
        self.logs = []

    def call(self, method, params):
        if method.endswith("load"):
            return {"data": self.saved} if self.saved else {}
        if method.endswith("save"):
            self.saved = params["data"]
        if method.endswith("delete"):
            self.deleted = True
            self.saved = None
        return {}

    def emit(self, event, params):
        self.events.append((event, params))

    def log(self, line):
        self.logs.append(line)


def message(msg_id, chat, position, sender="u_a", text="你好", kind="dm", at_me=False, msg_type="TEXT", at=None, root="", parent="", media=None, in_topic=False, sender_type=""):
    out = {"id": msg_id, "chat": chat, "chat_kind": kind, "position": position, "sender": sender, "type": msg_type, "text": text,
           "at": at or time.time() - 60 + position, "root": root, "parent": parent, "at_me": at_me, "media": media or [],
           "in_topic": in_topic}
    if sender_type:
        out["sender_type"] = sender_type
    return out


class ConnectorTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.backend = Backend()
        self.hub = Hub()
        self.c = Connector(self.backend, Store(os.path.join(self.dir.name, "x.db")), self.hub)
        self.addCleanup(self.c.close)

    def sign_in(self):
        self.backend.linked_done.clear()
        self.c._ready.set()
        self.backend.poll = "done"
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.assertTrue(self.backend.linked_done.wait(5))
        self.c._catch_queue.join()
        self.addCleanup(lambda: None)

    def thing(self, thread):
        return next(t for t in self.c.inbox_collect({})["things"] if t["thread"] == thread)

    def test_a_dm_waits_until_the_user_answers(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        self.backend.chat_info_calls.clear()
        thing = self.thing("c1")
        self.assertEqual(thing["kind"], "dm")
        self.assertEqual(thing["title"], "小明")
        self.assertNotIn("tier", thing)
        self.assertNotIn("done", thing)
        self.assertEqual(self.backend.chat_info_calls, [])
        self.c.on_message(message("m2", "c1", 2, sender=ME, text="好"))
        self.assertEqual(self.thing("c1")["done"], "replied")

    def test_group_agent_context_includes_verified_open_chat_id(self):
        self.sign_in()
        self.backend.chats["g1"] = {
            "name": "项目群", "members": 3, "open_chat_id": "oc_group_123",
        }
        request = message("m1", "g1", 1, sender=ME, kind="group", text="/agent check")
        self.c.on_message(request)
        self.backend.chat_info_calls.clear()
        context = self.c._agent_context(request)
        self.assertIn("chat_id=g1 chat_kind=group open_chat_id=oc_group_123", context)
        self.assertEqual(self.backend.chat_info_calls, ["g1"])

    def test_message_emotions_read_only_known_chat_rows_and_match_legacy_text(self):
        def lookup(ids):
            return json.loads(self.c.tools_call({"name": "larkx_message_emotions",
                                                 "args": {"chat": "c1", "message_ids": ids}})["text"])

        with self.assertRaises(RpcError):
            lookup(["m1"])
        self.sign_in()
        for ids in ([], ["x"] * 51, [None], "m1"):
            with self.assertRaises(RpcError):
                lookup(ids)
        self.c.on_message(message("m1", "c1", 1, text="hi[表情]"))
        self.c.on_message(message("m2", "c1", 2, text="[表情:OK]"))
        self.c.on_message(message("m3", "c2", 1, text="[表情]"))
        self.backend.messages_by_ids = mock.Mock(return_value=[message("m1", "c1", 1, text="hi[表情:SMILE]")])
        self.backend.reaction_counts = mock.Mock(return_value={"m1": {"OK": 2}, "m3": {"OK": 7}})
        self.assertEqual(lookup(["m1", "m2", "m1", "m3", "missing"]),
                         {"m1": {"inline": ["SMILE"], "reactions": {"OK": 2}}, "m2": {"inline": ["OK"]}})
        self.backend.messages_by_ids.assert_called_once_with("c1", ["m1"])
        self.backend.reaction_counts.assert_called_once_with(["m1", "m2"])
        self.backend.messages_by_ids.return_value = [message("m1", "c1", 1, text="edited[表情:OK]")]
        self.backend.reaction_counts.side_effect = OSError()
        self.assertEqual(lookup(["m1"]), {})
        self.assertEqual(self.c.store.message("m1")["text"], "hi[表情]")

    def test_history_reuses_verified_positions_and_repairs_legacy_cards(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, msg_type="CARD", text='[卡片] Example {"body":'))
        self.backend.older = {1: message("m1", "c1", 1, msg_type="CARD", text="[卡片] Example\\nComplete")}
        with mock.patch.object(self.backend, "history", wraps=self.backend.history) as pull:
            self.assertIn("Complete", self.c._history("c1", None, 50)["messages"][0]["text"])
            self.assertIn("Complete", self.c._history("c1", None, 50)["messages"][0]["text"])
            self.assertEqual(pull.call_count, 1)
            self.c.on_message(message("m2", "c1", 2))
            self.c._history("c1", None, 50)
            pull.assert_called_with("c1", [2])
            self.c._account_gen += 1
            self.c._history("c1", None, 50)
            pull.assert_called_with("c1", [1, 2])

    def test_history_does_not_hold_send_lock(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        started, release = threading.Event(), threading.Event()
        def wait(chat, positions):
            started.set()
            release.wait(3)
            return []
        with mock.patch.object(self.backend, "history", wait):
            worker = threading.Thread(target=self.c.tools_call, args=({"name": "larkx_history", "args": {"chat": "c1"}},))
            worker.start()
            try:
                self.assertTrue(started.wait(2))
                self.assertTrue(self.c._session_lock.acquire(timeout=0.5))
                self.c._session_lock.release()
                self.assertFalse(self.c._history_lock.acquire(blocking=False))
            finally:
                release.set()
                worker.join(3)

    def test_history_repairs_only_calendar_placeholders_without_new_events(self):
        self.sign_in()
        for i, kind in enumerate(("GENERAL_CALENDAR", "TEXT", "GENERAL_CALENDAR"), 1):
            self.c.on_message(message(str(i), "c1", i, msg_type=kind,
                                      text="[GENERAL_CALENDAR类型消息]" if i < 3 else "original"))
        self.backend.older = {i: message(str(i), "c1", i, msg_type="GENERAL_CALENDAR", text="[日程] Team sync")
                              for i in range(1, 4)}
        for _ in range(2):
            page = self.c._history("c1", None, 50)
            self.assertEqual([m["text"] for m in page["messages"]],
                             ["[日程] Team sync", "[GENERAL_CALENDAR类型消息]", "original"])
        self.assertEqual(len(self.c.store.after(0, 10)), 3)

    def test_history_cursor_skips_gaps_without_replaying_old_events(self):
        self.sign_in()
        self.c.on_message(message("latest", "c1", 101))
        self.backend.older = {54: message("old", "c1", 54), 55: message("other", "c2", 55)}

        def page(**args):
            return json.loads(self.c.tools_call({"name": "larkx_history", "args": dict(chat="c1", **args)})["text"])

        first = page()
        self.assertEqual(first["before"], 52)
        self.assertEqual([m["id"] for m in first["messages"]], ["old"])
        self.assertEqual(page(before=52)["before"], 2)
        self.assertEqual(page(before=2)["before"], 0)
        self.assertEqual([m["id"] for m in self.c.store.after(0, 10)], ["latest"])
        self.assertIsNotNone(self.c.store.message("old"))
        self.assertIsNone(self.c.store.message("other"))
        self.assertEqual(self.c.store.prune(time.time() + 120, upto_seq=0), 1)
        self.assertIsNone(self.c.store.message("old"))
        self.assertIsNotNone(self.c.store.message("latest"))
        for invalid in (0, 103, "1", True):
            with self.assertRaises(RpcError):
                page(before=invalid)

    def test_read_receipt_uses_stored_position_and_explicit_action_only(self):
        calls = []
        self.backend.mark_read = lambda *args: calls.append(args) or True
        self.sign_in()
        self.c.on_message(message("m1", "c1", 7))
        self.c.on_message(message("m2", "c1", 8))
        args = {"chat": "c1", "message_id": "m1", "position": 999}
        request = {"name": "larkx_mark_read", "args": args, "request_id": "read1"}
        for mid, options in (("own", {"sender": ME}), ("system", {"msg_type": "SYSTEM"}),
                             ("reply", {"in_topic": True}), ("unpositioned", {"position": 0})):
            self.c.on_message(message(mid, "c1", **{"position": 9, **options}))
            with self.assertRaises(RpcError):
                self.c.actions_do(dict(request, args=dict(args, message_id=mid)))
        with self.assertRaises(RpcError):
            self.c.actions_do(dict(request, request_id=""))
        for invalid in ({"chat": "c2"}, {"message_id": "unknown"}):
            with self.assertRaises(RpcError):
                self.c.actions_do(dict(request, args=dict(args, **invalid)))
        self.assertIn("已读", self.c.actions_describe(request)["summary"])
        self.assertEqual(calls, [])
        self.assertEqual(self.c.actions_do(request), self.c.actions_do(request))
        self.assertEqual(calls, [("c1", 7, ["m1"])])
        self.backend.mark_read = lambda *args: False
        with self.assertRaises(RpcError):
            self.c.actions_do(dict(request, request_id="read2"))

    def test_react_requires_chat_and_confirmation_and_verifies_the_result(self):
        args = {"chat": "c1", "message_id": "m1", "key": "OK", "active": True}
        p = {"name": "larkx_react", "args": args, "request_id": "r1"}
        with self.assertRaises(RpcError):
            self.c.actions_do(p)
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        for invalid in ({"chat": "c2"}, {"active": 1}, {"key": "bad key"}, {"message_id": "m2"}):
            with self.assertRaises(RpcError):
                self.c.actions_do(dict(p, args=dict(args, **invalid)))
        self.assertIn("OK", self.c.actions_describe(p)["summary"])
        self.assertEqual(self.backend.reactions, [])
        self.backend.owner_reacted["m1"] = ["OK"]
        self.assertEqual(self.c.actions_do(p), self.c.actions_do(p))
        self.backend.owner_reacted.clear()
        self.c.actions_do(dict(p, args=dict(args, active=False), request_id="r2"))
        self.assertEqual(self.backend.reactions, [("+", "m1", "OK"), ("-", "m1", "OK")])
        with self.assertRaises(RpcError):
            self.c.actions_do(dict(p, request_id="r3"))

    def test_my_reaction_on_the_last_message_is_reported_as_evidence(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, text="收到请回复"))
        self.backend.owner_reacted["m1"] = ["OK"]
        thing = self.thing("c1")
        self.assertNotIn("done", thing)
        self.assertEqual(thing["owner_response"],
                         {"kind": "reaction", "reaction": "OK", "on": "m1", "position": "reaction:m1:OK"})
        self.assertEqual(self.backend.reaction_lookups, [["m1"]])

    def test_reactions_are_cached_and_read_again_once_stale(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        self.thing("c1")
        self.thing("c1")
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.backend.owner_reacted["m1"] = ["THUMBSUP"]
        later = time.time() + 1000
        with mock.patch("larkx_persona.connector.time.time", return_value=later):
            thing = self.thing("c1")
        self.assertEqual(len(self.backend.reaction_lookups), 2)
        self.assertEqual(thing["owner_response"]["reaction"], "THUMBSUP")

    def test_no_reaction_of_mine_means_no_evidence(self):
        self.sign_in()
        # Other people's and cancelled reactions never reach owner_reactions: the backend lists only the user's own.
        self.c.on_message(message("m1", "c1", 1))
        self.assertNotIn("owner_response", self.thing("c1"))

    def test_a_reaction_on_an_answered_message_does_not_count(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, text="问题一"))
        self.c.on_message(message("m2", "c1", 2, sender=ME, text="答一"))
        self.c.on_message(message("m3", "c1", 3, text="问题二"))
        self.backend.owner_reacted["m1"] = ["OK"]
        thing = self.thing("c1")
        self.assertNotIn("owner_response", thing)
        self.assertEqual(self.backend.reaction_lookups, [["m3"]])

    def test_a_new_message_after_my_reaction_moves_the_thread_on(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, text="看一下"))
        self.backend.owner_reacted["m1"] = ["OK"]
        self.assertEqual(self.thing("c1")["owner_response"]["on"], "m1")
        self.c.on_message(message("m2", "c1", 2, text="还有这个"))
        thing = self.thing("c1")
        self.assertEqual(thing["last"], "2")
        # The reaction is still the user's newest answer to the conversation, on an older unanswered message.
        self.assertEqual(thing["owner_response"]["position"], "reaction:m1:OK")
        self.backend.owner_reacted["m2"] = ["DONE"]
        with mock.patch("larkx_persona.connector.time.time", return_value=time.time() + 1000):
            self.assertEqual(self.thing("c1")["owner_response"]["on"], "m2")

    def test_by_default_nobody_is_looked_up_and_no_thing_says_external(self):
        self.sign_in()
        self.backend.external = {"u_a": True, "u_b": False}
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.c.on_message(message("m1", "c_ext", 1, sender="u_a"))
        self.c.on_message(message("m2", "c_col", 1, sender="u_b"))
        self.c.on_message(message("m3", "g1", 1, sender="u_a", kind="group", at_me=True, root="m3"))
        self.assertFalse(self.c.sender_external_enabled)
        with mock.patch.object(self.backend, "sender_external", wraps=self.backend.sender_external) as lookup:
            things = self.c.inbox_collect({})["things"]
            self.c.inbox_collect({})
        lookup.assert_not_called()
        self.assertEqual(len(things), 3)
        for thing in things:
            self.assertNotIn("sender_external", thing)
        self.assertEqual(self.c._external_cache, {})

    def test_the_settings_cannot_turn_sender_external_on(self):
        plugin = main_mod.Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda data_dir, region: self.backend)
        plugin.peer = mock.Mock()
        with mock.patch.object(Connector, "start"):
            plugin.initialize({"protocol": 1, "extension": {"data_dir": self.dir.name},
                               "config": {"sender_external_enabled": True, "sender_external": True}})
        self.addCleanup(plugin.connector.close)
        self.assertFalse(plugin.connector.sender_external_enabled)

    def test_an_inbox_thing_carries_whether_its_sender_is_external(self):
        self.sign_in()
        self.c.sender_external_enabled = True
        self.backend.external = {"u_a": True, "u_b": False}
        self.c.on_message(message("m1", "c_ext", 1, sender="u_a"))
        self.c.on_message(message("m2", "c_col", 1, sender="u_b"))
        self.c.on_message(message("m3", "c_unknown", 1, sender="u_x"))
        self.c.on_message(message("m4", "c_bot", 1, sender="u_bot", sender_type="bot"))
        self.assertIs(self.thing("c_ext")["sender_external"], True)
        self.assertIs(self.thing("c_col")["sender_external"], False)
        self.assertNotIn("sender_external", self.thing("c_unknown"))
        self.assertNotIn("sender_external", self.thing("c_bot"))

    def test_a_failed_sender_lookup_leaves_the_field_out_and_is_retried(self):
        self.sign_in()
        self.c.sender_external_enabled = True
        self.backend.external = {"u_a": True}
        self.c.on_message(message("m1", "c1", 1, sender="u_a"))
        with mock.patch.object(self.backend, "sender_external", side_effect=OSError("gateway")):
            self.assertNotIn("sender_external", self.thing("c1"))
        self.assertIs(self.thing("c1")["sender_external"], True)

    def test_sender_external_is_cached_and_looked_up_again_when_stale(self):
        self.sign_in()
        self.c.sender_external_enabled = True
        self.backend.external = {"u_a": True}
        self.c.on_message(message("m1", "c1", 1, sender="u_a"))
        with mock.patch.object(self.backend, "sender_external", wraps=self.backend.sender_external) as lookup:
            self.assertIs(self.thing("c1")["sender_external"], True)
            self.assertIs(self.thing("c1")["sender_external"], True)
            self.assertEqual(lookup.call_count, 1)
            later = time.time() + 3700
            with mock.patch("larkx_persona.connector.time.time", return_value=later):
                self.assertIs(self.thing("c1")["sender_external"], True)
            self.assertEqual(lookup.call_count, 2)

    def test_larkx_messages_takes_the_newest_by_time_including_topic_replies(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        base = time.time() - 600
        for i in range(1, 7):
            self.c.on_message(message("m%d" % i, "g1", i, kind="group", text="主线%d" % i, at=base + i))
        self.c.on_message(message("r1", "g1", -3, kind="group", text="话题里的回复", at=base + 7, root="m1", in_topic=True))
        self.c.on_message(message("r2", "g1", -3, kind="group", text="更晚的回复", at=base + 8, root="m1", in_topic=True))
        lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "g1", "limit": 4}})["text"].splitlines()
        self.assertEqual([line.split("] ", 1)[1].split("：")[-1] for line in lines],
                         ["主线5", "主线6", "话题里的回复", "更晚的回复"])
        # More than the limit: the newest messages by time include the topic replies, not just the main timeline.
        self.c.on_message(message("m7", "g1", 7, kind="group", text="主线7", at=base + 9))
        self.c.on_message(message("m8", "g1", 8, kind="group", text="主线8", at=base + 10))
        self.c.on_message(message("m9", "g1", 9, kind="group", text="主线9", at=base + 11))
        self.c.on_message(message("r3", "g1", -3, kind="group", text="最新回复", at=base + 12, root="m2", in_topic=True))
        self.c.on_message(message("m10", "g1", 10, kind="group", text="主线10", at=base + 13))
        lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "g1", "limit": 3}})["text"].splitlines()
        self.assertEqual([line.split("] ", 1)[1].split("：")[-1] for line in lines], ["主线9", "最新回复", "主线10"])

    def test_a_reply_that_opens_a_topic_also_settles_the_main_timeline_thread(self):
        # The real shape: a reply in a new topic has the question as its root, so the store moves the question out of
        # the main timeline into that topic, while the hub's item was made under the chat's own thread.
        self.sign_in()
        base = time.time() - 600
        self.c.on_message(message("m0", "g1", 1, kind="group", text="早上的通知", at=base - 100))
        self.c.on_message(message("q", "g1", 2, kind="group", at_me=True, text="请确认", at=base))
        self.assertEqual(self.thing("g1")["last"], "2")
        self.c.on_message(message("r", "g1", -3, kind="group", sender=ME, text="确认了", root="q", parent="q",
                                  at=base + 10, in_topic=True))
        things = [t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g1"]
        self.assertEqual(len(things), 1)  # the open thing of the thread is replaced, never sent beside the reply
        original = things[0]
        self.assertEqual((original["done"], original["kind"]), ("replied", "mention"))
        self.assertNotIn("last", original)
        self.assertEqual(original["owner_response"],
                         {"kind": "reply", "text": "确认了", "at": original["owner_response"]["at"], "on": "q",
                          "position": "r"})
        self.assertEqual(self.thing("g1:q")["done"], "replied")

    def test_a_reply_that_opens_a_topic_is_reported_when_the_main_timeline_has_nothing_else(self):
        self.sign_in()
        base = time.time() - 600
        self.c.on_message(message("q", "g1", 1, kind="group", at_me=True, text="请确认", at=base))
        self.c.on_message(message("r", "g1", -3, kind="group", sender=ME, text="确认了", root="q", parent="q",
                                  at=base + 10, in_topic=True))
        self.assertEqual(self.thing("g1")["owner_response"]["on"], "q")

    def real_quote_example(self):
        """The shape of the investigated example (relations only): the question q quotes its way down a chain rooted at
        the old message o, so it is filed under topic o; the asker then opens a topic under q and mentions the user
        again (a); the user's reply r is written in that topic."""
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.base = time.time() - 3600
        self.c.on_message(message("o", "g1", 1, kind="group", sender="u_b", text="旧消息", at=self.base - 900))
        self.c.on_message(message("c1", "g1", 2, kind="group", sender="u_a", text="跟进", root="o", parent="o", at=self.base - 800))
        self.c.on_message(message("c2", "g1", 3, kind="group", sender="u_b", text="再跟进", root="o", parent="c1", at=self.base - 60))
        self.c.on_message(message("q", "g1", 4, kind="group", sender="u_a", at_me=True, text="请确认", root="o", parent="c2", at=self.base))
        self.c.on_message(message("a", "g1", -3, kind="group", sender="u_a", at_me=True, text="在吗", root="q", parent="q",
                                  at=self.base + 1500, in_topic=True))

    def test_the_quoted_question_is_settled_by_a_reply_in_the_topic_under_it(self):
        self.real_quote_example()
        self.backend.owner_reacted["q"] = ["OK"]
        before = self.thing("g1:o")
        self.assertEqual((before["last"], before["owner_response"]["kind"]), ("4", "reaction"))
        self.assertEqual(self.thing("g1:q")["last"], "a")
        self.c.on_message(message("r", "g1", -3, kind="group", sender=ME, text="确认了", root="q", parent="q",
                                  at=self.base + 1540, in_topic=True))
        things = self.c.inbox_collect({})["things"]
        self.assertEqual(sorted(t["thread"] for t in things), ["g1:o", "g1:q"])  # one thing a thread, none twice
        quoted, under = self.thing("g1:o"), self.thing("g1:q")
        self.assertEqual(quoted["done"], "replied")
        self.assertNotIn("last", quoted)
        self.assertEqual({k: quoted["owner_response"][k] for k in ("kind", "text", "on", "position")},
                         {"kind": "reply", "text": "确认了", "on": "q", "position": "r"})
        self.assertEqual((under["done"], under["owner_response"]["position"]), ("replied", "r"))
        self.assertEqual(self.c.inbox_collect({})["things"], things)

    def quoted_and_under(self):
        """The two things of the example: the quoted question's thread and the topic under the question."""
        things = self.c.inbox_collect({})["things"]
        self.assertEqual(sorted(t["thread"] for t in things), ["g1:o", "g1:q"])
        self.assertEqual(self.c.inbox_collect({})["things"], things)  # read again: the same answer
        return self.thing("g1:o"), self.thing("g1:q")

    def test_a_reply_to_the_askers_second_question_does_not_answer_the_first(self):
        # The user quotes a, the asker's other question in the same topic: only a is answered.
        self.real_quote_example()
        self.backend.owner_reacted["q"] = ["OK"]
        self.c.on_message(message("r", "g1", -3, kind="group", sender=ME, text="在的", root="q", parent="a",
                                  at=self.base + 1540, in_topic=True))
        quoted, under = self.quoted_and_under()
        self.assertNotIn("done", quoted)
        self.assertEqual((quoted["last"], quoted["owner_response"]["kind"]), ("4", "reaction"))
        self.assertEqual((under["done"], under["owner_response"]["on"], under["owner_response"]["position"]),
                         ("replied", "a", "r"))

    def test_a_reply_that_names_no_message_does_not_answer_the_question(self):
        for parent in ("", "0"):
            with self.subTest(parent=parent):
                self.setUp()
                self.real_quote_example()
                self.c.on_message(message("r", "g1", -3, kind="group", sender=ME, text="好", root="q", parent=parent,
                                          at=self.base + 1540, in_topic=True))
                quoted, under = self.quoted_and_under()
                self.assertNotIn("done", quoted)
                self.assertEqual(quoted["last"], "4")
                self.assertNotIn("owner_response", quoted)
                self.assertEqual((under["done"], under["owner_response"]["position"]), ("replied", "r"))

    def test_a_reply_whose_target_and_topic_disagree_or_are_unknown_is_not_guessed(self):
        cases = {
            "the parent is the question but the topic is another": {"root": "o2", "parent": "q"},
            "the parent is in the old topic, not the question": {"root": "q", "parent": "c2"},
            "the parent is not a message the store has": {"root": "q", "parent": "gone"},
            "the topic's root is not a message the store has": {"root": "gone", "parent": "gone"},
        }
        for name, refs in cases.items():
            with self.subTest(name):
                self.setUp()
                self.real_quote_example()
                self.c.on_message(message("o2", "g1", 5, kind="group", sender="u_b", text="别的话题", root="o2",
                                          at=self.base + 1510))
                self.c.on_message(message("r", "g1", -3, kind="group", sender=ME, text="好", at=self.base + 1540,
                                          in_topic=True, **refs))
                quoted = self.thing("g1:o")
                self.assertNotIn("done", quoted)
                self.assertEqual(quoted["last"], "4")
                self.assertNotIn("owner_response", quoted)

    def test_a_direct_answer_counts_after_an_answer_to_the_second_question_and_stops_before_the_next(self):
        self.real_quote_example()
        self.c.on_message(message("r1", "g1", -3, kind="group", sender=ME, text="在的", root="q", parent="a",
                                  at=self.base + 1540, in_topic=True))
        self.assertNotIn("done", self.thing("g1:o"))
        self.c.on_message(message("r2", "g1", -3, kind="group", sender=ME, text="确认了", root="q", parent="q",
                                  at=self.base + 1550, in_topic=True))
        self.c.on_message(message("r3", "g1", -3, kind="group", sender=ME, text="另外回你第二个", root="q", parent="a",
                                  at=self.base + 1560, in_topic=True))
        self.c.on_message(message("r4", "g1", -3, kind="group", sender=ME, text="补一句", root="q", parent="q",
                                  at=self.base + 1570, in_topic=True))
        quoted, _ = self.quoted_and_under()
        reply = quoted["owner_response"]
        self.assertEqual((quoted["done"], reply["on"], reply["text"], reply["position"]), ("replied", "q", "确认了", "r2"))

    def test_the_askers_follow_up_after_my_reply_stays_open_in_its_own_topic(self):
        self.real_quote_example()
        self.c.on_message(message("r", "g1", -3, kind="group", sender=ME, text="确认了", root="q", parent="q",
                                  at=self.base + 1540, in_topic=True))
        settled = self.thing("g1:o")["owner_response"]
        self.c.on_message(message("f", "g1", -3, kind="group", sender="u_a", at_me=True, text="那什么时候", root="q",
                                  parent="q", at=self.base + 1600, in_topic=True))
        under = self.thing("g1:q")
        self.assertNotIn("done", under)
        self.assertEqual((under["last"], under["kind"]), ("f", "mention"))
        self.assertNotIn("owner_response", under)
        # The question itself stays answered by the same reply: the follow-up is the new topic's, not a second move.
        self.assertEqual(self.thing("g1:o")["owner_response"], settled)
        self.c.on_message(message("r2", "g1", -3, kind="group", sender=ME, text="明天", root="q", parent="q",
                                  at=self.base + 1700, in_topic=True))
        self.assertEqual(self.thing("g1:q")["owner_response"]["text"], "明天")
        self.assertEqual(self.thing("g1:o")["owner_response"], settled)

    def test_a_new_quote_in_the_old_topic_reopens_it_whatever_was_answered_under_the_question(self):
        self.real_quote_example()
        self.c.on_message(message("r", "g1", -3, kind="group", sender=ME, text="确认了", root="q", parent="q",
                                  at=self.base + 1540, in_topic=True))
        self.c.on_message(message("q2", "g1", 5, kind="group", sender="u_a", at_me=True, text="还有一件", root="o", parent="q",
                                  at=self.base + 1700))
        quoted = self.thing("g1:o")
        self.assertNotIn("done", quoted)
        self.assertEqual(quoted["last"], "5")

    def test_somebody_else_in_the_topic_under_the_quoted_question_breaks_the_link(self):
        self.real_quote_example()
        self.c.on_message(message("x", "g1", -3, kind="group", sender="u_b", text="我来", root="q", parent="q",
                                  at=self.base + 1520, in_topic=True))
        self.c.on_message(message("r", "g1", -3, kind="group", sender=ME, text="好", root="q", parent="q",
                                  at=self.base + 1540, in_topic=True))
        self.assertNotIn("done", self.thing("g1:o"))
        self.assertEqual(self.thing("g1:q")["done"], "replied")

    def test_a_reply_in_an_unrelated_topic_never_settles_a_question_it_only_points_at(self):
        # No real message has been seen with this shape, so it is not taken as an answer.
        self.real_quote_example()
        self.c.on_message(message("t", "g1", 6, kind="group", sender="u_b", text="另一个话题", root="t", at=self.base + 1510))
        self.c.on_message(message("r", "g1", -3, kind="group", sender=ME, text="好的", root="t", parent="q",
                                  at=self.base + 1540, in_topic=True))
        self.assertNotIn("done", self.thing("g1:o"))

    def test_only_the_replies_before_somebody_else_writes_count_for_the_question(self):
        self.sign_in()
        base = time.time() - 600
        self.c.on_message(message("q", "g1", 1, kind="group", at_me=True, text="请确认", at=base))
        self.c.on_message(message("r1", "g1", -3, kind="group", sender=ME, text="确认了", root="q", parent="q",
                                  at=base + 10, in_topic=True))
        self.c.on_message(message("r2", "g1", -3, kind="group", sender=ME, text="细节稍后发", root="q", parent="q",
                                  at=base + 11, in_topic=True))
        self.c.on_message(message("x", "g1", -3, kind="group", sender="u_b", text="那预算呢", root="q", parent="q",
                                  at=base + 20, in_topic=True))
        self.c.on_message(message("r3", "g1", -3, kind="group", sender=ME, text="预算下周定", root="q", parent="q",
                                  at=base + 30, in_topic=True))
        reply = self.thing("g1")["owner_response"]
        self.assertEqual((reply["text"], reply["position"]), ("确认了\n细节稍后发", "r2"))
        self.assertNotIn("预算", reply["text"])
        # The evidence stays the same however the new topic goes on, so the hub is never asked about it twice.
        self.c.on_message(message("x2", "g1", -3, kind="group", sender="u_b", text="好", root="q", parent="q",
                                  at=base + 40, in_topic=True))
        self.assertEqual(self.thing("g1")["owner_response"], reply)

    def test_a_reply_after_somebody_else_wrote_in_the_new_topic_does_not_answer_the_question(self):
        self.sign_in()
        base = time.time() - 600
        self.c.on_message(message("q", "g1", 1, kind="group", at_me=True, text="请确认", at=base))
        self.c.on_message(message("x", "g1", -3, kind="group", sender="u_b", text="我也想知道", root="q", parent="q",
                                  at=base + 5, in_topic=True))
        self.c.on_message(message("r", "g1", -3, kind="group", sender=ME, text="你先别急", root="q", parent="q",
                                  at=base + 10, in_topic=True))
        self.assertEqual([t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g1"], [])

    def test_no_cross_topic_reply_when_the_question_is_not_newest_anymore(self):
        self.sign_in()
        base = time.time() - 600
        self.c.on_message(message("q", "g1", 1, kind="group", at_me=True, text="请确认", at=base))
        self.c.on_message(message("r", "g1", -3, kind="group", sender=ME, text="确认了", root="q", parent="q",
                                  at=base + 10, in_topic=True))
        self.c.on_message(message("q2", "g1", 2, kind="group", at_me=True, text="还有个问题", at=base + 20))
        original = self.thing("g1")
        self.assertEqual(original["last"], "2")
        self.assertNotIn("done", original)
        self.assertNotIn("owner_response", original)

    def test_no_cross_topic_reply_without_a_reply(self):
        self.sign_in()
        base = time.time() - 600
        self.c.on_message(message("q", "g1", 1, kind="group", at_me=True, text="请确认", at=base))
        self.c.on_message(message("x", "g1", -3, kind="group", sender="u_b", text="别人的回复", root="q", parent="q",
                                  at=base + 10, in_topic=True))
        self.assertEqual([t for t in self.c.inbox_collect({})["things"] if t["thread"] == "g1"], [])
        self.assertNotIn("done", self.thing("g1:q"))

    def test_my_reaction_on_an_open_thing_is_not_replaced_by_a_reply_elsewhere(self):
        self.sign_in()
        base = time.time() - 600
        self.c.on_message(message("q", "g1", 1, kind="group", at_me=True, text="请确认", at=base))
        self.c.on_message(message("other", "g1", 2, kind="group", sender=ME, text="无关", root="zzz", parent="zzz",
                                  at=base + 10, in_topic=True))
        self.backend.owner_reacted["q"] = ["OK"]
        thing = self.thing("g1")
        self.assertNotIn("done", thing)
        self.assertEqual(thing["owner_response"]["kind"], "reaction")

    def two_mentions(self, second="u_b", original=""):
        """Two questions that mention the user, written in the same place: the main timeline, or (original) as quotes
        of an old message. Returns the thread they are filed under."""
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.base = time.time() - 3600
        first = 1
        if original:
            self.c.on_message(message(original, "g1", 1, kind="group", sender="u_c", text="旧消息", at=self.base - 900))
            first = 2
        self.c.on_message(message("q1", "g1", first, kind="group", sender="u_a", at_me=True, text="预算", root=original,
                                  parent=original, at=self.base))
        self.c.on_message(message("q2", "g1", first + 1, kind="group", sender=second, at_me=True, text="那什么时候",
                                  root=original, parent=original and "q1", at=self.base + 60))
        return "g1:" + original if original else "g1"

    def answer_under(self, question, after, msg_id="r", sender=ME, text="确认了"):
        """A message in the topic that hangs under question, naming question itself."""
        self.c.on_message(message(msg_id, "g1", -3, kind="group", sender=sender, text=text, root=question, parent=question,
                                  at=self.base + after, in_topic=True))

    def assert_still_asks(self, thread, last):
        thing = self.thing(thread)
        self.assertNotIn("done", thing)
        self.assertEqual(thing["last"], last)
        self.assertNotEqual((thing.get("owner_response") or {}).get("kind"), "reply")
        self.assertEqual(self.c.inbox_collect({})["things"], self.c.inbox_collect({})["things"])

    def test_answering_only_the_newer_of_two_mentions_leaves_the_thread_open(self):
        # Another person's earlier question, and the same person's earlier question: neither has an answer.
        for second in ("u_b", "u_a"):
            with self.subTest(second=second):
                self.setUp()
                thread = self.two_mentions(second)
                self.answer_under("q2", 120)
                self.assert_still_asks(thread, "1")  # the earlier question is what the thread still shows
                self.assertEqual(self.thing("g1:q2")["done"], "replied")  # the topic under the newer one is answered

    def test_answering_only_the_newer_of_two_quoted_mentions_leaves_the_quoted_thread_open(self):
        thread = self.two_mentions("u_b", original="o")
        self.answer_under("q2", 120)
        self.assert_still_asks(thread, "3")  # quotes stay filed under the old message: both are still shown

    def test_both_mentions_answered_under_themselves_settle_the_thread(self):
        thread = self.two_mentions()
        self.answer_under("q1", 100, "r1", text="预算下周定")
        self.assert_still_asks(thread, "2")  # the newer question still waits
        self.answer_under("q2", 120, "r2", text="明天")
        thing = self.thing(thread)
        self.assertEqual(thing["done"], "replied")
        self.assertEqual({k: thing["owner_response"][k] for k in ("kind", "text", "on", "position")},
                         {"kind": "reply", "text": "明天", "on": "q2", "position": "r2"})

    def test_an_earlier_mention_answered_in_the_same_place_does_not_hold_the_thread(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.base = time.time() - 3600
        self.c.on_message(message("q1", "g1", 1, kind="group", sender="u_a", at_me=True, text="预算", at=self.base))
        self.c.on_message(message("m1", "g1", 2, kind="group", sender=ME, text="预算下周定", at=self.base + 30))
        self.c.on_message(message("q2", "g1", 3, kind="group", sender="u_b", at_me=True, text="那什么时候", at=self.base + 60))
        self.answer_under("q2", 120)
        # What is left in the main timeline ends with the user's own answer: the thread is settled by that, as before.
        thing = self.thing("g1")
        self.assertEqual((thing["done"], thing["owner_response"]["text"]), ("replied", "预算下周定"))

    def test_an_earlier_mention_whose_answer_is_not_certain_holds_the_thread(self):
        thread = self.two_mentions()
        self.answer_under("q1", 80, "x", sender="u_c", text="我也想知道")
        self.answer_under("q1", 100, "r1", text="在的")  # may answer the third person, not the question
        self.answer_under("q2", 120, "r2")
        self.assertNotIn(thread, [t["thread"] for t in self.c.inbox_collect({})["things"]])  # nothing new is claimed for it

    def test_an_earlier_message_that_does_not_mention_me_does_not_hold_the_thread(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.base = time.time() - 3600
        self.c.on_message(message("p1", "g1", 1, kind="group", sender="u_a", text="早上的通知", at=self.base))
        self.c.on_message(message("q2", "g1", 2, kind="group", sender="u_b", at_me=True, text="请确认", at=self.base + 60))
        self.answer_under("q2", 120)
        self.assertEqual(self.thing("g1")["done"], "replied")

    def mention_then_my_quote_of_something_else(self, original, quote_root):
        """An earlier mention q1, an unrelated message x, the user's own message that explicitly quotes x, then a newer
        mention q2 that the user answers under itself. original: where the mentions are written ("" or the old
        message they quote); quote_root: the root the user's quote of x carries."""
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.base = time.time() - 3600
        if original:
            self.c.on_message(message(original, "g1", 1, kind="group", sender="u_c", text="旧消息", at=self.base - 900))
        self.c.on_message(message("q1", "g1", 2, kind="group", sender="u_a", at_me=True, text="预算", root=original,
                                  parent=original, at=self.base))
        self.c.on_message(message("x", "g1", 3, kind="group", sender="u_c", text="无关", root=original, parent=original,
                                  at=self.base + 20))
        self.c.on_message(message("mx", "g1", 4, kind="group", sender=ME, text="细节稍后发", root=quote_root, parent="x",
                                  at=self.base + 40))
        self.c.on_message(message("q2", "g1", 5, kind="group", sender="u_b", at_me=True, text="那什么时候", root=original,
                                  parent=original and "q1", at=self.base + 60))
        self.answer_under("q2", 120)
        return "g1:" + original if original else "g1"

    def test_my_quote_of_an_unrelated_message_does_not_answer_the_earlier_mention(self):
        # In the quoted thread; in the main timeline with the quote filed there; and with the quote filed under x.
        for original, quote_root, last in (("o", "o", "5"), ("", "", "2"), ("", "x", "2")):
            with self.subTest(original=original, quote_root=quote_root):
                self.setUp()
                thread = self.mention_then_my_quote_of_something_else(original, quote_root)
                things = {t["thread"]: t for t in self.c.inbox_collect({})["things"]}
                reply = (things.get(thread) or {}).get("owner_response") or {}
                self.assertNotEqual(reply.get("on"), "q2", things.get(thread))  # not settled by the answer to q2
                self.assert_still_asks(thread, last)

    def group_with_a_mention(self, kind="group", asker="u_a"):
        """A mention q1 of the user and an unrelated message x after it, in the main timeline of a chat."""
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.base = time.time() - 3600
        self.c.on_message(message("q1", "g1", 1, kind=kind, sender=asker, at_me=True, text="预算", at=self.base))
        self.c.on_message(message("x", "g1", 2, kind=kind, sender="u_c", text="无关", at=self.base + 20))

    def say(self, msg_id, position, after, text, parent="", sender=ME, at_me=False, kind="group", root="", in_topic=False):
        self.c.on_message(message(msg_id, "g1", position, kind=kind, sender=sender, text=text, root=root, parent=parent,
                                  at_me=at_me, at=self.base + after, in_topic=in_topic))

    def test_my_quote_of_an_unrelated_message_leaves_the_mention_before_it_open(self):
        # The quoted message is somebody else's, and the user's own earlier message.
        for quoted in ("x", "mine"):
            with self.subTest(quoted=quoted):
                self.setUp()
                self.group_with_a_mention()
                if quoted == "mine":
                    self.say("mine", 3, 30, "细节稍后发", parent="x")
                self.say("mx", 4, 40, "补一句", parent=quoted)
                self.assert_still_asks("g1", "1")  # the mention is what the thread shows and what a reply goes to
                thing = self.thing("g1")
                self.assertEqual((thing["kind"], thing["preview"]), ("mention", "预算"))
                self.assertNotIn("owner_response", thing)
                self.assertNotIn("无关", thing["context"])  # nothing after the question is passed off as its answer

    def test_my_quote_of_only_the_newer_mention_leaves_the_earlier_one_open(self):
        # The newer question is another person's, and the same person's.
        for second in ("u_b", "u_a"):
            with self.subTest(second=second):
                self.setUp()
                self.group_with_a_mention()
                self.say("q2", 3, 60, "那什么时候", sender=second, at_me=True)
                self.say("m2", 4, 90, "明天", parent="q2")
                self.assert_still_asks("g1", "1")
                # Answering the earlier one too, by quoting it, settles the thread as before.
                self.say("m1", 5, 120, "预算下周定", parent="q1")
                thing = self.thing("g1")
                # The reply text is the user's run of messages at the end of the thread, joined as before.
                self.assertEqual((thing["done"], thing["owner_response"]["on"], thing["owner_response"]["text"]),
                                 ("replied", "q1", "明天\n预算下周定"))

    def test_my_quote_in_a_thread_of_quotes_leaves_the_mention_before_it_open(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.base = time.time() - 3600
        self.say("o", 1, -900, "旧消息", sender="u_c")
        self.say("q1", 2, 0, "预算", sender="u_a", at_me=True, root="o", parent="o")
        self.say("x", 3, 20, "无关", sender="u_c", root="o", parent="o")
        self.say("mx", 4, 40, "细节稍后发", root="o", parent="x")
        self.assert_still_asks("g1:o", "2")
        self.say("m1", 5, 60, "预算下周定", root="o", parent="q1")
        self.assertEqual(self.thing("g1:o")["done"], "replied")

    def test_what_settled_a_thread_before_still_settles_it(self):
        def settled(build, thread="g1"):
            self.setUp()
            build()
            thing = self.thing(thread)
            self.assertEqual(thing.get("done"), "replied", thing)
            return thing["owner_response"]

        def plain_after_the_mention():
            self.group_with_a_mention()
            self.say("m", 3, 40, "预算下周定")  # names no message: answers what came before, as it always did

        def quote_after_a_plain_answer():
            self.group_with_a_mention()
            self.say("m", 3, 40, "预算下周定")
            self.say("mx", 4, 60, "细节稍后发", parent="x")  # the mention was answered already

        def group_without_a_mention():
            self.sign_in()
            self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
            self.base = time.time() - 3600
            self.say("p1", 1, 0, "早上的通知", sender="u_a")
            self.say("x", 2, 20, "无关", sender="u_c")
            self.say("mx", 3, 40, "好的", parent="x")

        def direct_chat():
            self.sign_in()
            self.base = time.time() - 3600
            self.c.on_message(message("q1", "g1", 1, at_me=True, text="预算", at=self.base))
            self.c.on_message(message("x", "g1", 2, text="无关", at=self.base + 20))
            self.c.on_message(message("mx", "g1", 3, sender=ME, text="好的", parent="x", at=self.base + 40))

        def bot_chat():
            self.sign_in()
            self.base = time.time() - 3600
            self.c.on_message(message("q1", "g1", 1, kind="bot", at_me=True, text="预算", at=self.base))
            self.c.on_message(message("x", "g1", 2, kind="bot", text="无关", at=self.base + 20))
            self.c.on_message(message("mx", "g1", 3, kind="bot", sender=ME, text="好的", parent="x", at=self.base + 40))

        def reply_inside_a_topic():
            self.sign_in()
            self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
            self.base = time.time() - 3600
            self.say("t", 1, 0, "话题里的回复", sender="u_c")
            self.say("a1", -3, 20, "请确认", sender="u_a", at_me=True, root="t", parent="t", in_topic=True)
            self.say("x", -3, 30, "无关", sender="u_c", root="t", parent="t", in_topic=True)
            self.say("mx", -3, 40, "好的", root="t", parent="x", in_topic=True)

        self.assertNotIn("on", settled(plain_after_the_mention))
        self.assertEqual(settled(quote_after_a_plain_answer)["on"], "x")
        self.assertEqual(settled(group_without_a_mention)["on"], "x")
        self.assertEqual(settled(direct_chat)["on"], "x")
        self.assertEqual(settled(bot_chat)["on"], "x")
        self.assertEqual(settled(reply_inside_a_topic, "g1:t")["on"], "x")  # replies inside a topic are not judged here

    def settle(self, *threads):
        return self.c.inbox_settle({"threads": list(threads)})["settled"]

    def collect_then_settle_keeps_asking(self, thread, last):
        """inbox.collect and then inbox.settle for the same thread, twice: still asking, and not settled."""
        for _ in range(2):
            self.assert_still_asks(thread, last)
            self.assertEqual(self.settle(thread), {})

    def test_settle_leaves_open_what_collect_still_shows_as_asking(self):
        def only_the_newer_mention(second):
            self.group_with_a_mention()
            self.say("q2", 3, 60, "那什么时候", sender=second, at_me=True)
            self.say("m2", 4, 90, "明天", parent="q2")
            return "g1", "1"

        def unrelated_quote(mute="normal"):
            self.group_with_a_mention()
            self.backend.chats["g1"]["mute"] = mute
            self.say("mx", 3, 40, "细节稍后发", parent="x")
            return "g1", "1"

        def thread_of_quotes():
            self.sign_in()
            self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
            self.base = time.time() - 3600
            self.say("o", 1, -900, "旧消息", sender="u_c")
            self.say("q1", 2, 0, "预算", sender="u_a", at_me=True, root="o", parent="o")
            self.say("x", 3, 20, "无关", sender="u_c", root="o", parent="o")
            self.say("mx", 4, 40, "细节稍后发", root="o", parent="x")
            return "g1:o", "2"

        def my_message_under_another_topic(mute="normal", later=False):
            self.group_with_a_mention()
            self.backend.chats["g1"]["mute"] = mute
            self.say("mx", 3, 40, "细节稍后发", root="x", parent="x")  # filed under x, not in the main timeline
            if later:
                self.say("y", 4, 60, "还有一件", sender="u_b")
            return "g1", "4" if later else "1"

        cases = {
            "only the newer mention answered, another person asked it": lambda: only_the_newer_mention("u_b"),
            "only the newer mention answered, the same person asked it": lambda: only_the_newer_mention("u_a"),
            "my quote of an unrelated message": unrelated_quote,
            "my quote of an unrelated message, muted group": lambda: unrelated_quote("muted"),
            "my quote of an unrelated message in a thread of quotes": thread_of_quotes,
            "my message under another topic": my_message_under_another_topic,
            "my message under another topic, muted group, a later message": lambda: my_message_under_another_topic(
                "muted", later=True),
        }
        for name, build in cases.items():
            with self.subTest(name):
                self.setUp()
                thread, last = build()
                self.collect_then_settle_keeps_asking(thread, last)

    def test_settle_reports_replied_once_the_shown_mention_is_answered(self):
        # In the main timeline: only the newer of two mentions first, then the one the thread still shows.
        self.group_with_a_mention()
        self.say("q2", 3, 60, "那什么时候", sender="u_b", at_me=True)
        self.say("m2", 4, 90, "明天", parent="q2")
        self.collect_then_settle_keeps_asking("g1", "1")
        self.say("m1", 5, 120, "预算下周定", parent="q1")
        self.assertEqual(self.thing("g1")["done"], "replied")
        self.assertEqual(self.settle("g1"), {"g1": "replied"})
        # In a thread of quotes.
        self.setUp()
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.base = time.time() - 3600
        self.say("o", 1, -900, "旧消息", sender="u_c")
        self.say("q1", 2, 0, "预算", sender="u_a", at_me=True, root="o", parent="o")
        self.say("x", 3, 20, "无关", sender="u_c", root="o", parent="o")
        self.say("mx", 4, 40, "细节稍后发", root="o", parent="x")
        self.collect_then_settle_keeps_asking("g1:o", "2")
        self.say("m1", 5, 60, "预算下周定", root="o", parent="q1")
        self.assertEqual(self.thing("g1:o")["done"], "replied")
        self.assertEqual(self.settle("g1:o"), {"g1:o": "replied"})

    def test_settle_is_as_before_where_no_mention_waits(self):
        # A message that names nothing answers what came before it.
        self.group_with_a_mention()
        self.say("m", 3, 40, "预算下周定")
        self.assertEqual(self.settle("g1"), {"g1": "replied"})
        # A group with no mention: the user's quote settles it, and a muted one with nothing for the user is muted.
        self.setUp()
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "muted"}
        self.base = time.time() - 3600
        self.say("p1", 1, 0, "早上的通知", sender="u_a")
        self.say("x", 2, 20, "无关", sender="u_c")
        self.c.inbox_collect({})  # reads the mute state, as a poll does
        self.assertEqual(self.settle("g1"), {"g1": "muted"})
        self.say("mx", 3, 40, "好的", parent="x")
        self.assertEqual(self.settle("g1"), {"g1": "replied"})
        # A direct chat: the user's last message settles it whatever it quotes.
        self.setUp()
        self.sign_in()
        self.base = time.time() - 3600
        self.c.on_message(message("q1", "c1", 1, at_me=True, text="预算", at=self.base))
        self.c.on_message(message("x", "c1", 2, text="无关", at=self.base + 20))
        self.c.on_message(message("mx", "c1", 3, sender=ME, text="好的", parent="x", at=self.base + 40))
        self.assertEqual(self.settle("c1"), {"c1": "replied"})

    def test_settle_keeps_its_other_reasons_for_a_thread_that_still_asks(self):
        # Read in Feishu, and no longer readable: decided as before, whatever the thread shows.
        self.group_with_a_mention()
        self.say("mx", 3, 40, "细节稍后发", parent="x")
        self.assertEqual(self.settle("g1"), {})
        self.backend.chat_read_states = lambda ids: {c: {"id": c, "kind": "group", "unread": 0, "read_position": 3,
                                                         "last_position": 3} for c in ids}
        self.assertEqual(self.settle("g1"), {"g1": "read"})
        self.backend.chat_read_states = lambda ids: {c: {"id": c, "unreadable": True} for c in ids}
        self.assertEqual(self.settle("g1"), {"g1": "gone"})

    def test_my_reaction_on_the_waiting_mention_is_reported_like_on_any_asking_thread(self):
        # The same mention alone in the thread, and with the user's quote of an unrelated message after it.
        seen = []
        for quote in (False, True):
            self.setUp()
            self.group_with_a_mention()
            self.backend.owner_reacted["q1"] = ["OK"]
            if quote:
                self.say("mx", 3, 40, "细节稍后发", parent="x")
            evidence = self.thing("g1").get("owner_response") or {}
            seen.append((evidence.get("kind"), evidence.get("on")))
        self.assertEqual(seen, [("reaction", "q1"), ("reaction", "q1")])

    def test_my_quote_of_the_earlier_mention_itself_answers_it(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.base = time.time() - 3600
        self.c.on_message(message("o", "g1", 1, kind="group", sender="u_c", text="旧消息", at=self.base - 900))
        self.c.on_message(message("q1", "g1", 2, kind="group", sender="u_a", at_me=True, text="预算", root="o", parent="o",
                                  at=self.base))
        self.c.on_message(message("m1", "g1", 3, kind="group", sender=ME, text="预算下周定", root="o", parent="q1",
                                  at=self.base + 30))
        self.c.on_message(message("q2", "g1", 4, kind="group", sender="u_b", at_me=True, text="那什么时候", root="o",
                                  parent="m1", at=self.base + 60))
        self.answer_under("q2", 120)
        thing = self.thing("g1:o")
        self.assertEqual((thing["done"], thing["owner_response"]["on"]), ("replied", "q2"))

    def test_a_thread_settled_where_it_was_asked_keeps_that_result(self):
        thread = self.two_mentions()
        self.answer_under("q2", 120)
        self.c.on_message(message("m3", "g1", 3, kind="group", sender=ME, text="都确认了", at=self.base + 180))
        thing = self.thing(thread)
        self.assertEqual(thing["done"], "replied")
        self.assertEqual(thing["owner_response"]["text"], "都确认了")  # the answer written there, not the one elsewhere

    def test_someone_writing_after_the_answered_question_keeps_the_thread_open(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.base = time.time() - 3600
        self.c.on_message(message("q1", "g1", 1, kind="group", sender="u_a", at_me=True, text="请确认", at=self.base))
        self.c.on_message(message("n2", "g1", 2, kind="group", sender="u_b", text="还有一件", at=self.base + 60))
        self.answer_under("q1", 120)
        self.assert_still_asks("g1", "2")  # the newer message was never answered: it is not closed with the question

    def test_a_failed_reaction_read_changes_nothing(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        self.backend.reaction_error = RuntimeError("gateway")
        thing = self.thing("c1")
        self.assertNotIn("owner_response", thing)
        self.assertNotIn("done", thing)
        self.backend.reaction_error = None
        self.backend.owner_reacted["m1"] = ["OK"]
        self.assertEqual(self.thing("c1")["owner_response"]["on"], "m1")

    def test_recoverable_reaction_failures_back_off_with_a_cap(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        self.backend.reaction_error = HTTPReactionError(status_code=503)
        start = time.time()
        for offset in (0, 30, 90, 210, 510):
            with mock.patch("larkx_persona.connector.time.time", return_value=start + offset):
                self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 5)
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 809):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 5)
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 810):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 6)
        self.assertIn("status=503 category=recoverable error=HTTPReactionError retry_in=30s", self.hub.logs[0])
        self.assertIn("retry_in=300s suppressed=3", self.hub.logs[1])

    def test_429_and_network_reaction_failures_are_recoverable(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        start = time.time()
        self.backend.reaction_error = HTTPReactionError(status=429)
        with mock.patch("larkx_persona.connector.time.time", return_value=start):
            self.c.inbox_collect({})
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 29):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.assertIn("status=429 category=recoverable", self.hub.logs[0])
        # A timeout or subclassed connection error without HTTP status also backs off as recoverable.
        self.backend.reaction_error = TimeoutError("timed out")
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 30):
            self.c.inbox_collect({})
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 59):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 2)
        self.assertIn("status=unknown category=recoverable error=TimeoutError retry_in=30s", self.hub.logs[-1])

    def test_auth_reaction_failures_pause_until_login_changes(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        start = time.time()
        self.backend.reaction_error = HTTPReactionError(code=401)
        with mock.patch("larkx_persona.connector.time.time", return_value=start):
            self.c.inbox_collect({})
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 1799):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.c.logout({})
        self.backend.reaction_error = HTTPReactionError(response=ReactionResponse(403))
        self.sign_in()
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 1):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 2)
        self.assertIn("status=401 category=auth", self.hub.logs[0])
        self.assertIn("retry_in=1800s", self.hub.logs[0])
        self.assertIn("status=403 category=auth", self.hub.logs[1])
        # Refreshing credentials clears the cooldown without requiring a full logout/login cycle.
        self.c._save_credentials({"token": "refreshed"})
        self.backend.reaction_error = Expired("session expired")
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 2):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 3)
        self.assertIn("status=unknown category=auth error=Expired retry_in=1800s", self.hub.logs[-1])

    def test_non_recoverable_client_errors_pause_until_cooldown_expires(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        start = time.time()
        self.backend.reaction_error = HTTPReactionError(status_code=404)
        with mock.patch("larkx_persona.connector.time.time", return_value=start):
            self.c.inbox_collect({})
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 1799):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.assertIn("status=404 category=non-recoverable", self.hub.logs[0])
        self.assertIn("retry_in=1800s", self.hub.logs[0])
        self.backend.reaction_error = HTTPReactionError(status_code=400)
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 1800):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 2)
        self.assertIn("status=400 category=non-recoverable", self.hub.logs[1])

    def test_reaction_failure_logs_are_merged_and_success_reports_recovery(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        start = time.time()
        self.backend.reaction_error = HTTPReactionError(status=502)
        with mock.patch("larkx_persona.connector.time.time", return_value=start):
            self.c.inbox_collect({})
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 30):
            self.c.inbox_collect({})
        self.assertEqual(len(self.hub.logs), 1)
        self.backend.reaction_error = None
        self.backend.owner_reacted["m1"] = ["OK"]
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 90):
            thing = self.thing("c1")
        self.assertEqual(len(self.backend.reaction_lookups), 3)
        self.assertEqual(thing["owner_response"]["on"], "m1")
        self.assertIn("recovered", self.hub.logs[-1])
        self.assertIn("suppressed=1", self.hub.logs[-1])
        self.assertIsNone(self.c._reaction_failure)

    def test_reaction_error_status_falls_back_to_unknown_and_backs_off_when_repeated(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        start = time.time()
        self.backend.reaction_error = RuntimeError("gateway")
        with mock.patch("larkx_persona.connector.time.time", return_value=start):
            self.c.inbox_collect({})
        self.assertIn("status=unknown category=unknown error=RuntimeError", self.hub.logs[0])
        # Second consecutive unknown error happens immediately (legacy compatibility) and then triggers backoff.
        with mock.patch("larkx_persona.connector.time.time", return_value=start):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 2)
        self.assertEqual(len(self.hub.logs), 1)
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 29):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 2)
        with mock.patch("larkx_persona.connector.time.time", return_value=start + 30):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 3)

    def test_reaction_reads_are_bounded_per_poll(self):
        self.sign_in()
        for i in range(30):
            chat = "c%d" % i
            for j in range(3):
                self.c.on_message(message("m%d_%d" % (i, j), chat, j + 1))
        self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.assertEqual(len(self.backend.reaction_lookups[0]), 20)

    def test_every_candidate_is_read_in_turn(self):
        # More candidates than one request takes: each poll reads the longest unread, so none is starved by the
        # ones that happen to come first, even as earlier reads go stale again.
        self.sign_in()
        for i in range(30):
            chat = "c%d" % i
            for j in range(3):
                self.c.on_message(message("m%d_%d" % (i, j), chat, j + 1))
        t = time.time()
        for k in range(5):
            with mock.patch("larkx_persona.connector.time.time", return_value=t + k * 200):
                self.c.inbox_collect({})
        read = set(i for ids in self.backend.reaction_lookups for i in ids)
        self.assertEqual(len(read), 90)

    def test_plain_group_topics_are_not_looked_up(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c.on_message(message("m1", "g1", 1, kind="group", text="大家看下"))
        self.c.on_message(message("m2", "g2", 1, kind="group", text="@你 看下", at_me=True))
        self.c.inbox_collect({})
        self.assertEqual([i for ids in self.backend.reaction_lookups for i in ids], ["m2"])

    def test_old_messages_are_read_again_less_often(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, at=time.time() - 86400))
        self.c.inbox_collect({})
        with mock.patch("larkx_persona.connector.time.time", return_value=time.time() + 600):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        with mock.patch("larkx_persona.connector.time.time", return_value=time.time() + 2000):
            self.c.inbox_collect({})
        self.assertEqual(len(self.backend.reaction_lookups), 2)

    def test_folded_group_noise_is_not_looked_up(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.thing("g1")
        self.assertEqual(self.backend.reaction_lookups, [])

    def test_my_reply_is_handed_over_with_its_words(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, text="初稿什么时候好"))
        self.c.on_message(message("m2", "c1", 2, sender=ME, text="明天发你", parent="m1"))
        self.c.on_message(message("m3", "c1", 3, sender=ME, text="今天在改"))
        thing = self.thing("c1")
        self.assertEqual(thing["done"], "replied")
        self.assertNotIn("last", thing)
        reply = thing["owner_response"]
        self.assertEqual((reply["kind"], reply["text"], reply["position"]), ("reply", "明天发你\n今天在改", "3"))
        self.assertNotIn("on", reply)
        self.assertEqual(self.backend.reaction_lookups, [])

    def test_a_group_message_is_folded_and_a_mention_is_not(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        thing = self.thing("g1")
        self.assertEqual((thing["kind"], thing["tier"]), ("group", "noise"))
        self.assertEqual(self.c.store.chat("g1")["mute"], "unknown")
        self.c.on_message(message("m2", "g1", 2, kind="group", at_me=True))
        thing = self.thing("g1")
        self.assertEqual(thing["kind"], "mention")
        self.assertNotIn("tier", thing)

    def test_a_muted_group_without_a_mention_is_not_collected_but_is_archived(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "安静群", "last_position": 0, "mute": "muted"}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        # _name_chat already fetched chat_info for the new group and persisted its verified mute state.
        self.assertEqual(self.backend.chat_info_calls, ["g1"])
        row = self.c.store.chat("g1")
        self.assertEqual(row["mute"], "muted")
        self.assertGreater(row["checked_at"], 0)
        self.assertEqual(self.c.inbox_collect({})["things"], [])
        self.assertEqual(self.backend.chat_info_calls, ["g1"])
        batches = self.c.archive_changes({"cursor": "", "limit": 20})["batches"]
        self.assertEqual(len(batches), 1)
        self.assertTrue(batches[0]["chat"]["muted"])
        self.assertEqual([m["id"] for m in batches[0]["messages"]], ["m1"])
        self.assertEqual(self.backend.chat_info_calls, ["g1"])

    def test_archive_refreshes_unknown_group_mute_states_and_fails_closed(self):
        self.sign_in()
        for i, state in enumerate(("muted", "normal", "unknown")):
            chat = "g%d" % i
            self.backend.chats[chat] = {"name": "群%d" % i, "last_position": 0, "mute": state}
            self.c.on_message(message("m%d" % i, chat, 1, kind="group"))
            # Simulate an unverified group (e.g. migrated store or failed initial naming lookup).
            self.c.store.mute_chat(chat, "unknown", 0)
        self.c.on_message(message("mdm", "d1", 1, kind="dm"))
        self.backend.chat_info_calls.clear()

        batches = self.c.archive_changes({"cursor": "", "limit": 20})["batches"]
        by_id = {b["chat"]["id"]: b["chat"] for b in batches}
        self.assertEqual(set(self.backend.chat_info_calls), {"g0", "g1", "g2"})
        self.assertIs(by_id["g0"]["muted"], True)
        self.assertIs(by_id["g1"]["muted"], False)
        # Still unknown after lookup -> fail closed so the hub never ingests it as an unmuted RuleGroup.
        self.assertIs(by_id["g2"]["muted"], True)
        self.assertNotIn("muted", by_id["d1"])
        self.assertEqual(self.c.store.chat("g0")["mute"], "muted")
        self.assertEqual(self.c.store.chat("g1")["mute"], "normal")
        self.assertEqual(self.c.store.chat("g2")["mute"], "unknown")
        self.assertGreater(self.c.store.chat("g2")["checked_at"], 0)

    def test_archive_fails_closed_when_mute_lookup_fails_or_signed_out(self):
        # Signed out: cannot query upstream; archive fails closed without marking checked_at fresh.
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.c.store.mute_chat("g1", "unknown", 0)
        batches = self.c.archive_changes({"cursor": "", "limit": 20})["batches"]
        self.assertIs(batches[0]["chat"]["muted"], True)
        self.assertEqual(self.c.store.chat("g1")["checked_at"], 0)

        # Signed in, but upstream lookup fails: falls back to unknown, backs off, and still reports muted=True.
        self.sign_in()
        self.backend.chats["g2"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.c.on_message(message("m2", "g2", 1, kind="group"))
        self.c.store.mute_chat("g2", "unknown", 0)
        with mock.patch.object(self.backend, "chat_info", side_effect=RuntimeError("offline")):
            batches = self.c.archive_changes({"cursor": "1", "limit": 20})["batches"]
        self.assertIs(batches[0]["chat"]["muted"], True)
        row = self.c.store.chat("g2")
        self.assertEqual(row["mute"], "unknown")
        self.assertGreater(row["checked_at"], 0)

    def test_archive_uses_batch_chat_infos_and_respects_refresh_cap(self):
        self.sign_in()
        batch_calls = []

        def fake_chat_infos(chat_ids):
            batch_calls.append(list(chat_ids))
            return {cid: dict(self.backend.chats.get(cid, {"name": "", "last_position": 0, "mute": "unknown"}))
                    for cid in chat_ids}

        self.backend.chat_infos = fake_chat_infos
        for i, state in enumerate(("normal", "muted", "normal")):
            chat = "g%d" % i
            self.backend.chats[chat] = {"name": "群%d" % i, "last_position": 0, "mute": state}
            self.c.on_message(message("m%d" % i, chat, 1, kind="group", at=time.time() - 100 + i))
            self.c.store.mute_chat(chat, "unknown", 0)
        self.backend.chat_info_calls.clear()

        with mock.patch("larkx_persona.connector.MUTE_REFRESH_MOST", 2):
            batches = self.c.archive_changes({"cursor": "", "limit": 20})["batches"]
        # One batch RPC covering at most MUTE_REFRESH_MOST chats (newest activity first when all checked_at=0).
        self.assertEqual(len(batch_calls), 1)
        self.assertEqual(batch_calls[0], ["g2", "g1"])
        self.assertEqual(self.backend.chat_info_calls, [])
        by_id = {b["chat"]["id"]: b["chat"] for b in batches}
        self.assertIs(by_id["g2"]["muted"], False)
        self.assertIs(by_id["g1"]["muted"], True)
        # g0 exceeded the per-call cap and remained unknown -> fails closed as muted=True rather than leaking.
        self.assertIs(by_id["g0"]["muted"], True)
        self.assertEqual(self.c.store.chat("g0")["mute"], "unknown")

    def test_mute_state_changes_refresh_within_shortened_window_including_older_chats(self):
        self.sign_in()
        self.assertLessEqual(connector_mod.MUTE_REFRESH_SECONDS, 300)
        stale_at = time.time() - connector_mod.MUTE_REFRESH_SECONDS - 1
        old_msg_at = time.time() - (connector_mod.INBOX_DAYS + 2) * 86400
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.c.on_message(message("m1", "g1", 1, kind="group", at=old_msg_at))
        self.c.store.mute_chat("g1", "normal", stale_at)
        # User mutes the group after >INBOX_DAYS of inactivity: archive_changes refreshes it before reporting.
        self.backend.chats["g1"]["mute"] = "muted"
        batches = self.c.archive_changes({"cursor": "", "limit": 20})["batches"]
        self.assertIs(batches[0]["chat"]["muted"], True)
        self.assertEqual(self.c.store.chat("g1")["mute"], "muted")

        # User unmutes the group: after the shortened refresh window, archive_changes reports muted=False.
        self.c.store.mute_chat("g1", "muted", time.time() - connector_mod.MUTE_REFRESH_SECONDS - 1)
        self.backend.chats["g1"]["mute"] = "normal"
        self.c.on_message(message("m2", "g1", 2, kind="group"))
        batches = self.c.archive_changes({"cursor": "1", "limit": 20})["batches"]
        self.assertIs(batches[0]["chat"]["muted"], False)
        self.assertEqual(self.c.store.chat("g1")["mute"], "normal")

    def test_a_mention_in_a_muted_group_is_still_triaged(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "安静群", "last_position": 0, "mute": "muted"}
        self.c.on_message(message("m1", "g1", 1, kind="group", at_me=True))
        thing = self.thing("g1")
        self.assertEqual(thing["kind"], "mention")
        self.assertNotIn("tier", thing)
        self.assertNotIn("done", thing)

    def test_my_last_reply_still_settles_a_muted_group(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "安静群", "last_position": 0, "mute": "muted"}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.c.on_message(message("m2", "g1", 2, kind="group", sender=ME))
        thing = self.thing("g1")
        self.assertEqual(thing["done"], "replied")
        self.assertEqual(thing["extra"]["rule_tier"], "fyi")

    def test_a_normal_group_uses_model_triage_with_the_users_rules(self):
        self.sign_in()
        self.c.rules = "项目动态通常归为 fyi"
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        thing = self.thing("g1")
        self.assertEqual(thing["kind"], "group")
        self.assertNotIn("tier", thing)
        self.assertEqual(thing["extra"]["rule_tier"], "noise")
        self.assertEqual(thing["rules"], self.c.rules)

    def test_opted_in_product_question_and_followup_reach_model_triage(self):
        self.sign_in()
        self.c.inbox_triage_chats = {"g1"}
        self.c.rules = "Questions about the reports I own need my attention."
        self.backend.chats["g1"] = {"name": "Reports", "mute": "unknown"}
        question = message("q1", "g1", 1, kind="group", text="Does the report support nightly builds?")
        question["mentions"] = [{"label": "@HelpBot"}]
        self.c.on_message(question)
        first = self.thing("g1")
        self.assertNotIn("tier", first)
        self.assertEqual(first["extra"]["rule_tier"], "noise")
        self.assertEqual(first["rules"], self.c.rules)
        self.assertIn("@HelpBot", first["context"])

        self.c.store.mute_chat("g1", "muted", time.time())
        self.c.on_message(message("a1", "g1", 2, kind="group", text="Anyone bringing lunch?", root="lunch"))
        self.c.on_message(message("q2", "g1", 3, kind="group", text="Could you add support?", root="q1"))
        followup = self.thing("g1:q1")
        self.assertNotIn("tier", followup)
        self.assertEqual(followup["extra"]["rule_tier"], "noise")
        self.assertEqual(followup["last"], "3")
        self.assertIn("Does the report support nightly builds?", followup["context"])
        self.assertIn("最新消息：", followup["context"])
        self.assertNotIn("lunch", followup["context"])
        self.assertIn("Could you add support?", followup["preview"])
        self.assertNotIn("g1", {t["thread"] for t in self.c.inbox_collect({})["things"]})

        unrelated = self.thing("g1:lunch")
        self.assertNotIn("tier", unrelated)
        self.assertEqual(unrelated["extra"]["rule_tier"], "noise")
        self.assertNotIn("the report", unrelated["context"])
        self.c.on_message(message("u1", "g2", 1, kind="group", text="Anyone bringing lunch?"))
        self.assertEqual(self.thing("g2")["tier"], "noise")

    def test_topic_mention_context_ends_with_the_preview_body(self):
        self.sign_in()
        text = "Please check the coverage report for tomorrow."
        latest = message("q1", "g1", 1, kind="group", root="q1", at_me=True, text=text)
        latest["mentions"] = [{"label": "@Owner"}]
        self.c.on_message(latest)

        thing = self.thing("g1:q1")
        self.assertEqual(thing["kind"], "mention")
        self.assertEqual(thing["preview"], text)
        self.assertIn("提及：@Owner", thing["context"])
        # The hub requires the preview at the end of the context to rule out a clipped preview.
        self.assertTrue(thing["context"].strip().endswith(thing["preview"].strip()))

    def test_last_text_keeps_a_keyword_that_the_preview_cuts_off(self):
        self.sign_in()
        text = "Please review the change below.\n" + "x" * 200 + "\nhttps://git.example.com/group/repo/-/merge_requests/1"
        self.assertGreater(text.index("merge_requests"), 200)
        self.c.on_message(message("m1", "c1", 1, text=text))
        thing = self.thing("c1")
        self.assertEqual(thing["preview"], text[:200])
        self.assertNotIn("merge_requests", thing["preview"])
        self.assertEqual(thing["last_text"], text)
        self.assertIn("merge_requests", thing["last_text"])

    def test_last_text_is_cut_to_4000_characters(self):
        self.sign_in()
        text = "a" * 4000 + "b" * 1000
        self.c.on_message(message("m1", "c1", 1, text=text))
        thing = self.thing("c1")
        self.assertEqual(thing["last_text"], text[:4000])
        self.assertEqual(len(thing["last_text"]), 4000)
        self.assertEqual(thing["preview"], text[:200])

    def test_last_text_is_only_the_newest_message(self):
        self.sign_in()
        older = "Ready for review: https://git.example.com/group/repo/-/merge_requests/1"
        self.c.on_message(message("m1", "c1", 1, text=older))
        self.c.on_message(message("m2", "c1", 2, text="Thanks, I will look at it after lunch."))
        thing = self.thing("c1")
        self.assertIn(older, thing["context"])
        self.assertEqual(thing["last_text"], "Thanks, I will look at it after lunch.")
        self.assertNotIn("merge_requests", thing["last_text"])

    def test_a_newest_message_without_text_sends_no_last_text(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, text="", msg_type="IMAGE", media=[{"kind": "image", "key": "k"}]))
        thing = self.thing("c1")
        self.assertEqual(thing["preview"], "")
        self.assertNotIn("last_text", thing)

    def test_a_settled_thread_sends_no_last_text(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, text="Ready for review: https://git.example.com/group/repo/-/merge_requests/1"))
        self.c.on_message(message("m2", "c1", 2, sender=ME, text="Merged https://git.example.com/group/repo/-/merge_requests/1"))
        thing = self.thing("c1")
        self.assertEqual(thing["done"], "replied")
        self.assertEqual(thing["owner_response"]["kind"], "reply")
        self.assertNotIn("last_text", thing)

    def test_a_folded_group_message_still_carries_last_text(self):
        self.sign_in()
        # No mute state from the server: the group stays "unknown", so its plain messages are folded as noise.
        self.backend.chats["g1"] = {"name": "Project group", "last_position": 0}
        text = "Nightly build notes.\n" + "x" * 200 + "\nhttps://git.example.com/group/repo/-/merge_requests/1"
        self.assertGreater(text.index("merge_requests"), 200)
        self.c.on_message(message("m1", "g1", 1, kind="group", text=text))
        thing = self.thing("g1")
        self.assertEqual((thing["kind"], thing["tier"]), ("group", "noise"))
        self.assertEqual(thing["preview"], text[:200])
        self.assertNotIn("merge_requests", thing["preview"])
        self.assertEqual(thing["last_text"], text)

    def test_a_topic_mention_carries_only_the_newest_message_as_last_text(self):
        self.sign_in()
        older = "First draft: https://git.example.com/group/repo/-/merge_requests/1"
        newest = "Updated after review.\n" + "y" * 200 + "\nhttps://git.example.com/group/repo/-/merge_requests/2"
        self.assertGreater(newest.index("merge_requests"), 200)
        self.c.on_message(message("q1", "g1", 1, kind="group", root="q1", text=older))
        self.c.on_message(message("q2", "g1", 2, kind="group", root="q1", at_me=True, text=newest))
        thing = self.thing("g1:q1")
        self.assertEqual(thing["kind"], "mention")
        self.assertEqual(thing["preview"], newest[:200])
        self.assertNotIn("merge_requests", thing["preview"])
        self.assertEqual(thing["last_text"], newest)
        self.assertIn(older, thing["context"])
        self.assertNotIn("merge_requests/1", thing["last_text"])

    def test_only_same_topic_reply_settles_even_after_interleaved_activity(self):
        self.sign_in()
        self.c.on_message(message("q1", "g1", 1, kind="group", at_me=True, root="q1"))
        self.c.on_message(message("q2", "g1", 2, kind="group", at_me=True, root="q2"))
        self.c.on_message(message("mine", "g1", 3, kind="group", sender=ME, root="q2"))
        for position in range(4, 14):
            self.c.on_message(message("other%d" % position, "g1", position, kind="group"))
        self.assertEqual(self.thing("g1:q1")["kind"], "mention")
        self.assertNotIn("done", self.thing("g1:q1"))
        settled = self.thing("g1:q2")
        self.assertEqual(settled["done"], "replied")
        self.assertNotIn("last", settled)
        self.assertNotIn("done", self.thing("g1"))
        self.c.on_message(message("answer", "g1", 14, kind="group", sender=ME, root="q1"))
        self.assertEqual(self.thing("g1:q1")["done"], "replied")

    def test_inbox_topic_reply_and_legacy_group_reply_keep_their_routes(self):
        self.sign_in()
        self.c.on_message(message("q1", "g1", 1, kind="group", root="q1"))
        self.c.on_message(message("q2", "g1", 2, kind="group", root="q2"))
        self.c.on_message(message("q3", "g1", 3, kind="group", root="q1"))
        thread = self.thing("g1:q1")["thread"]
        page = self.c.thread_page({"thread": thread, "limit": 1})
        self.assertEqual([m["id"] for m in page["messages"]], ["q3"])
        older = self.c.thread_page({"thread": thread, "before": page["before"]})
        self.assertEqual([m["id"] for m in older["messages"]], ["q1"])
        self.assertEqual(self.c.thread_page({"thread": "g1"})["chat"]["reply"], "larkx_send")
        for _ in range(2):
            self.c.inbox_reply({"thread": thread, "text": "Topic answer", "client_id": "one"})
        self.c.inbox_reply({"thread": "g1", "text": "Group answer", "client_id": "two"})
        self.assertEqual(self.backend.sent, [("g1", "Topic answer", "q1"), ("g1", "Group answer", None)])

    def test_topic_group_root_opens_a_topic_before_a_reply_exists(self):
        self.sign_in()
        normalized = normalize({"msg_id": "q1", "chat_id": "g1", "chat_type": 2, "scope": "topic",
                                "msg_type_name": "TEXT", "position": 1, "content": "Can you help?",
                                "at_me": True, "create_time": time.time() - 60 + 1}, lambda *_: "")
        self.c.on_message(normalized)
        self.assertEqual(self.thing("g1:q1")["last"], "1")
        self.c.on_message(message("q2", "g1", 2, kind="group", root="q1"))
        self.assertEqual(self.thing("g1:q1")["last"], "2")

    def test_topic_replies_with_a_shared_non_positive_position_update_the_item(self):
        # Feishu gives every reply in a topic the same non-positive position; only main-chat messages count up.
        self.sign_in()
        base = time.time() - 600
        self.c.on_message(message("m1", "g1", 10, kind="group", text="Main chat note", at=base))
        self.c.on_message(message("t1", "g1", 11, kind="group", text="Topic question", at=base + 10))
        self.c.on_message(message("r1", "g1", -3, kind="group", text="First reply", at=base + 20, root="t1"))
        self.c.on_message(message("m2", "g1", 12, kind="group", text="Later main chat note", at=base + 30))
        self.c.on_message(message("r2", "g1", -3, kind="group", text="Second reply", at=base + 40, root="t1", at_me=True))

        topics = self.c.store.inbox_topics("g1", 0, 8)
        self.assertEqual([m["id"] for m in topics["t1"]], ["t1", "r1", "r2"])
        self.assertEqual([m["id"] for m in topics[""]], ["m1", "m2"])

        thing = self.thing("g1:t1")
        self.assertEqual(thing["last"], "r2")
        self.assertEqual(thing["kind"], "mention")
        self.assertEqual(thing["preview"], "Second reply")
        self.assertEqual(self.thing("g1")["last"], "12")

        self.c.on_message(message("r3", "g1", -3, kind="group", sender="u_b", text="Third reply", at=base + 50, root="t1"))
        thing = self.thing("g1:t1")
        self.assertEqual(thing["last"], "r3")
        self.assertEqual(thing["preview"], "Third reply")
        self.assertIn({"key": "sender", "value": "u_b", "name": thing["sender"]}, thing["tags"])

    def test_a_stale_mute_state_is_refreshed_and_a_failure_falls_back_to_unknown(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0, "mute": "normal"}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.assertNotIn("tier", self.thing("g1"))
        self.c.store.mute_chat("g1", "normal", time.time() - 3700)
        self.backend.chats["g1"]["mute"] = "muted"
        self.assertEqual(self.c.inbox_collect({})["things"], [])
        self.assertEqual(self.c.store.chat("g1")["mute"], "muted")
        checked_at = time.time() - 3700
        self.c.store.mute_chat("g1", "muted", checked_at)
        with mock.patch.object(self.backend, "chat_info", side_effect=RuntimeError("offline")):
            things = self.c.inbox_collect({})["things"]
        self.assertEqual(len(things), 1)
        self.assertEqual(things[0]["tier"], "noise")
        row = self.c.store.chat("g1")
        self.assertEqual(row["mute"], "unknown")
        self.assertGreater(row["checked_at"], checked_at)

    def test_mute_refresh_is_bounded_and_later_polls_cover_the_rest(self):
        self.sign_in()
        for i in range(4):
            chat = "g%d" % i
            self.backend.chats[chat] = {"name": "群%d" % i, "last_position": 0}
            self.c.on_message(message("m%d" % i, chat, 1, kind="group"))
        self.backend.chat_info_calls.clear()
        with mock.patch("larkx_persona.connector.MUTE_REFRESH_MOST", 2):
            things = self.c.inbox_collect({})["things"]
            self.assertEqual(len(self.backend.chat_info_calls), 2)
            self.assertEqual(len(things), 4)
            self.assertTrue(all(t["tier"] == "noise" for t in things))
            self.c.inbox_collect({})
            self.assertEqual(len(self.backend.chat_info_calls), 4)
        self.assertTrue(all(self.c.store.chat("g%d" % i)["mute"] == "unknown" for i in range(4)))

    def test_inbox_mute_refresh_prioritizes_unknown_and_longest_unchecked_first(self):
        self.sign_in()
        now = time.time()
        for i in range(3):
            chat = "g%d" % i
            self.backend.chats[chat] = {"name": "群%d" % i, "last_position": 0, "mute": "normal"}
            self.c.on_message(message("m%d" % i, chat, 1, kind="group", at=now - 100 + i))
        # g0: known but oldest checked; g1: known and newer stale; g2: unknown.
        self.c.store.mute_chat("g0", "normal", now - 2000)
        self.c.store.mute_chat("g1", "normal", now - 500)
        self.c.store.mute_chat("g2", "unknown", now - 400)
        self.backend.chat_info_calls.clear()

        with mock.patch("larkx_persona.connector.MUTE_REFRESH_MOST", 2):
            self.c.inbox_collect({})
            self.assertEqual(self.backend.chat_info_calls, ["g2", "g0"])
            self.c.inbox_collect({})
            self.assertEqual(self.backend.chat_info_calls, ["g2", "g0", "g1"])

    def test_an_old_chat_database_gets_unknown_mute_state(self):
        path = os.path.join(self.dir.name, "before-mute.db")
        db = sqlite3.connect(path)
        db.execute("CREATE TABLE chats (id TEXT PRIMARY KEY, name TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT 'group', last_at REAL NOT NULL DEFAULT 0)")
        db.execute("INSERT INTO chats (id, name, kind, last_at) VALUES ('g1', '旧群', 'group', 1)")
        db.commit()
        db.close()
        store = Store(path)
        self.addCleanup(store.close)
        row = store.chat("g1")
        self.assertEqual((row["mute"], row["checked_at"]), ("unknown", 0))
        store.mute_chat("g1", "normal", 123)
        self.assertEqual((store.chat("g1")["mute"], store.chat("g1")["checked_at"]), ("normal", 123))

    def test_every_item_carries_a_fallback_tier_and_the_users_rules(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c.on_message(message("m1", "c1", 1))
        self.c.on_message(message("m2", "g1", 1, kind="group"))
        self.assertEqual(self.thing("c1")["extra"]["rule_tier"], "action")
        self.assertEqual(self.thing("g1")["extra"]["rule_tier"], "noise")
        self.assertNotIn("rules", self.thing("c1"))
        self.c.on_message(message("m3", "c1", 2, sender=ME, text="好"))
        self.assertEqual(self.thing("c1")["extra"]["rule_tier"], "fyi")
        rules = Connector(self.backend, self.c.store, self.hub, "  领导的私聊都要处理 " + "x" * 5000)
        self.assertEqual(rules.inbox_collect({})["things"][0]["rules"][:9], "领导的私聊都要处理")
        self.assertEqual(len(rules.inbox_collect({})["things"][0]["rules"]), 4000)

    def test_a_mention_the_user_answered_does_not_count_again(self):
        self.sign_in()
        self.c.on_message(message("m1", "g1", 1, kind="group", at_me=True))
        self.c.on_message(message("m2", "g1", 2, kind="group", sender=ME))
        self.c.on_message(message("m3", "g1", 3, kind="group"))
        self.assertEqual(self.thing("g1")["kind"], "group")

    def test_old_chats_leave_the_inbox(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, at=time.time() - 30 * 86400))
        self.assertEqual(self.c.inbox_collect({})["things"], [])

    def test_a_message_is_kept_once(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        self.c.on_message(message("m1", "c1", 1))
        self.assertEqual(len(self.c.store.messages("c1", 0, 10)), 1)

    def test_an_action_runs_once_per_request(self):
        self.sign_in()
        args = {"chat": "c1", "text": "三点见"}
        first = self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r1"})
        again = self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r1"})
        self.assertEqual(first, again)
        self.assertEqual(self.backend.sent, [("c1", "三点见", None)])

    def test_explicit_mentions_reach_the_backend_but_a_plain_at_name_does_not(self):
        self.sign_in()
        args = {"chat": "c1", "text": "@小明 周五见", "mentions": [{"id": "7001", "name": "小明"}]}
        self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r1"})
        self.assertEqual(self.backend.sent, [("c1", "@小明 周五见", None, args["mentions"])])
        self.c.actions_do({"name": "larkx_send", "args": {"chat": "c1", "text": "@小明 明天见"}, "request_id": "r2"})
        self.assertEqual(self.backend.sent[-1], ("c1", "@小明 明天见", None))

    def test_an_unknown_or_unwritten_mention_is_refused_before_sending(self):
        self.sign_in()
        for mentions in ([{"id": "ou_wrong", "name": "小明"}], [{"id": "7001", "name": "小亮"}]):
            args = {"chat": "c1", "text": "@小明 周五见", "mentions": mentions}
            with self.assertRaises(RpcError):
                self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r1"})
        self.assertEqual(self.backend.sent, [])

    def test_an_agent_reply_mentions_only_a_known_participant(self):
        self.sign_in()
        self.c.on_message(message("m0", "g1", 1, sender="7001", text="小明", kind="group"))
        m = message("m1", "g1", 2, kind="group")
        m["sender_name"] = "小明"
        m["sender"] = ME
        self.c.on_message(m)
        with mock.patch.object(self.c, "_agent_request", return_value="提醒小明"):
            self.c.channel_send({"ref": "r1", "reply_to": "m1", "text": "@小明 请确认"})
        self.assertEqual(self.backend.sent[0][3], [{"id": "7001", "name": "小明"}])

    def test_larkx_members_lists_group_bots_and_humans_and_caches_names(self):
        self.sign_in()
        self.backend.members["g1"] = [
            {"id": "7001", "name": "小明", "real_name": "小明", "kind": "user"},
            {"id": "7002", "name": "Example Bot", "real_name": "Example Bot", "kind": "bot"},
        ]
        out = self.c.tools_call({"name": "larkx_members", "args": {"chat": "g1"}})
        self.assertIn("7001  小明〔成员〕", out["text"])
        self.assertIn("7002  Example Bot〔BOT〕", out["text"])
        self.assertEqual(self.c.store.name("7002"), "Example Bot")
        # Cached within ttl: second call does not hit backend again.
        self.c.tools_call({"name": "larkx_members", "args": {"chat": "g1"}})
        self.assertEqual(len(self.backend.chat_members_calls), 1)

    def test_an_agent_reply_mentions_silent_group_bots_and_skips_ambiguous_names(self):
        self.sign_in()
        self.backend.members["g1"] = [
            {"id": "7002", "name": "Bot Alpha", "real_name": "Bot Alpha", "kind": "bot"},
            {"id": "7003", "name": "Bot Nick", "real_name": "Bot Beta", "kind": "bot"},
            {"id": "7004", "name": "DupName", "real_name": "DupName", "kind": "user"},
            {"id": "7005", "name": "DupName", "real_name": "DupName", "kind": "user"},
        ]
        m = message("m1", "g1", 1, sender=ME, text="/agent 打招呼", kind="group")
        self.c.on_message(m)
        self.c.channel_send({"ref": "r1", "reply_to": "m1", "text": "@Bot Alpha @Bot Beta @DupName 你好"})
        got = {x["id"]: x["name"] for x in self.backend.sent[0][3]}
        self.assertEqual(got, {"7002": "Bot Alpha", "7003": "Bot Beta"})

    def test_an_agent_reply_resolves_bot_ids_from_historical_mentions(self):
        self.sign_in()
        prev = message("m0", "g1", 1, sender="7001", text="@HistoryBot 查一下", kind="group")
        prev["mentions"] = [{"id": "7099", "start": 0, "end": 11, "label": "@HistoryBot"}]
        self.c.on_message(prev)
        req = message("m1", "g1", 2, sender=ME, text="/agent 问一下机器人", kind="group")
        self.c.on_message(req)
        self.c.channel_send({"ref": "r1", "reply_to": "m1", "text": "@HistoryBot 你好"})
        self.assertEqual(self.backend.sent[0][3], [{"id": "7099", "name": "HistoryBot"}])

    def test_members_cache_refetches_for_larger_limit_and_reuses_complete_roster(self):
        self.sign_in()
        # 80-member group: _agent_context (limit=60) must not truncate later limit=200 callers.
        self.backend.members["g1"] = [
            {"id": str(8000 + i), "name": "成员%d" % i, "real_name": "成员%d" % i, "kind": "user"}
            for i in range(80)
        ]
        m = message("m1", "g1", 1, sender=ME, text="/agent 打招呼", kind="group")
        self.c.on_message(m)
        self.c._agent_context(m)
        self.assertEqual(self.backend.chat_members_calls, [("g1", 60)])

        self.c.channel_send({"ref": "r1", "reply_to": "m1", "text": "@成员70 你好"})
        self.assertEqual(self.backend.chat_members_calls, [("g1", 60), ("g1", 200)])
        self.assertEqual(self.backend.sent[0][3], [{"id": "8070", "name": "成员70"}])

        # Subsequent larkx_members(limit=200) and smaller limit=50 both hit the complete 200-limit cache.
        out = self.c.tools_call({"name": "larkx_members", "args": {"chat": "g1", "limit": 200}})
        self.assertEqual(len(out["text"].splitlines()), 80)
        self.assertEqual(len(self.backend.chat_members_calls), 2)
        small = self.c._chat_members_cached("g1", limit=50)
        self.assertEqual(len(small), 50)
        self.assertEqual(len(self.backend.chat_members_calls), 2)

        # Small group (<60): cached 60-limit fetch is already complete, so limit=200 hits without refetching.
        self.backend.members["g2"] = [
            {"id": str(9000 + i), "name": "小组员%d" % i, "real_name": "小组员%d" % i, "kind": "user"}
            for i in range(10)
        ]
        self.assertEqual(len(self.c._chat_members_cached("g2", limit=60)), 10)
        self.assertEqual(len(self.c._chat_members_cached("g2", limit=200)), 10)
        self.assertEqual([c for c in self.backend.chat_members_calls if c[0] == "g2"], [("g2", 60)])

    def test_context_mentions_require_boundary_and_prevent_prefix_collisions(self):
        self.sign_in()
        self.backend.members["g1"] = [
            {"id": "8007", "name": "成员7", "real_name": "成员7", "kind": "user"},
            {"id": "8001", "name": "张三", "real_name": "张三", "kind": "user"},
            {"id": "8010", "name": "Bot", "real_name": "Bot", "kind": "bot"},
            {"id": "8011", "name": "Bot Pro", "real_name": "Bot Pro", "kind": "bot"},
            {"id": "8012", "name": "Bot Pro", "real_name": "Bot Pro", "kind": "bot"},
        ]
        m = message("m1", "g1", 1, sender=ME, text="/agent 通知", kind="group")
        self.c.on_message(m)

        # Unknown longer @names must NOT fall back to shorter prefix candidates.
        self.c.channel_send({"ref": "r1", "reply_to": "m1", "text": "@成员70 @张三丰 你好"})
        self.assertEqual(len(self.backend.sent[0]), 3)  # no mentions attached

        # Ambiguous longer candidate (@Bot Pro) must NOT be hijacked by shorter @Bot.
        self.c.channel_send({"ref": "r2", "reply_to": "m1", "text": "@Bot Pro 你好"})
        self.assertEqual(len(self.backend.sent[1]), 3)

        # Boundary-terminated @name alongside a longer unknown @name resolves only the real target,
        # and mention_parts leaves the longer @word untouched as plain text.
        self.c.channel_send({"ref": "r3", "reply_to": "m1", "text": "@成员70 和 @成员7，@张三：请看"})
        got = {x["id"]: x["name"] for x in self.backend.sent[2][3]}
        self.assertEqual(got, {"8007": "成员7", "8001": "张三"})
        from larkx_persona.real import mention_parts
        parts = mention_parts("@成员70 和 @成员7，@张三：请看", self.backend.sent[2][3])
        self.assertEqual(parts[0], ("text", "@成员70 和 "))
        self.assertEqual(parts[1], ("at", {"id": "8007", "name": "成员7"}))
        self.assertEqual(parts[3], ("at", {"id": "8001", "name": "张三"}))

    def test_group_nicknames_do_not_overwrite_global_canonical_names(self):
        self.sign_in()
        self.c.store.set_name("7001", "张三")
        self.backend.members["g1"] = [
            {"id": "7001", "name": "张总", "real_name": "张三", "kind": "user"},
            {"id": "7002", "name": "仅群昵称", "real_name": "", "kind": "user"},
            {"id": "7003", "name": "群名机器人", "real_name": "RealBot", "kind": "bot"},
        ]
        self.c._chat_members_cached("g1", limit=100)
        # Canonical global name stays intact; nickname-only user does not pollute global store;
        # missing canonical real_name can still be backfilled with real_name (never nickname).
        self.assertEqual(self.c.store.name("7001"), "张三")
        self.assertEqual(self.c.store.name("7002"), "")
        self.assertEqual(self.c.store.name("7003"), "RealBot")

        # Inside g1, both group nickname and real name still resolve to real mentions.
        m = message("m1", "g1", 1, sender=ME, text="/agent 提醒", kind="group")
        self.c.on_message(m)
        self.c.channel_send({"ref": "r1", "reply_to": "m1", "text": "@张总 和 @仅群昵称 请看"})
        got = {x["id"]: x["name"] for x in self.backend.sent[0][3]}
        self.assertEqual(got, {"7001": "张总", "7002": "仅群昵称"})

    def test_empty_members_are_not_cached_and_logout_drops_inflight_roster(self):
        self.sign_in()
        # Transient empty response must not be cached.
        self.backend.members["g_empty"] = []
        self.assertEqual(self.c._chat_members_cached("g_empty", limit=100), [])
        self.backend.members["g_empty"] = [{"id": "7010", "name": "恢复后成员", "real_name": "恢复后成员", "kind": "user"}]
        got = self.c._chat_members_cached("g_empty", limit=100)
        self.assertEqual([x["id"] for x in got], ["7010"])

        # An in-flight chat_members fetch must not repopulate _members_cache after logout.
        orig = self.backend.chat_members

        def slow_members(chat, limit=100):
            self.c.logout({})
            return [{"id": "7099", "name": "旧账号成员", "real_name": "旧账号成员", "kind": "user"}]

        self.backend.chat_members = slow_members
        try:
            self.assertEqual(self.c._chat_members_cached("g_race", limit=100), [])
        finally:
            self.backend.chat_members = orig
        self.assertNotIn("g_race", self.c._members_cache)
        self.assertEqual(self.c.store.name("7099"), "")

    def test_a_send_that_may_have_gone_out_is_never_repeated(self):
        self.sign_in()
        self.backend.send_result = None
        args = {"chat": "c1", "text": "三点见"}
        for _ in range(2):
            with self.assertRaises(RpcError) as e:
                self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r1"})
            self.assertIn("不要重发", e.exception.message)
        self.assertEqual(len(self.backend.sent), 1)

    def test_a_send_that_raises_says_so_and_is_not_repeated(self):
        self.sign_in()
        self.backend.send_error = OSError("no route")
        with self.assertRaises(RpcError) as e:
            self.c.inbox_reply({"thread": "c1", "text": "好", "client_id": "k1"})
        self.assertIn("不要重发", e.exception.message)
        self.backend.send_error = None
        with self.assertRaises(RpcError):
            self.c.inbox_reply({"thread": "c1", "text": "好", "client_id": "k1"})
        self.assertEqual(self.backend.sent, [])

    def test_explicit_send_rejection_reports_reason_and_releases_dedup_key(self):
        self.sign_in()
        self.backend.send_error = SendRejectedError(code=230001, message="topic flag required")
        args = {"chat": "c1", "text": "新话题"}
        with self.assertRaises(RpcError) as e:
            self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r_rej"})
        self.assertIn("飞书拒收", e.exception.message)
        self.assertIn("code=230001", e.exception.message)
        self.assertIn("topic flag required", e.exception.message)
        self.assertIn("没有发出", e.exception.message)
        self.assertNotIn("不要重发", e.exception.message)
        self.assertFalse(self.c.store.claimed("action:r_rej"))

        # Once the rejection cause is fixed, the same request_id is not stuck and can succeed.
        self.backend.send_error = None
        self.assertEqual(
            self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r_rej"}),
            {"text": "已发出（m_new）。", "message_ref": "m_new"},
        )
        self.assertEqual(self.backend.sent, [("c1", "新话题", None)])

        # Same for inbox_reply: explicit rejection releases client_id so a retry succeeds.
        self.backend.send_error = SendRejectedError(code=4002, message="muted in group")
        with self.assertRaises(RpcError) as e:
            self.c.inbox_reply({"thread": "c1", "text": "回复", "client_id": "k_rej"})
        self.assertIn("飞书拒收", e.exception.message)
        self.assertIn("code=4002", e.exception.message)
        self.assertNotIn("不要重发", e.exception.message)
        self.assertFalse(self.c.store.claimed("reply:k_rej"))
        self.backend.send_error = None
        self.assertEqual(self.c.inbox_reply({"thread": "c1", "text": "回复", "client_id": "k_rej"}), {})
        self.assertEqual(len(self.backend.sent), 2)

    def test_a_reply_goes_out_once_per_client_id(self):
        self.sign_in()
        for _ in range(2):
            self.assertEqual(self.c.inbox_reply({"thread": "c1", "text": "好", "client_id": "k1"}), {})
        self.assertEqual(self.backend.sent, [("c1", "好", None)])

    def test_inbox_reply_forwards_explicit_mentions_and_refuses_invalid(self):
        self.sign_in()
        mentions = [{"id": "7001", "name": "Alice"}, {"id": "7002", "name": "Bob"}]
        self.assertEqual(self.c.inbox_reply({"thread": "c1", "text": "@Alice done, @Bob sync", "mentions": mentions, "client_id": "k_m1"}), {})
        self.assertEqual(self.backend.sent, [("c1", "@Alice done, @Bob sync", None, mentions)])
        for bad in ([{"id": "ou_wrong", "name": "Alice"}], [{"id": "7001", "name": "Charlie"}]):
            with self.assertRaises(RpcError) as e:
                self.c.inbox_reply({"thread": "c1", "text": "@Alice done", "mentions": bad, "client_id": "k_bad"})
            self.assertEqual(e.exception.code, "invalid_params")
        for masked in ("See `@Alice`", "```\n@Alice\n```", "[ping @Alice](https://example.com/a)"):
            with self.assertRaises(RpcError) as e:
                self.c.inbox_reply({"thread": "c1", "text": masked, "mentions": [{"id": "7001", "name": "Alice"}], "client_id": "k_masked"})
            self.assertEqual(e.exception.code, "invalid_params")
        self.assertEqual(len(self.backend.sent), 1)

    def test_a_reply_to_a_topic_stays_in_it(self):
        self.sign_in()
        self.c.on_message(message("m2", "g1", 2, kind="group", root="m1", in_topic=True))
        self.c.actions_do({"name": "larkx_send", "args": {"chat": "g1", "text": "好", "reply_to": "m2"}, "request_id": "r1"})
        self.assertEqual(self.backend.sent, [("g1", "好", "m1")])

    def test_inbox_reply_stays_in_the_topic_started_by_a_main_stream_quote(self):
        self.sign_in()
        base = time.time() - 60
        self.c.on_message(message("m_old", "g1", 1, kind="group", text="Earlier message", at=base))
        self.c.on_message(message("m_root", "g1", 2, kind="group", text="Main-stream quote", at=base + 1,
                                  root="m_old", parent="m_old", in_topic=False))
        self.c.on_message(message("m_child", "g1", -3, kind="group", text="Topic reply", at=base + 2,
                                  root="m_root", parent="m_root", in_topic=True))
        thing = self.thing("g1:m_root")
        self.assertEqual(thing["last"], "m_child")
        self.c.inbox_reply({"thread": thing["thread"], "last": thing["last"], "text": "Inbox reply", "client_id": "r1"})
        self.c.actions_do({"name": "larkx_send", "request_id": "r2",
                           "args": {"chat": "g1", "text": "Action reply", "reply_to": "m_root"}})
        self.assertEqual(self.backend.sent, [("g1", "Inbox reply", "m_root"), ("g1", "Action reply", "m_root")])

    def test_larkx_send_resolves_reply_to_using_topic_membership(self):
        self.sign_in()
        self.backend.is_thread_chat = lambda chat: chat == "g_topic"
        for target, expected_root in (
            (message("m_quote", "g1", 2, kind="group", root="m_old", in_topic=False), "m_quote"),
            (message("dm_quote", "c1", 2, root="dm_old", in_topic=None), "dm_quote"),
            (message("m_plain", "g1", 3, kind="group"), "m_plain"),
            (message("dm_legacy", "c1", -3, root="dm_root"), "dm_root"),
            (message("tg_reply", "g_topic", 2, kind="group", root="tg_root"), "tg_root"),
            (message("m_zero", "g1", 4, kind="group", root="0", in_topic=True), "m_zero"),
        ):
            with self.subTest(target=target["id"]):
                self.c.on_message(target)
                args = {"chat": target["chat"], "text": "Noted", "reply_to": target["id"]}
                self.c.actions_do({"name": "larkx_send", "args": args, "request_id": target["id"]})
                self.assertEqual(self.backend.sent[-1], (target["chat"], "Noted", expected_root))

    def test_larkx_messages_includes_ids_and_topic_linkage_while_inbox_context_stays_clean(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c.on_message(message("m1", "g1", 1, kind="group", text="周五开会吗"))
        self.c.on_message(message("m2", "g1", 2, kind="group", text="三点可以", root="m1", parent="m1"))
        self.c.on_message(message("m3", "g1", 3, kind="group", text="我也行", root="m1", parent="m2"))
        self.c.on_message(message("m4", "g1", 4, kind="group", text="附议", root="", parent="m1"))
        self.c.on_message(message("m5", "g1", 5, kind="group", text="收到", root="0", parent="0"))

        lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "g1"}})["text"].splitlines()
        self.assertEqual(len(lines), 5)
        self.assertTrue(lines[0].startswith("[id=m1] 小明（"))
        self.assertNotIn("root=", lines[0])
        self.assertNotIn("parent=", lines[0])
        self.assertTrue(lines[1].startswith("[id=m2 root=m1] 小明（"))
        self.assertNotIn("parent=", lines[1])
        self.assertTrue(lines[2].startswith("[id=m3 root=m1 parent=m2] 小明（"))
        self.assertTrue(lines[3].startswith("[id=m4 parent=m1] 小明（"))
        self.assertNotIn("root=", lines[3])
        self.assertTrue(lines[4].startswith("[id=m5] 小明（"))
        self.assertNotIn("root=", lines[4])
        self.assertNotIn("parent=", lines[4])

        # Inbox context keeps _line(m) clean without raw message or topic ids.
        context = self.thing("g1:m1")["context"]
        self.assertIn("周五开会吗", context)
        self.assertIn("我也行", context)
        self.assertNotIn("[id=", context)
        self.assertNotIn("root=", context)
        self.assertNotIn("parent=", context)

    def test_larkx_messages_id_flows_into_larkx_send_reply_to(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c.on_message(message("m1", "g1", 1, kind="group", text="周五开会吗"))
        self.c.on_message(message("m2", "g1", -3, kind="group", text="三点可以", root="m1", parent="m1", in_topic=True))

        text = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "g1"}})["text"]
        match = re.search(r"^\[id=([^\s\]]+)[^\]]*\] [^\n]*三点可以$", text, re.MULTILINE)
        self.assertIsNotNone(match)
        target_id = match.group(1)
        self.assertEqual(target_id, "m2")

        card = self.c.actions_describe({"name": "larkx_send", "args": {"chat": "g1", "text": "收到", "reply_to": target_id}})
        self.assertIn("回复：小明 的消息「三点可以」（发在这条消息的话题里）", card["summary"])
        self.assertTrue(card["summary"].endswith("内容（全文）：\n收到"))

        self.c.actions_do({"name": "larkx_send", "args": {"chat": "g1", "text": "收到", "reply_to": target_id}, "request_id": "r_topic"})
        self.assertEqual(self.backend.sent, [("g1", "收到", "m1")])

    def test_tool_schemas_document_larkx_messages_ids_for_reply_to(self):
        tools = {t["name"]: t for t in self.c.tools_list({})["tools"]}
        self.assertIn("id", tools["larkx_messages"]["description"])
        self.assertIn("reply_to", tools["larkx_messages"]["description"])
        self.assertIn("my_reactions", tools["larkx_messages"]["description"])
        self.assertIn("larkx_message_emotions", tools["larkx_messages"]["description"])
        self.assertIn("my_reactions", tools["larkx_context"]["description"])
        self.assertIn("No participant identities", tools["larkx_message_emotions"]["description"])
        actions = {a["name"]: a for a in self.c.actions_list({})["tools"]}
        self.assertIn("larkx_messages", actions["larkx_send"]["input_schema"]["properties"]["reply_to"]["description"])
        instructions_path = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "assistant", "instructions.md")
        with open(instructions_path, encoding="utf-8") as fh:
            instructions = fh.read()
        self.assertIn("my_reactions", instructions)
        self.assertIn("larkx_message_emotions", instructions)

    def test_larkx_messages_shows_owner_reactions_and_reuses_fresh_cache(self):
        self.sign_in()
        self.backend.chats["c1"] = {"name": "小明", "last_position": 0}
        now = time.time()
        self.c.on_message(message("m1", "c1", 1, text="收到请回复", at=now - 30))
        self.c.on_message(message("m2", "c1", 2, text="补充说明", root="m1", parent="m1", at=now - 20))
        self.c.on_message(message("m3", "c1", 3, text="好的", at=now - 10))
        self.c.on_message(message("m4", "c1", 4, msg_type="SYSTEM", text="加入了会话", at=now - 5))
        self.backend.owner_reacted["m1"] = ["OK"]
        self.backend.owner_reacted["m2"] = ["OK", "THUMBSUP", "OK"]

        with mock.patch("larkx_persona.connector.time.time", return_value=now):
            lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
        self.assertEqual(len(lines), 4)
        self.assertTrue(lines[0].startswith("[id=m1 my_reactions=OK] 小明（"))
        self.assertTrue(lines[1].startswith("[id=m2 root=m1 my_reactions=OK,THUMBSUP] 小明（"))
        self.assertTrue(lines[2].startswith("[id=m3] 小明（"))
        self.assertNotIn("my_reactions=", lines[2])
        self.assertTrue(lines[3].startswith("[id=m4] 系统（"))
        self.assertNotIn("my_reactions=", lines[3])
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.assertEqual(set(self.backend.reaction_lookups[0]), {"m1", "m2", "m3"})

        # A second read within the freshness TTL hits the SQLite cache with no extra network lookup.
        with mock.patch("larkx_persona.connector.time.time", return_value=now + 30):
            cached_lines = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
        self.assertEqual(cached_lines, lines)
        self.assertEqual(len(self.backend.reaction_lookups), 1)

        # Once stale, online refresh picks up added and removed reactions.
        self.backend.owner_reacted["m1"] = []
        self.backend.owner_reacted["m3"] = ["DONE"]
        with mock.patch("larkx_persona.connector.time.time", return_value=now + 1000):
            refreshed = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
        self.assertEqual(len(self.backend.reaction_lookups), 2)
        self.assertTrue(refreshed[0].startswith("[id=m1] 小明（"))
        self.assertNotIn("my_reactions=", refreshed[0])
        self.assertTrue(refreshed[2].startswith("[id=m3 my_reactions=DONE] 小明（"))

    def test_larkx_messages_degrades_gracefully_offline_and_on_reaction_lookup_errors(self):
        now = time.time()
        self.c.on_message(message("m1", "c1", 1, text="先确认一下", at=now - 60))
        self.c.on_message(message("m2", "c1", 2, text="还有一条", at=now - 30))
        self.c.store.set_owner_reactions("m1", ["OK"], now - 300)

        # Signed out: reads local SQLite cache without calling the backend.
        with mock.patch("larkx_persona.connector.time.time", return_value=now):
            offline = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
        self.assertEqual(self.backend.reaction_lookups, [])
        self.assertTrue(offline[0].startswith("[id=m1 my_reactions=OK] "))
        self.assertTrue(offline[1].startswith("[id=m2] "))
        self.assertNotIn("my_reactions=", offline[1])

        # Signed in with upstream failure: degrades to cached reactions and honors shared backoff.
        self.sign_in()
        self.backend.reaction_error = HTTPReactionError(status_code=503)
        with mock.patch("larkx_persona.connector.time.time", return_value=now):
            degraded = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.assertTrue(degraded[0].startswith("[id=m1 my_reactions=OK] "))
        self.assertTrue(degraded[1].startswith("[id=m2] "))

        # Immediate retry stays inside backoff window with no second network call.
        with mock.patch("larkx_persona.connector.time.time", return_value=now + 10):
            during_backoff = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.assertTrue(during_backoff[0].startswith("[id=m1 my_reactions=OK] "))

        # Once backoff elapses and upstream recovers, the new reaction appears.
        self.backend.reaction_error = None
        self.backend.owner_reacted["m1"] = ["OK"]
        self.backend.owner_reacted["m2"] = ["THUMBSUP"]
        with mock.patch("larkx_persona.connector.time.time", return_value=now + 30):
            recovered = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1"}})["text"].splitlines()
        self.assertEqual(len(self.backend.reaction_lookups), 2)
        self.assertTrue(recovered[1].startswith("[id=m2 my_reactions=THUMBSUP] "))

    def test_larkx_messages_caps_reaction_refresh_and_hides_other_participants(self):
        self.sign_in()
        now = time.time()
        for i in range(1, 26):
            self.c.on_message(message("m%02d" % i, "c1", i, text="msg %d" % i, at=now - 100 + i))
        self.backend.owner_reacted["m25"] = ["OK", "bad key]", "u_other:THUMBSUP"]

        with mock.patch("larkx_persona.connector.time.time", return_value=now):
            text = self.c.tools_call({"name": "larkx_messages", "args": {"chat": "c1", "limit": 50}})["text"]
        self.assertEqual(len(self.backend.reaction_lookups), 1)
        self.assertEqual(len(self.backend.reaction_lookups[0]), 20)
        # Prioritizes the newest 20 messages within the per-call cap.
        self.assertIn("m25", self.backend.reaction_lookups[0])
        self.assertNotIn("m01", self.backend.reaction_lookups[0])
        # Only valid owner reaction keys appear; unsafe tokens and participant IDs never leak.
        last_line = text.splitlines()[-1]
        self.assertTrue(last_line.startswith("[id=m25 my_reactions=OK] "))
        self.assertNotIn("bad key", last_line)
        self.assertNotIn("u_other", last_line)
        self.assertNotIn("u_a", last_line)
        self.assertNotIn(ME, last_line)

    def test_larkx_context_shows_owner_reactions_consistently(self):
        self.sign_in()
        now = time.time()
        self.c.on_message(message("m1", "c1", 1, text="前文", at=now - 30))
        self.c.on_message(message("m2", "c1", 2, text="请确认方案", at=now - 20))
        self.c.on_message(message("m3", "c1", 3, text="后续", at=now - 10))
        self.c.on_message(message("t1", "c1", 0, text="话题回复", root="m2", parent="m2", in_topic=True, at=now - 5))
        self.backend.owner_reacted["m2"] = ["OK"]
        self.backend.owner_reacted["t1"] = ["DONE"]

        with mock.patch("larkx_persona.connector.time.time", return_value=now):
            ctx = self.c.tools_call({"name": "larkx_context", "args": {"chat": "c1", "message_id": "m2", "before": 1, "after": 1}})["text"].splitlines()
        self.assertEqual(len(ctx), 3)
        self.assertTrue(ctx[0].startswith("    [id=m1] "))
        self.assertNotIn("my_reactions=", ctx[0])
        self.assertTrue(ctx[1].startswith(">>> [id=m2 my_reactions=OK] "))
        self.assertTrue(ctx[2].startswith("    [id=m3] "))

        with mock.patch("larkx_persona.connector.time.time", return_value=now):
            topic_ctx = self.c.tools_call({"name": "larkx_context", "args": {"chat": "c1", "message_id": "t1"}})["text"].splitlines()
        self.assertTrue(any(line.startswith(">>> [id=t1 root=m2 my_reactions=DONE] ") for line in topic_ctx))
        self.assertTrue(any(line.startswith("    [id=m2 my_reactions=OK] ") for line in topic_ctx))

    def test_a_dm_to_a_person_opens_their_chat(self):
        self.sign_in()
        self.c.actions_do({"name": "larkx_send_dm", "args": {"user": "u_b", "text": "好"}, "request_id": "r1"})
        self.assertEqual(self.backend.sent, [("c_u_b", "好", None)])

    def test_nothing_is_sent_signed_out(self):
        self.c._ready.set()
        with self.assertRaises(RpcError):
            self.c.actions_do({"name": "larkx_send", "args": {"chat": "c1", "text": "好"}, "request_id": "r1"})
        self.assertEqual(self.backend.sent, [])

    def test_the_card_says_who_sees_it_and_the_whole_text(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        out = self.c.actions_describe({"name": "larkx_send", "args": {"chat": "g1", "text": "周五 见"}})
        self.assertEqual(out["action"]["visible"], "群『项目群』里的所有人")
        self.assertIn("以你本人的身份", out["summary"])
        self.assertIn("周五 见", out["summary"])

    def test_an_action_without_a_request_id_is_refused(self):
        self.sign_in()
        args = {"chat": "c1", "text": "三点见"}
        for p in ({}, {"request_id": ""}, {"request_id": "  "}, {"request_id": None}):
            with self.assertRaises(RpcError) as e:
                self.c.actions_do(dict(p, name="larkx_send", args=args))
            self.assertIn("request_id", e.exception.message)
            with self.assertRaises(RpcError):
                self.c.actions_do(dict(p, name="larkx_send_dm", args={"user": "u_b", "text": "好"}))
        self.assertEqual(self.backend.sent, [])
        # Two requests are two sends, each once.
        self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r1"})
        self.c.actions_do({"name": "larkx_send", "args": args, "request_id": "r2"})
        self.assertEqual(len(self.backend.sent), 2)

    def test_the_card_shows_the_message_a_reply_quotes(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 0}
        self.c.on_message(message("m1", "g1", 1, kind="group", text="周五开会吗"))
        out = self.c.actions_describe({"name": "larkx_send", "args": {"chat": "g1", "text": "开", "reply_to": "m1"}})
        self.assertIn("回复：小明 的消息「周五开会吗」（发在这条消息的话题里）", out["summary"])
        self.assertTrue(out["summary"].endswith("内容（全文）：\n开"))
        out = self.c.actions_describe({"name": "larkx_send", "args": {"chat": "g1", "text": "开", "reply_to": "m_gone"}})
        self.assertIn("这里没有它的内容", out["summary"])
        out = self.c.actions_describe({"name": "larkx_send", "args": {"chat": "g1", "text": "开"}})
        self.assertNotIn("回复：", out["summary"])

    def test_a_dm_seen_only_through_my_messages_names_no_recipient(self):
        self.sign_in()
        self.c.on_message(message("m1", "c9", 1, sender=ME, text="备忘"))
        self.assertEqual(self.c.store.chat("c9")["name"], "")
        out = self.c.actions_describe({"name": "larkx_send", "args": {"chat": "c9", "text": "好"}})
        self.assertIn("发给：%s〔私聊〕" % DM_UNKNOWN, out["summary"])
        self.assertEqual(out["action"]["visible"], "这个私聊里的对方（还不知道是谁）")
        self.assertIn(DM_UNKNOWN, self.c.tools_call({"name": "larkx_chats", "args": {}})["text"])
        # The other person's first message names it.
        self.c.on_message(message("m2", "c9", 2, text="收到"))
        out = self.c.actions_describe({"name": "larkx_send", "args": {"chat": "c9", "text": "好"}})
        self.assertIn("发给：小明〔私聊〕", out["summary"])
        self.assertEqual(out["action"]["visible"], "『小明』一个人")

    def test_a_placeholder_name_from_0_1_is_cleared(self):
        path = os.path.join(self.dir.name, "old.db")
        store = Store(path)
        self.addCleanup(store.close)
        store.touch_chat("c1", "dm", 1)
        store.name_chat("c1", "私聊")
        store.touch_chat("g1", "group", 1)
        store.name_chat("g1", "私聊")
        store = Store(path)
        self.assertEqual(store.chat("c1")["name"], "")
        self.assertEqual(store.chat("g1")["name"], "私聊")

    def test_old_messages_go_once_the_archive_has_them(self):
        self.sign_in()
        old = time.time() - (KEEP_DAYS + 1) * 86400
        self.c.on_message(message("m1", "c1", 1, at=old))
        self.c.on_message(message("m2", "c1", 2))
        first = self.c.archive_changes({"cursor": "", "limit": 20})
        self.c.on_message(message("m3", "c2", 1, at=old))
        self.c.archive_changes({"cursor": first["next"], "limit": 20})
        kept = [m["id"] for m in self.c.store.after(0, 10)]
        # m1 is old and archived; m2 is recent; m3 is old but the hub has not confirmed it yet.
        self.assertEqual(kept, ["m2", "m3"])

    def test_normalize_retention_days_bounds_and_invalid_values(self):
        self.assertEqual(normalize_retention_days(1), 1)
        self.assertEqual(normalize_retention_days(7), 7)
        self.assertEqual(normalize_retention_days(30), 30)
        self.assertEqual(normalize_retention_days(365), 365)
        for bad in (None, 0, -5, 366, True, False, "7", 7.5):
            self.assertEqual(normalize_retention_days(bad), KEEP_DAYS, repr(bad))

    def test_initialize_hands_message_retention_days_to_connector(self):
        def init_days(config):
            with tempfile.TemporaryDirectory() as data_dir, mock.patch.object(Connector, "start"):
                plugin = main_mod.Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: Backend())
                plugin.initialize({"protocol": main_mod.PROTOCOL, "extension": {"data_dir": data_dir}, "config": config})
                try:
                    return plugin.connector.retention_days
                finally:
                    plugin.connector.close()

        self.assertEqual(init_days({}), KEEP_DAYS)
        self.assertEqual(init_days({"message_retention_days": 7}), 7)
        self.assertEqual(init_days({"message_retention_days": 0}), KEEP_DAYS)
        self.assertEqual(init_days({"message_retention_days": True}), KEEP_DAYS)

    def test_old_messages_are_pruned_without_archive_and_wiped_from_disk(self):
        self.sign_in()
        self.c.retention_days = 7
        sentinel = "EXPIRED_LOCAL_PLAINTEXT_SENTINEL_94817"
        old = time.time() - 9 * 86400
        recent = time.time() - 2 * 86400
        self.c.on_message(message("m_old", "c1", 1, text=sentinel, at=old))
        self.c.on_message(message("m_new", "c1", 2, text="keep me", at=recent))
        db_path = os.path.join(self.dir.name, "x.db")
        with open(db_path, "rb") as f:
            self.assertIn(sentinel.encode(), f.read())

        self.c._prune()
        kept = [m["id"] for m in self.c.store.after(0, 10)]
        self.assertEqual(kept, ["m_new"])
        # PRAGMA secure_delete = ON + VACUUM removes deleted plaintext bytes from the SQLite file on disk.
        with open(db_path, "rb") as f:
            self.assertNotIn(sentinel.encode(), f.read())

    def test_archive_idle_falls_back_to_age_pruning(self):
        self.sign_in()
        self.c.retention_days = 7
        old = time.time() - 10 * 86400
        self.c.on_message(message("m1", "c1", 1, at=old))
        self.c.on_message(message("m2", "c1", 2))
        first = self.c.archive_changes({"cursor": "", "limit": 20})
        self.c.on_message(message("m3", "c2", 1, at=old))
        self.c.archive_changes({"cursor": first["next"], "limit": 20})
        # While archiving is active, unarchived m3 is kept even though it is older than 7 days.
        self.assertEqual([m["id"] for m in self.c.store.after(0, 10)], ["m2", "m3"])

        # Once archiving has been idle past ARCHIVE_IDLE_SECONDS, periodic pruning deletes m3 by age.
        self.c._last_archive_at = time.time() - ARCHIVE_IDLE_SECONDS - 1
        self.c._last_prune = time.time() - PRUNE_SECONDS - 1
        self.c._prune()
        self.assertEqual([m["id"] for m in self.c.store.after(0, 10)], ["m2"])

    def test_persisted_archive_cursor_protects_unarchived_rows_across_restart(self):
        self.sign_in()
        old = time.time() - 10 * 86400
        self.c.on_message(message("m1", "c1", 1, at=old))
        self.c.on_message(message("m2", "c1", 2))
        first = self.c.archive_changes({"cursor": "", "limit": 20})
        self.c.on_message(message("m3", "c2", 1, at=old))
        self.c.archive_changes({"cursor": first["next"], "limit": 20})
        # Simulate a restart with a shorter retention window while archiving is still active.
        restarted = Connector(self.backend, self.c.store, self.hub, retention_days=7)
        restarted._prune()
        self.assertEqual([m["id"] for m in restarted.store.after(0, 10)], ["m2", "m3"])

    def test_announce_prunes_after_startup_grace_and_stops_on_close(self):
        old = time.time() - 10 * 86400
        c = Connector(Backend(), self.c.store, self.hub, retention_days=7)
        c.on_message(message("m_old", "c1", 1, at=old))
        c.on_message(message("m_new", "c1", 2))
        c._dirty.clear()
        with mock.patch.object(connector_mod, "ARCHIVE_IDLE_SECONDS", 0.05), \
                mock.patch.object(connector_mod, "PRUNE_SECONDS", 0.05), \
                mock.patch.object(connector_mod, "CHANGED_SECONDS", 0.01):
            t = threading.Thread(target=c._announce, daemon=True)
            t.start()
            deadline = time.time() + 2.0
            while time.time() < deadline:
                if [m["id"] for m in c.store.after(0, 10)] == ["m_new"]:
                    break
                time.sleep(0.01)
            self.assertEqual([m["id"] for m in c.store.after(0, 10)], ["m_new"])
            with c._worker_lock:
                c._closed = True
                c._close_event.set()
                c._dirty.set()
            t.join(2.0)
            self.assertFalse(t.is_alive())

    def test_announce_respects_startup_grace_when_message_arrives_early(self):
        old = time.time() - 10 * 86400
        c = Connector(Backend(), self.c.store, self.hub, retention_days=7)
        c._started_at = time.time()
        c.on_message(message("m_old", "c1", 1, at=old))
        c._prune()
        # Still inside ARCHIVE_IDLE_SECONDS after startup with no archive cursor yet: do not prune early.
        self.assertEqual([m["id"] for m in c.store.after(0, 10)], ["m_old"])

    def test_a_page_of_a_pruned_chat_comes_from_the_server(self):
        self.sign_in()
        self.c.store.touch_chat("c1", "dm", time.time())
        self.backend.chats["c1"] = {"name": "", "last_position": 3}
        self.backend.older = {p: message("m%d" % p, "c1", p) for p in (1, 2, 3)}
        page = self.c.thread_page({"thread": "c1", "limit": 2})
        self.assertEqual([m["id"] for m in page["messages"]], ["m2", "m3"])
        self.assertEqual(page["before"], "2")

    def test_a_page_reads_older_messages_from_the_server(self):
        self.sign_in()
        self.c.on_message(message("m5", "c1", 5))
        self.backend.older = {p: message("m%d" % p, "c1", p) for p in range(1, 5)}
        page = self.c.thread_page({"thread": "c1", "limit": 3})
        self.assertEqual([m["id"] for m in page["messages"]], ["m3", "m4", "m5"])
        self.assertEqual(page["before"], "3")
        page = self.c.thread_page({"thread": "c1", "limit": 3, "before": "3"})
        self.assertEqual([m["id"] for m in page["messages"]], ["m1", "m2"])
        self.assertNotIn("before", page)

    def test_a_page_shows_a_picture_and_not_its_placeholder(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1, text="[图片]", msg_type="IMAGE", media=[{"kind": "image", "key": "k"}]))
        m = self.c.thread_page({"thread": "c1", "limit": 5})["messages"][0]
        self.assertNotIn("text", m)
        self.assertEqual(self.c.thread_media({"ref": m["media"][0]["ref"]})["data"], base64.b64encode(b"png").decode())

    def test_a_rich_post_keeps_markdown_text_and_inline_media(self):
        self.sign_in()
        rich = NormalizeTest()
        data = rich.tree(("paragraph",), {
            "paragraph": rich.node(3, children=("link", "space", "bold", "break", "image")),
            "link": rich.node(6, fields=((1, "https://example.com/docs"), (2, "文档"))),
            "space": rich.node(1, " "),
            "bold": rich.node(7, "重点"),
            "break": rich.node(1, "\n"),
            "image": rich.node(2, fields=((2, "img_synthetic"),)),
        })
        data["title"] = "周报"
        m = normalize({"msg_id": "m_rich", "chat_id": "c1", "chat_type": 1, "position": 1, "from_id": "u_a",
                       "msg_type": 2, "msg_type_name": "POST", "content": "[富文本] 周报\n正文",
                       "create_time": 1793000000, "content_data": data}, rich.key)
        self.c._on_live(m)
        out = self.c.thread_page({"thread": "c1", "limit": 5})["messages"][0]
        self.assertEqual(out["text"], "\\[富文本\\] 周报\n[文档](https://example.com/docs) **重点**\n\\[图片\\]")
        self.assertEqual(out["format"], "markdown")
        self.assertEqual(out["media"], [{"kind": "image", "ref": "m:m_rich:img_synthetic"}])
        self.assertEqual(m["text"], "[富文本] 周报\n文档 https://example.com/docs 重点\n[图片]")
        self.assertEqual(self.c.store.message("m_rich")["markdown"], out["text"])

    def test_a_leading_markdown_link_is_not_mistaken_for_a_media_placeholder(self):
        self.sign_in()
        m = message("m_link", "c1", 1, text="原始文本", media=[{"kind": "image", "key": "k"}])
        m["markdown"] = "[文档](https://example.com/docs)"
        self.c.on_message(m)
        out = self.c.thread_page({"thread": "c1", "limit": 5})["messages"][0]
        self.assertEqual((out["text"], out["format"]), (m["markdown"], "markdown"))

    def test_history_backfill_keeps_the_same_markdown_representation(self):
        self.sign_in()
        rich = NormalizeTest()
        data = rich.rich((7, rich.prop((1, "历史粗体"))))
        old = normalize({"msg_id": "m_old", "chat_id": "c1", "chat_type": 1, "position": 1, "from_id": "u_a",
                         "msg_type": 4, "msg_type_name": "TEXT", "content": "历史粗体", "create_time": 1793000000,
                         "content_data": data}, rich.key)
        self.c.store.touch_chat("c1", "dm", old["at"])
        self.backend.chats["c1"] = {"name": "", "last_position": 1}
        self.backend.older = {1: old}
        out = self.c.thread_page({"thread": "c1", "limit": 1})["messages"][0]
        self.assertEqual((out["text"], out["format"]), ("**历史粗体**", "markdown"))
        self.assertEqual(out["at"], "2026-10-26T07:33:20Z")

    def test_the_archive_walks_to_the_end_and_never_repeats(self):
        self.sign_in()
        for i in range(1, 4):
            self.c.on_message(message("a%d" % i, "c%d" % i, 1))
        first = self.c.archive_changes({"cursor": "", "limit": 2})
        self.assertEqual(len(first["batches"]), 2)
        self.assertTrue(first["more"])
        rest = self.c.archive_changes({"cursor": first["next"], "limit": 2})
        self.assertEqual([b["chat"]["id"] for b in rest["batches"]], ["c3"])
        self.assertFalse(rest["more"])
        self.assertEqual(self.c.archive_changes({"cursor": rest["next"], "limit": 2})["batches"], [])

    def test_catching_up_reads_what_came_in_while_down(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        self.backend.chats["c1"] = {"name": "小明", "last_position": 3}
        self.backend.older = {2: message("m2", "c1", 2), 3: message("m3", "c1", 3)}
        self.c.catch_up()
        self.assertEqual([m["id"] for m in self.c.store.messages("c1", 0, 10)], ["m1", "m2", "m3"])

    def feed(self, **chats):
        """What Feishu's feed says of each chat, and its newest message with it, as the real one answers."""
        items = [dict({"kind": "dm", "mute": "normal", "unread": 0, "last_at": time.time()}, id=cid, **chat)
                 for cid, chat in chats.items()]
        newest = [self.said[i["id"]][-1] for i in items if self.said.get(i["id"])]
        self.backend.feed_cards = lambda **_: {"chats": items, "messages": newest}
        self.backend.history = lambda chat, positions: [m for m in self.said[chat] if m["position"] in positions]

    def test_the_newest_message_of_the_feed_does_not_hide_the_ones_before_it(self):
        self.sign_in()
        self.said = {"d1": [message("d1-%d" % i, "d1", i) for i in range(1, 5)],
                     "g1": [message("g1-%d" % i, "g1", i, kind="group", at_me=i == 2) for i in range(1, 5)],
                     "new": [message("new-%d" % i, "new", i) for i in range(1, 4)],
                     "read": [message("read-%d" % i, "read", i) for i in range(1, 4)]}
        self.c.on_message(self.said["d1"][0])
        self.c.on_message(self.said["g1"][0])
        self.feed(d1={"last_position": 4, "unread": 3}, new={"last_position": 3, "unread": 3},
                  g1={"last_position": 4, "unread": 3, "kind": "group", "mute": "muted"},
                  read={"last_position": 3, "read_position": 3})
        self.c.catch_up()
        kept = {chat: [m["position"] for m in self.c.store.messages(chat, 0, 10)] for chat in self.said}
        # Chats heard from before (muted or not) and unread direct chats are complete. One already read is not fetched.
        self.assertEqual(kept, {"d1": [1, 2, 3, 4], "g1": [1, 2, 3, 4], "new": [1, 2, 3], "read": [3]})
        things = {t["thread"]: t["kind"] for t in self.c.inbox_collect({})["things"] if not t.get("done")}
        self.assertEqual(things, {"d1": "dm", "new": "dm", "g1": "mention"})

    def test_a_gap_that_could_not_be_fetched_is_closed_on_the_next_connection(self):
        self.sign_in()
        self.said = {"d1": [message("d1-%d" % i, "d1", i) for i in range(1, 4)]}
        self.c.on_message(self.said["d1"][0])
        self.feed(d1={"last_position": 3, "unread": 2})
        with mock.patch.object(self.backend, "history", side_effect=RuntimeError("offline")):
            self.c.catch_up()
        self.assertEqual([m["position"] for m in self.c.store.messages("d1", 0, 10)], [1])
        self.c.catch_up()
        self.assertEqual([m["position"] for m in self.c.store.messages("d1", 0, 10)], [1, 2, 3])

    def test_catching_up_is_not_limited_to_the_chats_that_moved_last(self):
        self.sign_in()
        ids = ["d%d" % i for i in range(connector_mod.CATCH_UP_CHATS + 10)]
        self.said = {cid: [message("%s-%d" % (cid, i), cid, i) for i in (1, 2, 3)] for cid in ids}
        for cid in ids:
            self.c.on_message(self.said[cid][0])
        self.feed(**{cid: {"last_position": 3, "unread": 2} for cid in ids})
        self.c.catch_up()
        behind = [cid for cid in ids if [m["position"] for m in self.c.store.messages(cid, 0, 10)] != [1, 2, 3]]
        self.assertEqual(behind, [])

    def test_the_mute_refresh_fetches_a_group_message_the_connection_never_pushed(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 1, "mute": "normal"}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        # Two more arrive while the connection stays up, and no push comes for them.
        self.backend.chats["g1"]["last_position"] = 3
        self.backend.older = {2: message("m2", "g1", 2, kind="group"), 3: message("m3", "g1", 3, kind="group")}
        self.c.store.mute_chat("g1", "normal", time.time() - 3700)
        self.c.inbox_collect({})
        self.assertEqual([m["id"] for m in self.c.store.messages("g1", 0, 10)], ["m1", "m2", "m3"])

    def test_the_batch_mute_refresh_fetches_unpushed_messages_too(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 1, "mute": "normal"}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.backend.chats["g1"]["last_position"] = 2
        self.backend.older = {2: message("m2", "g1", 2, kind="group")}
        self.backend.chat_infos = lambda ids: {cid: dict(self.backend.chats[cid]) for cid in ids}
        self.c.store.mute_chat("g1", "normal", time.time() - 3700)
        self.c.inbox_collect({})
        self.assertEqual([m["id"] for m in self.c.store.messages("g1", 0, 10)], ["m1", "m2"])

    def test_a_failed_fetch_of_unpushed_messages_keeps_the_mute_state(self):
        self.sign_in()
        self.backend.chats["g1"] = {"name": "项目群", "last_position": 2, "mute": "muted"}
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.c.store.mute_chat("g1", "normal", time.time() - 3700)
        with mock.patch.object(self.backend, "history", side_effect=RuntimeError("offline")):
            self.c.inbox_collect({})
        self.assertEqual(self.c.store.chat("g1")["mute"], "muted")
        self.assertEqual([m["id"] for m in self.c.store.messages("g1", 0, 10)], ["m1"])

    def test_reconnects_do_not_overlap_catch_up_and_close_waits_for_history(self):
        self.sign_in()
        self.c.on_message(message("m1", "c1", 1))
        self.backend.chats["c1"] = {"name": "小明", "last_position": 3}
        release = threading.Event()
        entered = threading.Event()

        def history(chat, positions):
            entered.set()
            self.assertTrue(release.wait(5))
            return [self.backend.older[p] for p in positions if p in self.backend.older]

        self.backend.older = {2: message("m2", "c1", 2), 3: message("m3", "c1", 3)}
        self.backend.history = history
        first = threading.Thread(target=self.c.catch_up)
        first.start()
        self.assertTrue(entered.wait(5))
        self.c._on_link("up")
        closing = threading.Thread(target=self.c.close)
        closing.start()
        self.assertTrue(closing.is_alive())
        release.set()
        first.join(5)
        self.assertFalse(first.is_alive())
        closing.join(5)
        self.assertFalse(closing.is_alive())
        with self.assertRaises(sqlite3.ProgrammingError):
            self.c.store.messages("c1", 0, 10)

    def test_sign_in_keeps_the_credentials_in_the_hub(self):
        self.sign_in()
        self.assertEqual(json.loads(base64.b64decode(self.hub.saved)), {"cookies": {"session": "s"}})
        self.assertEqual(self.c.status({})["state"], "ok")
        self.assertFalse(any(f.endswith(".json") for f in os.listdir(self.dir.name)))

    def test_status_is_starting_while_preparing_runtime(self):
        st = self.c.status({})
        self.assertEqual(st, {"state": "starting", "error": "正在准备运行环境，第一次要一两分钟。"})
        self.assertEqual(
            self.c.tools_call({"name": "larkx_status"}),
            {"text": "飞书: 正在准备运行环境，第一次要一两分钟。"},
        )

    def test_status_is_error_when_runtime_boot_fails(self):
        self.backend.prepare = lambda: (_ for _ in ()).throw(RuntimeError("pip failed"))
        self.c._boot()
        st = self.c.status({})
        self.assertEqual(st["state"], "error")
        self.assertIn("运行环境没装好", st["error"])
        self.assertTrue(st["guide"])

    def test_the_qr_is_the_same_until_it_expires(self):
        self.c._ready.set()
        self.assertEqual(self.c.login_step({"step": ""})["url"], "qr-new")
        self.assertEqual(self.c.login_step({"step": "scan"})["url"], "qr-same")
        self.backend.poll = "expired"
        self.assertEqual(self.c.login_step({"step": "scan"})["url"], "qr-new")

    def test_a_network_failure_during_sign_in_is_said_in_words(self):
        self.c._ready.set()
        self.backend.login_start = lambda: (_ for _ in ()).throw(OSError("no route"))
        with self.assertRaises(RpcError) as e:
            self.c.login_step({"step": ""})
        self.assertIn("连不上飞书", e.exception.message)

    def test_a_poll_that_did_not_get_through_keeps_the_qr(self):
        self.c._ready.set()
        self.backend.login_poll = lambda: (_ for _ in ()).throw(OSError("no route"))
        self.assertEqual(self.c.login_step({"step": "scan"})["url"], "qr-same")

    def test_a_scan_that_did_not_sign_in_asks_again(self):
        self.c._ready.set()
        self.backend.poll = "done"
        self.backend.finish_error = Expired()
        prompt = self.c.login_step({"step": "scan"})
        self.assertEqual(prompt["kind"], "qr")
        self.assertTrue(prompt["error"])
        self.assertIsNone(self.hub.saved)

    def test_logout_forgets_the_session(self):
        self.sign_in()
        self.c.logout({})
        self.assertTrue(self.hub.deleted)
        self.assertEqual(self.c.status({})["state"], "not_signed_in")

    def test_logout_during_restore_does_not_activate_the_old_session(self):
        self.hub.saved = base64.b64encode(b'{"cookies": {"session": "s"}}').decode()
        self.c._stop.set()

        def restore(saved):
            self.backend.restored.append(saved)
            self.c.logout({})
            return {"id": ME, "name": "Synthetic account"}

        self.backend.restore = restore
        with mock.patch.object(self.backend, "listen", wraps=self.backend.listen) as listen:
            self.c._boot()
            self.assertEqual(self.c.status({})["state"], "not_signed_in")
            self.assertIsNone(self.hub.saved)
            listen.assert_not_called()

    def test_logout_cancels_a_saved_session_retry(self):
        import larkx_persona.connector as module
        self.hub.saved = base64.b64encode(b'{"cookies": {"session": "s"}}').decode()
        self.backend.restore_error = ConnectionError("synthetic network failure")
        self.hub.log = lambda line: self.c.logout({})
        self.c._stop.set()
        with mock.patch.object(module, "RESTORE_RETRY_SECONDS", 0):
            self.c._boot()
        self.assertEqual(len(self.backend.restored), 1)
        self.assertEqual(self.c.status({})["state"], "not_signed_in")
        self.assertIsNone(self.hub.saved)

    def test_logout_waits_for_an_inflight_restore_without_reactivating_it(self):
        self.hub.saved = base64.b64encode(b'{"cookies": {"session": "s"}}').decode()
        entered, release = threading.Event(), threading.Event()
        errors = []

        def restore(saved):
            entered.set()
            if not release.wait(2):
                raise TimeoutError("synthetic restore timed out")
            return {"id": ME, "name": "Synthetic account"}

        def run(action):
            try:
                action()
            except Exception as error:
                errors.append(error)

        self.backend.restore = restore
        boot = threading.Thread(target=run, args=(self.c._boot,), daemon=True)
        logout = threading.Thread(target=run, args=(lambda: self.c.logout({}),), daemon=True)
        self.c._stop.set()
        self.addCleanup(release.set)
        with mock.patch.object(self.backend, "listen", wraps=self.backend.listen) as listen:
            boot.start()
            self.assertTrue(entered.wait(2))
            logout.start()
            self.assertTrue(self.c._restore_cancel.wait(2))
            release.set()
            boot.join(2)
            logout.join(2)
            self.assertFalse(boot.is_alive())
            self.assertFalse(logout.is_alive())
            self.assertEqual(errors, [])
            self.assertEqual(self.c.status({})["state"], "not_signed_in")
            self.assertIsNone(self.hub.saved)
            listen.assert_not_called()

    def test_a_new_scan_supersedes_the_saved_session_retry(self):
        import larkx_persona.connector as module
        self.hub.saved = base64.b64encode(b'{"cookies": {"session": "s"}}').decode()
        self.backend.restore_error = ConnectionError("synthetic network failure")
        self.backend.poll = "done"
        self.c._stop.set()

        def scan(line):
            self.c._ready.set()
            self.assertTrue(self.c.login_step({"step": "scan"})["done"])

        self.hub.log = scan
        with mock.patch.object(module, "RESTORE_RETRY_SECONDS", 0):
            self.c._boot()
        self.assertEqual(len(self.backend.restored), 1)
        self.assertEqual(self.c.status({})["state"], "ok")
        self.assertFalse(self.hub.deleted)

    def test_an_expired_session_asks_to_scan_again(self):
        self.sign_in()
        self.c._on_link("expired")
        status = self.c.status({})
        self.assertEqual(status["state"], "not_signed_in")
        self.assertIn("失效", status["error"])

    def test_a_network_failure_keeps_the_session(self):
        self.hub.saved = base64.b64encode(b'{"cookies": {"session": "s"}}').decode()
        self.backend.restore_error = ConnectionError("no route")
        import larkx_persona.connector as module
        wait, module.RESTORE_RETRY_SECONDS = module.RESTORE_RETRY_SECONDS, 0
        self.addCleanup(setattr, module, "RESTORE_RETRY_SECONDS", wait)
        self.addCleanup(lambda: None)
        self.c._boot()
        self.assertEqual(len(self.backend.restored), 2)
        self.assertEqual(self.c.status({})["state"], "ok")
        self.assertFalse(self.hub.deleted)

    def test_an_expired_saved_session_is_said_and_kept_out_of_the_way(self):
        self.hub.saved = base64.b64encode(b'{"cookies": {"session": "s"}}').decode()
        self.backend.restore_error = Expired()
        self.c._boot()
        self.assertIn("失效", self.c.status({})["error"])


class NormalizeTest(unittest.TestCase):
    def key(self, msg_type, data):
        return data.get("key", "")

    def test_card_uses_full_body_and_visible_links(self):
        raw = {"header": {"property": {"title": {"property": {"content": "Build"}}}},
               "body": {"elements": [{"tag": "div", "property": {"fields": [
                   {"text": {"tag": "markdown", "property": {"elements": [
                       {"tag": "plain_text", "property": {"content": "x" * 2200}},
                       {"tag": "link", "property": {"content": "Report", "url": {"url": "https://example.org/report"}}},
                       {"tag": "button", "property": {"text": "Hidden", "url": "javascript:bad"}}]}}}]}}]}}
        m = normalize({"msg_type_name": "CARD", "content": "[卡片] Preview",
                       "content_data": {"jsonCard": json.dumps(raw)}}, self.key)
        self.assertTrue(m["text"].startswith("[卡片] Build"))
        self.assertIn("[Report](https://example.org/report)", m["text"])
        self.assertNotIn("javascript:", m["text"])
        self.assertNotIn('"property"', m["text"])

    def test_a_text(self):
        m = normalize({"msg_id": "1", "chat_id": "2", "chat_type": 1, "position": "7", "from_id": "3", "msg_type": 4, "msg_type_name": "TEXT",
                       "content": "你好", "create_time": "1793000000", "root_id": "0", "parent_id": "0"}, self.key)
        self.assertEqual((m["id"], m["chat"], m["chat_kind"], m["position"], m["at"], m["root"], m["parent"]),
                         ("1", "2", "dm", 7, 1793000000.0, "", ""))

    def test_milliseconds_become_seconds(self):
        self.assertEqual(normalize({"create_time": 1793000000000}, self.key)["at"], 1793000000.0)

    @staticmethod
    def prop(*fields):
        """A rich text element's property: (field number, string) pairs, as protobuf writes them."""
        out = b""
        for number, value in fields:
            raw = value.encode()
            n = len(raw)
            varint = bytearray()
            while n >= 0x80:
                varint.append((n & 0x7F) | 0x80)
                n >>= 7
            varint.append(n)
            out += bytes([number << 3 | 2]) + bytes(varint) + raw
        return out

    def rich(self, *elements):
        """TextContent / PostContent as protobuf_to_dict gives it: (tag, property) elements in order."""
        ids = [str(i) for i in range(1, len(elements) + 1)]
        return {"richText": {"elementIds": ids, "elements": {"dictionary": {
            i: {"tag": tag, "property": prop} for i, (tag, prop) in zip(ids, elements)}}}}

    def node(self, tag, text=None, children=(), fields=None):
        """A synthetic tree node; fields can override TextProperty.content for links and images."""
        fields = ((1, text),) if fields is None and text is not None else (fields or ())
        return {"tag": tag, "property": self.prop(*fields), "childIds": list(children)}

    def tree(self, roots, nodes):
        return {"richText": {"elementIds": list(roots), "elements": {"dictionary": nodes}}}

    def test_styles_and_literal_markup_become_safe_markdown(self):
        data = self.rich((7, self.prop((1, "粗体"))), (1, self.prop((1, " "))),
                         (8, self.prop((1, "斜体"))), (1, self.prop((1, " "))),
                         (9, self.prop((1, "下划线"))), (1, self.prop((1, " *literal* [label] <script>"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "原始纯文本", "content_data": data}, self.key)
        self.assertEqual(m["text"], "原始纯文本")
        self.assertEqual(m["markdown"], "**粗体** *斜体* 下划线 \\*literal\\* \\[label\\] \\<script\\>")

    def test_nested_unordered_and_ordered_lists_keep_their_structure(self):
        nodes = {
            "ul": self.node(26, children=("first", "second")),
            "first": self.node(28, "第一项", ("nested",)),
            "nested": self.node(27, children=("nested-item",)),
            "nested-item": self.node(28, "嵌套项"),
            "second": self.node(28, "第二项"),
            "ol": self.node(27, children=("one", "two")),
            "one": self.node(28, "甲"),
            "two": self.node(28, "乙"),
        }
        data = self.tree(("ul", "ol"), nodes)
        m = normalize({"msg_type": 2, "msg_type_name": "POST", "content": "原始纯文本", "content_data": data}, self.key)
        self.assertEqual(m["text"], "原始纯文本")
        self.assertEqual(m["markdown"], "\\[富文本\\] \n- 第一项\n  1. 嵌套项\n- 第二项\n\n1. 甲\n2. 乙")

    def test_text_and_media_around_a_nested_list_keep_child_order(self):
        nodes = {
            "list": self.node(26, children=("item",)),
            "item": self.node(28, children=("before", "nested", "after", "image")),
            "before": self.node(1, "之前"),
            "nested": self.node(26, children=("nested-item",)),
            "nested-item": self.node(28, "子项"),
            "after": self.node(1, "之后"),
            "image": self.node(2, fields=((2, "img_synthetic"),)),
        }
        data = self.tree(("list",), nodes)
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "原始纯文本", "content_data": data}, self.key)
        self.assertEqual(m["markdown"], "- 之前\n  - 子项\n  之后\\[图片\\]")

    def test_a_non_integer_tag_falls_back_without_losing_the_message(self):
        data = self.rich((1, self.prop((1, "bad tag"))))
        data["richText"]["elements"]["dictionary"]["1"]["tag"] = []
        for name, number in (("TEXT", 4), ("POST", 2)):
            m = normalize({"msg_type": number, "msg_type_name": name, "content": "原始纯文本", "content_data": data}, self.key)
            self.assertEqual((m["text"], m["markdown"]), ("原始纯文本", ""))

    def test_inline_and_block_code_use_safe_delimiters(self):
        data = self.rich((30, self.prop((1, "a`b"))), (1, self.prop((1, "\n"))),
                         (31, self.prop((1, "print('<ok>')\n```"))), (1, self.prop((1, " "))),
                         (30, self.prop((1, "`tick`"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "原始纯文本", "content_data": data}, self.key)
        self.assertEqual(m["markdown"], "``a`b``\n\n````\nprint('<ok>')\n```\n````\n\n `` `tick` ``")

    def test_inline_code_newlines_cannot_open_an_html_block(self):
        data = self.rich((30, self.prop((1, "before\n\n<script>alert(1)</script>\nafter"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "原始纯文本", "content_data": data}, self.key)
        self.assertEqual(m["markdown"], "`before  <script>alert(1)</script> after`")

    def test_a_code_block_after_text_starts_its_fence_on_a_new_line(self):
        data = self.rich((1, self.prop((1, "before"))), (31, self.prop((1, "<script>alert(1)</script>"))),
                         (1, self.prop((1, "after"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "原始纯文本", "content_data": data}, self.key)
        self.assertEqual(m["markdown"], "before\n```\n<script>alert(1)</script>\n```\n\nafter")

    def test_links_keep_titles_and_reject_active_schemes(self):
        data = self.rich((6, self.prop((1, "https://example.com/docs"), (2, "文档 [v1]"))),
                         (1, self.prop((1, " "))), (17, self.prop((1, "https://example.com/plain"))),
                         (1, self.prop((1, " "))), (6, self.prop((1, "javascript:alert(1)"), (2, "危险链接"))),
                         (1, self.prop((1, " "))), (6, self.prop((1, "https://example.com/a(b)"), (2, "括号"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "原始纯文本", "content_data": data}, self.key)
        self.assertEqual(m["markdown"], "[文档 \\[v1\\]](https://example.com/docs) <https://example.com/plain> 危险链接 "
                                        "[括号](https://example.com/a%28b%29)")
        self.assertNotIn("](javascript:", m["markdown"])

    def test_rich_markdown_does_not_move_plain_mention_spans(self):
        data = self.rich((7, self.prop((1, "重要"))), (1, self.prop((1, " "))),
                         (5, self.prop((1, "7001"), (2, "@Example"))), (1, self.prop((1, " 总结"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "重要 @Example 总结", "content_data": data}, self.key)
        self.assertEqual(m["markdown"], "**重要** \\@Example 总结")
        self.assertEqual(m["text"], "重要 @Example 总结")
        self.assertEqual(m["mentions"], [{"id": "7001", "start": 3, "end": 11, "label": "@Example"}])
        self.assertEqual(mention_request(m["text"], m["mentions"], "7001"), "重要  总结")

    def test_a_pasted_doc_link_keeps_its_title_and_address(self):
        # 2026-11-12: LarkAgentX's text dropped the A element whole, so only the words before the link arrived.
        url = "https://example.feishu.cn/docx/AbC123"
        data = self.rich((1, self.prop((1, "请看一下 "))), (6, self.prop((1, url), (2, "示例文档"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "请看一下 ", "content_data": data}, self.key)
        self.assertEqual(m["text"], "请看一下 示例文档 " + url)

    def test_a_link_in_the_middle_keeps_its_place_and_stays_apart_from_the_next_words(self):
        url = "https://example.com/a"
        data = self.rich((1, self.prop((1, "看"))), (6, self.prop((1, url), (3, url))), (1, self.prop((1, "，周五前回复"))),
                         (5, self.prop((1, "ou_1"), (2, "@小王"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "看，周五前回复@小王", "content_data": data}, self.key)
        self.assertEqual(m["text"], "看 " + url + " ，周五前回复@小王")

    def test_a_post_with_a_link_keeps_larkagentxs_title_line(self):
        data = self.rich((3, self.prop((1, "正文"))), (6, self.prop((1, "https://example.com/b"), (2, "链接"))))
        data["title"] = "周报"
        m = normalize({"msg_type": 2, "msg_type_name": "POST", "content": "[富文本] 周报\n正文\n", "content_data": data}, self.key)
        self.assertEqual(m["text"], "[富文本] 周报\n正文\n链接 https://example.com/b")

    def test_emotion_without_link_retains_its_key(self):
        data = self.rich((1, self.prop((1, "你好"))), (10, self.prop((1, "smile"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "你好[表情]", "content_data": data}, self.key)
        self.assertEqual(m["text"], "你好[表情:smile]")

    def test_unreadable_emotion_keeps_the_original_text(self):
        data = self.rich((10, b"\x0a\xff\x01"))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "你好[表情]", "content_data": data}, self.key)
        self.assertEqual(m["text"], "你好[表情]")

    def test_post_keeps_emotion_order_and_title(self):
        data = self.rich((10, self.prop((1, "OK"))), (1, self.prop((1, "Hi"))), (10, self.prop((1, "SMILE"))))
        data["title"] = "Post"
        m = normalize({"msg_type": 2, "msg_type_name": "POST", "content_data": data}, self.key)
        self.assertEqual(m["text"], "[富文本] Post\n[表情:OK]Hi[表情:SMILE]")

    def test_a_malformed_link_property_does_not_break_the_message(self):
        data = self.rich((1, self.prop((1, "看 "))), (6, b"\x0a\xff\x01"))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "看 ", "content_data": data}, self.key)
        self.assertEqual(m["text"], "看 ")

    def test_a_link_that_renders_empty_keeps_larkagentxs_text(self):
        # LarkAgentX falls back to its text when the rich text renders as nothing; so does the rebuild.
        data = self.rich((6, self.prop((4, "x"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "原文", "content_data": data}, self.key)
        self.assertEqual(m["text"], "原文")

    def test_a_repeated_link_field_reads_as_protobuf_reads_it(self):
        # A non-repeated field written twice is its last value in protobuf.
        data = self.rich((6, self.prop((1, "https://example.com/old"), (1, "https://example.com/new"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "", "content_data": data}, self.key)
        self.assertEqual(m["text"], "https://example.com/new")

    def test_a_link_and_a_self_mention_share_one_text(self):
        # The spans follow the text with its link: a span counted in LarkAgentX's text, which has no link, would miss.
        url = "https://example.com/c"
        data = self.rich((1, self.prop((1, "看 "))), (6, self.prop((1, url), (3, url))), (5, self.prop((1, "7001"), (2, "@Example"))),
                         (1, self.prop((1, " 总结一下"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "看 @Example 总结一下", "content_data": data}, self.key)
        self.assertEqual(m["text"], "看 " + url + " @Example 总结一下")
        self.assertEqual(m["mentions"], [{"id": "7001", "start": len("看 " + url + " "), "end": len("看 " + url + " @Example"),
                                          "label": "@Example"}])
        self.assertEqual(mention_request(m["text"], m["mentions"], "7001"), "看 " + url + "  总结一下")

    def test_a_post_with_a_link_shifts_its_spans_past_the_title(self):
        url = "https://example.com/d"
        data = self.rich((5, self.prop((1, "7001"), (2, "@Example"))), (1, self.prop((1, " 看 "))), (6, self.prop((1, url))))
        data["title"] = "周报"
        m = normalize({"msg_type": 4, "msg_type_name": "POST", "content": "[富文本] 周报\n@Example 看 ", "content_data": data}, self.key)
        self.assertEqual(m["text"], "[富文本] 周报\n@Example 看 " + url)
        span = m["mentions"][0]
        self.assertEqual(m["text"][span["start"]:span["end"]], "@Example")

    def test_without_a_link_the_spans_stay_on_larkagentxs_text(self):
        data = self.rich((5, self.prop((1, "7001"), (2, "@Example"))), (1, self.prop((1, " 总结"))))
        m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "@Example 总结", "content_data": data}, self.key)
        self.assertEqual((m["text"], m["mentions"]), ("@Example 总结", [{"id": "7001", "start": 0, "end": 8, "label": "@Example"}]))

    def text_of(self, data, content="原文"):
        return normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": content, "content_data": data}, self.key)["text"]

    def test_a_decoder_of_another_shape_keeps_larkagentxs_text(self):
        # Review of #570: none of these may raise; each keeps the text LarkAgentX gave.
        link = (6, self.prop((1, "https://example.com/e")))
        for dictionary in (None, [], "x", 7):
            self.assertEqual(self.text_of({"richText": {"elementIds": ["1"], "elements": {"dictionary": dictionary}}}), "原文")
        for rich in (None, [], "x", {"elements": None}, {"elements": []}, {"elements": {"dictionary": {}}, "elementIds": "12"}):
            m = normalize({"msg_type": 4, "msg_type_name": "TEXT", "content": "原文", "content_data": {"richText": rich}}, self.key)
            self.assertEqual((m["text"], m["mentions"]), ("原文", []))
        data = self.rich((1, self.prop((1, "看 "))), link)
        data["richText"]["elementIds"] = [["1"], {"k": 1}, None, "1", "2"]  # unhashable and non-string ids
        self.assertEqual(self.text_of(data), "看 https://example.com/e")
        data = self.rich(link)
        data["richText"]["elements"]["dictionary"]["3"] = None  # an element that is not a dictionary
        data["richText"]["elements"]["dictionary"]["4"] = "x"
        self.assertEqual(self.text_of(data), "https://example.com/e")
        data = self.rich((1, "看"), link)  # a property decoded as a string instead of bytes
        self.assertEqual(self.text_of(data), "https://example.com/e")
        data = self.rich((6, "https://example.com/e"))
        self.assertEqual(self.text_of(data), "原文")

    def test_a_length_past_the_end_reads_no_address(self):
        # Review of #570: a truncated href is not taken as a shorter one; with no link added LarkAgentX's text stays.
        truncated = bytes([1 << 3 | 2, 50]) + b"https://ex"
        self.assertEqual(self.text_of(self.rich((1, self.prop((1, "看 "))), (6, truncated)), "看 "), "看 ")
        fixed = bytes([2 << 3 | 1]) + b"\x00" * 3  # a fixed64 with only 3 of its 8 bytes
        self.assertEqual(self.text_of(self.rich((6, fixed)), "原文"), "原文")

    def test_an_overlong_varint_ends_the_read_at_once(self):
        # Review of #570: a run of continuation bytes is not read as one huge number.
        from larkx_persona.real import _fields
        overlong = b"\x80" * 100000 + b"\x01"
        started = time.monotonic()
        self.assertEqual(_fields(overlong), {})
        self.assertEqual(_fields(bytes([1 << 3 | 2]) + b"\xff" * 11 + b"\x01"), {})
        self.assertLess(time.monotonic() - started, 1)
        self.assertEqual(self.text_of(self.rich((1, self.prop((1, "看 "))), (6, overlong)), "看 "), "看 ")

    def test_a_linked_post_keeps_its_body_s_leading_lines(self):
        url = "https://example.com/f"
        data = self.rich((1, self.prop((1, "\n  缩进的第一行 "))), (6, self.prop((1, url))))
        data["title"] = "周报"
        m = normalize({"msg_type": 2, "msg_type_name": "POST", "content": "[富文本] 周报\n\n  缩进的第一行", "content_data": data}, self.key)
        self.assertEqual(m["text"], "[富文本] 周报\n\n  缩进的第一行 " + url)

    def test_an_empty_element_after_a_link_keeps_it_apart_from_the_next_words(self):
        data = self.rich((6, self.prop((1, "https://example.com"))), (6, self.prop((2, ""))), (1, self.prop((1, "next"))))
        self.assertEqual(self.text_of(data), "https://example.com next")

    def test_an_anchor_with_no_readable_address_keeps_larkagentxs_text(self):
        # Review of #570: replace LarkAgentX's text only when a link was really added.
        self.assertEqual(self.text_of(self.rich((1, self.prop((1, "看 "))), (6, self.prop((2, "只有标题")))), "看 "), "看 ")
        anchored = {"richText": {"elementIds": [], "anchorIds": ["9"], "elements": {"dictionary": {}}}}
        self.assertEqual(self.text_of(anchored, "看 "), "看 ")
        unreadable = self.rich((1, self.prop((1, "看 "))), (6, b"\xff\xff"))
        self.assertEqual(self.text_of(unreadable, "看 "), "看 ")

    def test_media(self):
        image = normalize({"msg_type_name": "IMAGE", "content_data": {"key": "k"}}, self.key)
        self.assertEqual(image["media"], [{"kind": "image", "key": "k"}])
        document = normalize({"msg_type_name": "FILE", "content_data": {"key": "k", "name": "a.pdf"}}, self.key)
        self.assertEqual(document["media"], [{"kind": "file", "name": "a.pdf"}])

    def test_routing_topic_id_extraction(self):
        dm = normalize({"msg_id": "10", "chat_id": "c_dm", "chat_type": 1, "root_id": "9", "scope": "chat", "anchor": ""}, self.key)
        self.assertEqual((dm["chat_kind"], dm["topic_id"]), ("dm", ""))

        reg = normalize({"msg_id": "11", "chat_id": "g1", "chat_type": 2, "root_id": "0", "scope": "chat", "anchor": ""}, self.key)
        self.assertEqual((reg["chat_kind"], reg["topic_id"]), ("group", ""))

        reply = normalize({"msg_id": "12", "chat_id": "g1", "chat_type": 2, "root_id": "11", "scope": "topic", "anchor": "11"}, self.key)
        self.assertEqual((reply["chat_kind"], reply["topic_id"]), ("group", "11"))

        topic_group_root = normalize({"msg_id": "13", "chat_id": "g_topic", "chat_type": 3, "msg_type_name": "TEXT", "root_id": "0"}, self.key)
        self.assertEqual((topic_group_root["chat_kind"], topic_group_root["topic_id"]), ("group", "13"))

        dispatched_topic_root = normalize({"msg_id": "14", "chat_id": "g_topic2", "chat_type": 2, "scope": "topic", "anchor": "14"}, self.key)
        self.assertEqual((dispatched_topic_root["chat_kind"], dispatched_topic_root["topic_id"]), ("group", "14"))

        # Synthetic defensive fallback cases: pinned LarkAgentX (97ad48e) folds threadId into anchor and does not
        # emit a top-level thread_id key, so these verify normalize() stays safe if a future payload/fixture adds one.
        explicit_thread = normalize({"msg_id": "15", "chat_id": "g1", "chat_type": 2, "thread_id": "omt_99", "root_id": "11"}, self.key)
        self.assertEqual((explicit_thread["chat_kind"], explicit_thread["topic_id"]), ("group", "omt_99"))

        chat_scope_zero_root = normalize(
            {"msg_id": "16", "chat_id": "g1", "chat_type": 2, "scope": "chat", "root_id": "0", "thread_id": "omt_99"}, self.key
        )
        self.assertEqual((chat_scope_zero_root["chat_kind"], chat_scope_zero_root["topic_id"]), ("group", "omt_99"))
        self.assertEqual(_channel_routing(chat_scope_zero_root), {"chat_id": "g1", "chat_kind": "topic", "topic_id": "omt_99"})

        chat_scope_empty_root = normalize(
            {"msg_id": "17", "chat_id": "g1", "chat_type": 2, "scope": "chat", "root_id": "", "thread_id": "omt_100"}, self.key
        )
        self.assertEqual((chat_scope_empty_root["chat_kind"], chat_scope_empty_root["topic_id"]), ("group", "omt_100"))
        self.assertEqual(_channel_routing(chat_scope_empty_root), {"chat_id": "g1", "chat_kind": "topic", "topic_id": "omt_100"})

        dm_with_thread = normalize(
            {"msg_id": "18", "chat_id": "c_dm", "chat_type": 1, "scope": "chat", "root_id": "9", "thread_id": "omt_99"}, self.key
        )
        self.assertEqual((dm_with_thread["chat_kind"], dm_with_thread["topic_id"]), ("dm", ""))
        self.assertEqual(_channel_routing(dm_with_thread), {"chat_id": "c_dm", "chat_kind": "direct"})

        # Regression: chat_type=3 topic-group root still gets msg_id even when scope="chat" and no root/thread IDs.
        topic_group_chat_scope = normalize(
            {"msg_id": "19", "chat_id": "g_topic", "chat_type": 3, "msg_type_name": "TEXT",
             "scope": "chat", "root_id": "0", "thread_id": ""}, self.key
        )
        self.assertEqual((topic_group_chat_scope["chat_kind"], topic_group_chat_scope["topic_id"]), ("group", "19"))
        self.assertEqual(_channel_routing(topic_group_chat_scope), {"chat_id": "g_topic", "chat_kind": "topic", "topic_id": "19"})

        topic_group_system = normalize(
            {"msg_id": "20", "chat_id": "g_topic", "chat_type": 3, "msg_type_name": "SYSTEM",
             "scope": "chat", "root_id": "0", "thread_id": ""}, self.key
        )
        self.assertEqual((topic_group_system["chat_kind"], topic_group_system["topic_id"]), ("group", ""))

        # When agent_group_topics is off (topics=False), group/topic messages suppress chat_kind and topic_id.
        self.assertEqual(_channel_routing(reply, topics=False), {"chat_id": "g1"})
        self.assertEqual(_channel_routing(topic_group_chat_scope, topics=False), {"chat_id": "g_topic"})
        self.assertEqual(_channel_routing(dm_with_thread, topics=False), {"chat_id": "c_dm", "chat_kind": "direct"})

    def test_tag49_markdown_readback_preserves_suffix_and_blocks_agent_loop(self):
        body = (
            "/agent echo\n"
            "## Report\n"
            "- `foo_bar` check [docs](https://example.com/a)\n"
            "<script>alert(1)</script> [xss](javascript:alert(1))\n\n"
            + AGENT_SUFFIX
        )
        data = self.rich((49, self.prop((1, body))))
        m = normalize({"msg_id": "21", "chat_id": "c1", "msg_type": 2, "msg_type_name": "POST", "content": "[富文本]", "content_data": data}, self.key)
        self.assertTrue(m["text"].rstrip().endswith(AGENT_SUFFIX))
        self.assertIn("## Report", m["text"])
        self.assertIn("[docs](https://example.com/a)", m["markdown"])
        self.assertNotIn("<script>", m["markdown"])
        self.assertNotIn("javascript:", m["markdown"])
        connector = Connector(Backend(), mock.Mock(spec=Store), Hub())
        self.assertIsNone(connector._agent_request(m, ME))
        connector.store.claimed.assert_not_called()

    def test_tag49_mixed_with_at_and_links_keeps_mention_spans_aligned(self):
        nodes = {
            "md1": self.node(49, fields=((1, "## Status\n- **done**"),)),
            "p1": self.node(3, children=("at1", "t1", "a1")),
            "at1": self.node(5, fields=((1, "7001"), (2, "@Example"))),
            "t1": self.node(1, " see "),
            "a1": self.node(6, fields=((1, "https://example.com/b"), (2, "docs"))),
            "md2": self.node(49, fields=((1, AGENT_SUFFIX),)),
        }
        data = self.tree(("md1", "p1", "md2"), nodes)
        m = normalize({"msg_id": "22", "chat_id": "c1", "msg_type": 2, "msg_type_name": "POST", "content": "[富文本]", "content_data": data}, self.key)
        self.assertTrue(m["text"].endswith(AGENT_SUFFIX))
        self.assertIn("docs https://example.com/b", m["text"])
        self.assertEqual(len(m["mentions"]), 1)
        span = m["mentions"][0]
        self.assertEqual(span["id"], "7001")
        self.assertEqual(m["text"][span["start"]:span["end"]], "@Example")


class Wave1ReliabilityTest(unittest.TestCase):
    """Revert-to-red regression tests for Wave-1 IM monitoring and settlement fixes."""

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.backend = Backend()
        self.hub = Hub()
        self.c = Connector(self.backend, Store(os.path.join(self.dir.name, "larkx.db")), self.hub)
        self.c._signed_in = True
        self.c._link_up = True
        self.c._account = "Alex Chen"
        self.c._account_id = ME
        self.base = time.time() - 600

    def tearDown(self):
        self.c.close()
        self.dir.cleanup()

    def _things_by_thread(self):
        return {t["thread"]: t for t in self.c.inbox_collect({})["things"]}

    # --- Item 1: muted-group direct reply_to_me & participated_topic admission (preserving privacy exclusions) ---

    def test_wave1_muted_group_admits_direct_reply_and_participated_topic_while_preserving_privacy_and_noise_filter(self):
        self.backend.chats["g_muted"] = {"name": "Muted Project", "last_position": 0, "mute": "muted"}
        # Unrelated main-stream message in muted group must stay filtered out (zero spam).
        self.c.on_message(message("m_noise", "g_muted", 1, kind="group", sender="u_a", text="unrelated chatter", at=self.base))
        self.assertNotIn("g_muted", self._things_by_thread())
        self.assertEqual(self.c.inbox_settle({"threads": ["g_muted"]})["settled"].get("g_muted"), "muted")

        # Unrelated topic I never participated in must also stay filtered out.
        self.c.on_message(message("t_other", "g_muted", 2, kind="group", sender="u_a", text="other topic", at=self.base + 5))
        self.c.on_message(message("t_other_r1", "g_muted", -1, kind="group", sender="u_b", text="other reply",
                                  root="t_other", parent="t_other", at=self.base + 10, in_topic=True))
        self.assertNotIn("g_muted:t_other", self._things_by_thread())
        self.assertEqual(self.c.inbox_settle({"threads": ["g_muted:t_other"]})["settled"].get("g_muted:t_other"), "muted")

        # Direct reply/quote to my message without explicit @me must be admitted and NOT settled as muted.
        self.c.on_message(message("m_mine", "g_muted", 3, kind="group", sender=ME, text="I will deploy at 5pm", at=self.base + 20))
        self.c.on_message(message("m_reply", "g_muted", 4, kind="group", sender="u_b", text="Can we wait until 6pm?",
                                  parent="m_mine", at=self.base + 30))
        things = self._things_by_thread()
        self.assertIn("g_muted", things)
        self.assertEqual(things["g_muted"]["kind"], "group")
        self.assertNotIn("tier", things["g_muted"])
        self.assertNotIn("mentioned", things["g_muted"])
        self.assertEqual(self.c.inbox_settle({"threads": ["g_muted"]})["settled"], {})

        # Topic I participated in earlier (even after my message scrolled past CONTEXT_LINES) must admit new replies.
        self.c.on_message(message("t_mine", "g_muted", 5, kind="group", sender="u_a", text="Release checklist", at=self.base + 40))
        self.c.on_message(message("t_my_msg", "g_muted", -2, kind="group", sender=ME, text="I own the Go build",
                                  root="t_mine", parent="t_mine", at=self.base + 45, in_topic=True))
        for i in range(1, connector_mod.CONTEXT_LINES + 3):
            self.c.on_message(message("t_follow_%d" % i, "g_muted", -2, kind="group", sender="u_b",
                                      text="status update %d" % i, root="t_mine", parent="t_mine",
                                      at=self.base + 50 + i, in_topic=True))
        things = self._things_by_thread()
        self.assertIn("g_muted:t_mine", things)
        self.assertNotIn("tier", things["g_muted:t_mine"])
        self.assertEqual(self.c.inbox_settle({"threads": ["g_muted:t_mine"]})["settled"], {})

        # Explicit privacy exclusions still override direct reply_to_me and participated_topic.
        self.c.inbox_exclude_chats = frozenset(["g_muted"])
        things_excluded = self._things_by_thread()
        self.assertNotIn("g_muted", things_excluded)
        self.assertNotIn("g_muted:t_mine", things_excluded)
        settled_excluded = self.c.inbox_settle({"threads": ["g_muted", "g_muted:t_mine"]})["settled"]
        self.assertEqual(settled_excluded, {"g_muted": "excluded", "g_muted:t_mine": "excluded"})

    # --- Item 2: structured `mentioned` populated from verified `at_me` on latest message ---

    def test_wave1_inbox_item_sets_structured_mentioned_only_for_verified_latest_at_me(self):
        self.backend.chats["g_watch"] = {"name": "Ops Watch", "last_position": 0, "mute": "normal"}
        # Real display-name mention (no literal "@me") with verified at_me=True sets structured mentioned=True.
        self.c.on_message(message("m1", "g_watch", 1, kind="group", sender="u_a",
                                  text="@Alex Chen please check the deploy", at_me=True, at=self.base))
        thing = self._things_by_thread()["g_watch"]
        self.assertEqual(thing["kind"], "mention")
        self.assertIs(thing.get("mentioned"), True)
        self.assertEqual(thing["last_text"], "@Alex Chen please check the deploy")

        # Subsequent non-mention follow-up keeps thread kind="mention" (m1 unanswered) but omits mentioned on last.
        self.c.on_message(message("m2", "g_watch", 2, kind="group", sender="u_b",
                                  text="adding extra logs", at_me=False, at=self.base + 10))
        thing_after = self._things_by_thread()["g_watch"]
        self.assertEqual(thing_after["kind"], "mention")
        self.assertNotIn("mentioned", thing_after)

        # @all alone never sets structured mentioned=True.
        self.backend.chats["g_all"] = {"name": "All Hands", "last_position": 0, "mute": "normal"}
        m_all = message("m_all", "g_all", 1, kind="group", sender="u_a", text="@All notice", at_me=False, at=self.base + 20)
        m_all["at_all"] = True
        self.c.on_message(m_all)
        self.assertNotIn("mentioned", self._things_by_thread()["g_all"])

    # --- Item 3: reconnect catch-up never skips 101 @me when preview/live 102 lands first ---

    def test_wave1_reconnect_preview_102_never_skips_intermediate_101_at_me(self):
        self.backend.chats["g_gap"] = {"name": "Core Group", "last_position": 100, "mute": "muted"}
        # Local store is continuously synced up to position 100.
        self.c.on_message(message("m100", "g_gap", 100, kind="group", sender="u_a", text="before disconnect", at=self.base))

        m101 = message("m101", "g_gap", 101, kind="group", sender="u_a",
                       text="@Alex Chen urgent blocker", at_me=True, at=self.base + 10)
        m102 = message("m102", "g_gap", 102, kind="group", sender="u_b",
                       text="normal followup", at_me=False, at=self.base + 20)

        # Even if 102 lands first (live push racing catch_up or preview write before history pull), 101 must NOT be skipped.
        self.c.on_message(m102)
        self.assertEqual(self.c.store.newest_position("g_gap"), 102)

        pulled_positions = []

        def fake_history(chat, positions):
            pulled_positions.append((chat, list(positions)))
            by_pos = {101: m101, 102: m102}
            return [by_pos[p] for p in positions if p in by_pos]

        self.backend.history = fake_history
        self.backend.feed_cards = lambda **_: {
            "chats": [{"id": "g_gap", "name": "Core Group", "kind": "group", "mute": "muted",
                       "unread": 2, "last_position": 102, "last_at": self.base + 20}],
            "messages": [m102],
        }
        self.c.catch_up()

        self.assertTrue(any(chat == "g_gap" and 101 in pos for chat, pos in pulled_positions), pulled_positions)
        self.assertIsNotNone(self.c.store.message("m101"))
        self.assertEqual(self.c.store.sync_position("g_gap"), 102)
        self.assertEqual(self.c.store.sync_gaps("g_gap"), [])
        thing = self._things_by_thread()["g_gap"]
        self.assertEqual(thing["kind"], "mention")

        # Sub-case: feed card omits/lags last_position while preview message carries position 104 (skipping 103 @me).
        m103 = message("m103", "g_gap", 103, kind="group", sender="u_a",
                       text="@Alex Chen second mention", at_me=True, at=self.base + 30)
        m104 = message("m104", "g_gap", 104, kind="group", sender="u_b",
                       text="after second mention", at_me=False, at=self.base + 40)
        pulled_positions.clear()
        self.backend.history = lambda chat, positions: (
            pulled_positions.append((chat, list(positions))) or
            [m for p, m in {103: m103, 104: m104}.items() if p in positions]
        )
        self.backend.feed_cards = lambda **_: {
            "chats": [{"id": "g_gap", "name": "Core Group", "kind": "group", "mute": "muted",
                       "unread": 2, "last_position": 102, "last_at": self.base + 40}],
            "messages": [m104],
        }
        self.c._sync_feed_on_connect()
        self.assertTrue(any(chat == "g_gap" and 103 in pos for chat, pos in pulled_positions), pulled_positions)
        self.assertIsNotNone(self.c.store.message("m103"))
        self.assertEqual(self.c.store.sync_position("g_gap"), 104)

    def test_wave1_feed_sync_prioritizes_muted_group_personal_mention_and_handles_negative_topic_preview(self):
        # Cold-start muted group with personal mention + negative-position topic reply preview.
        m_muted_at = message("gm_1", "g_muted_at", 10, kind="group", sender="u_a",
                             text="@Alex Chen ping in muted group", at_me=True, at=self.base + 5)
        m_neg_preview = message("neg_1", "g_gap2", -3, kind="group", sender="u_a",
                                text="@Alex Chen reply in topic", root="root_1", parent="root_1",
                                at_me=True, at=self.base + 15, in_topic=True)

        # g_gap2 starts synced at 50; 51 fails transiently during history pull, while preview is negative-position reply.
        self.c.on_message(message("g2_50", "g_gap2", 50, kind="group", sender="u_a", text="base", at=self.base))
        self.assertEqual(self.c.store.newest_position("g_gap2"), 50)

        pulled_order = []

        def fake_history(chat, positions):
            pulled_order.append(chat)
            if chat == "g_gap2":
                raise RuntimeError("transient history failure")
            if chat == "g_muted_at":
                return [m_muted_at]
            return []

        self.backend.history = fake_history
        self.backend.feed_cards = lambda **_: {
            "chats": [
                {"id": "g_normal", "name": "Normal Group", "kind": "group", "mute": "normal",
                 "unread": 1, "last_position": 5, "last_at": self.base + 100},
                {"id": "g_muted_at", "name": "Muted With AtMe", "kind": "group", "mute": "muted",
                 "unread": 1, "last_position": 10, "last_at": self.base + 1, "has_at_me": True},
                {"id": "g_gap2", "name": "Gap Group", "kind": "group", "mute": "normal",
                 "unread": 1, "last_position": 51, "last_at": self.base + 2},
            ],
            "messages": [m_neg_preview],
        }
        self.c._sync_feed_on_connect()

        # Muted group with personal @me is pulled BEFORE ordinary normal group despite older last_at.
        self.assertIn("g_muted_at", pulled_order)
        self.assertLess(pulled_order.index("g_muted_at"), pulled_order.index("g_normal"))
        self.assertIsNotNone(self.c.store.message("gm_1"))
        # Negative-position topic reply preview is still ingested and never corrupts newest_position or sync_position.
        self.assertIsNotNone(self.c.store.message("neg_1"))
        self.assertEqual(self.c.store.newest_position("g_gap2"), 50)
        self.assertEqual(self.c.store.sync_position("g_gap2"), 50)
        self.assertEqual(self.c.store.sync_gaps("g_gap2"), [(51, 51)])

    # --- Item 4: chronological (at, seq) ordering prevents positive-root + negative-reply false `replied` ---

    def test_wave1_positive_owner_root_and_newer_negative_position_reply_never_falsely_settles_replied(self):
        # 1) Group topic: my positive-position root + peer's newer negative-position reply (including > INBOX_DAYS root).
        self.backend.chats["g_topic"] = {"name": "Topic Group", "last_position": 10, "mute": "normal"}
        old_root_at = time.time() - (connector_mod.INBOX_DAYS + 2) * 86400
        reply_at = time.time() - 30
        self.c.on_message(message("root_old", "g_topic", 10, kind="group", sender=ME,
                                  text="My original question", at=old_root_at))
        self.c.on_message(message("rep_neg", "g_topic", -3, kind="group", sender="u_b",
                                  text="Can you clarify this?", root="root_old", parent="root_old",
                                  at=reply_at, in_topic=True))

        # Store.topic_messages and thread_page must place root first and negative-position reply last.
        topic_rows = self.c.store.topic_messages("g_topic", "root_old", 0, 8)
        self.assertEqual([r["id"] for r in topic_rows], ["root_old", "rep_neg"])
        page = self.c.thread_page({"thread": "g_topic:root_old", "limit": 8})
        self.assertEqual([m["id"] for m in page["messages"]], ["root_old", "rep_neg"])

        # Neither inbox_collect nor inbox_settle may misjudge this topic as replied!
        thing = self._things_by_thread()["g_topic:root_old"]
        self.assertNotIn("done", thing)
        self.assertEqual(thing["last"], "rep_neg")
        self.assertEqual(self.c.inbox_settle({"threads": ["g_topic:root_old"]})["settled"], {})

        # Fallback path in inbox_settle when the topic falls outside inbox_topics window (old negative reply):
        stale_reply_at = time.time() - (connector_mod.INBOX_DAYS + 1) * 86400
        self.c.on_message(message("root_stale", "g_topic", 11, kind="group", sender=ME,
                                  text="Older root", at=old_root_at))
        self.c.on_message(message("rep_stale_neg", "g_topic", -4, kind="group", sender="u_b",
                                  text="Peer reply outside window", root="root_stale", parent="root_stale",
                                  at=stale_reply_at, in_topic=True))
        self.assertEqual(self.c.inbox_settle({"threads": ["g_topic:root_stale"]})["settled"], {})

        # 2) Same-second timestamp tie: my positive root (lower seq) + peer negative reply (higher seq).
        tie_at = time.time() - 20
        self.c.on_message(message("root_tie", "g_topic", 12, kind="group", sender=ME, text="Root", at=tie_at))
        self.c.on_message(message("rep_tie", "g_topic", -5, kind="group", sender="u_b",
                                  text="Immediate reply", root="root_tie", parent="root_tie",
                                  at=tie_at, in_topic=True))
        self.assertEqual([r["id"] for r in self.c.store.topic_messages("g_topic", "root_tie", 0, 8)],
                         ["root_tie", "rep_tie"])
        self.assertNotIn("done", self._things_by_thread()["g_topic:root_tie"])
        self.assertEqual(self.c.inbox_settle({"threads": ["g_topic:root_tie"]})["settled"], {})

        # 3) Direct chat (DM) consistency: my positive-position message + peer's newer negative-position topic reply.
        self.c.on_message(message("dm_mine", "c_dm_neg", 20, kind="dm", sender=ME,
                                  text="Sent the draft", at=self.base))
        self.c.on_message(message("dm_peer_neg", "c_dm_neg", -3, kind="dm", sender="u_a",
                                  text="Need one change", root="dm_mine", parent="dm_mine",
                                  at=self.base + 30, in_topic=True))
        dm_thing = self._things_by_thread()["c_dm_neg"]
        self.assertNotIn("done", dm_thing)
        self.assertEqual(dm_thing["last"], "dm_peer_neg")
        self.assertEqual(self.c.inbox_settle({"threads": ["c_dm_neg"]})["settled"], {})

    # --- Round-1 blind review P1-01..P1-08 revert-to-red regression tests ---

    def test_p1_01_unknown_chat_type_live_reply_cannot_bypass_direct_chat_exclusion(self):
        self.c.inbox_exclude_direct_chats = True
        self.c.store.upsert_feed_chat(
            {"id": "c_priv_dm", "name": "Private Peer", "kind": "dm", "mute": "muted", "last_at": self.base},
            self.base,
        )
        self.c.on_message(message("dm_m100", "c_priv_dm", 100, kind="dm", sender=ME, text="my private note", at=self.base))
        # WS cmd 6 reply omitting chatType -> normalize marks chat_kind_unknown=True while defaulting chat_kind="group".
        raw_reply = normalize({
            "msg_id": "dm_m101", "chat_id": "c_priv_dm", "msg_type_name": "TEXT", "position": 101,
            "from_id": "u_a", "content": "private reply", "root_id": "dm_m100", "parent_id": "dm_m100",
            "create_time": self.base + 10,
        }, lambda *_: "")
        self.assertTrue(raw_reply.get("chat_kind_unknown"))
        self.c.on_message(raw_reply)

        self.assertEqual(self.c.store.chat("c_priv_dm")["kind"], "dm")
        things = self._things_by_thread()
        self.assertNotIn("c_priv_dm", things)
        self.assertNotIn("c_priv_dm:dm_m100", things)
        settled = self.c.inbox_settle({"threads": ["c_priv_dm", "c_priv_dm:dm_m100"]})["settled"]
        self.assertEqual(settled, {"c_priv_dm": "excluded", "c_priv_dm:dm_m100": "excluded"})

        # Brand-new chat whose only event omits chatType must fail closed until classification is resolved.
        unknown_first = normalize({
            "msg_id": "u_m1", "chat_id": "c_unknown_first", "msg_type_name": "TEXT", "position": 1,
            "from_id": "u_a", "content": "@Alex Chen hi", "at_me": True, "create_time": self.base + 20,
        }, lambda *_: "")
        self.c.on_message(unknown_first)
        self.assertNotIn("c_unknown_first", self._things_by_thread())
        self.assertEqual(self.c.inbox_settle({"threads": ["c_unknown_first"]})["settled"].get("c_unknown_first"), "excluded")
        # Once verified as a group, it becomes eligible.
        self.c.store.upsert_feed_chat(
            {"id": "c_unknown_first", "name": "Verified Group", "kind": "group", "mute": "normal", "last_at": self.base + 25},
            self.base + 25,
        )
        self.assertIn("c_unknown_first", self._things_by_thread())

    def test_p1_02_baseline_db_migration_reconstructs_preexisting_gaps(self):
        with tempfile.TemporaryDirectory() as mig_dir:
            db_path = os.path.join(mig_dir, "legacy.db")
            conn = sqlite3.connect(db_path)
            conn.executescript("""
                CREATE TABLE chats (
                  id TEXT PRIMARY KEY, name TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT 'group',
                  last_at REAL NOT NULL DEFAULT 0, mute TEXT NOT NULL DEFAULT 'unknown', checked_at REAL NOT NULL DEFAULT 0,
                  bot INTEGER NOT NULL DEFAULT 0, topic INTEGER NOT NULL DEFAULT 0, collapsed INTEGER NOT NULL DEFAULT 0,
                  done INTEGER NOT NULL DEFAULT 0, unread INTEGER NOT NULL DEFAULT 0, read_position INTEGER NOT NULL DEFAULT 0,
                  last_position INTEGER NOT NULL DEFAULT 0, estimate INTEGER NOT NULL DEFAULT 0
                );
                CREATE TABLE messages (
                  seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, chat TEXT NOT NULL,
                  position INTEGER NOT NULL DEFAULT 0, sender TEXT NOT NULL DEFAULT '', sender_name TEXT NOT NULL DEFAULT '',
                  mine INTEGER NOT NULL DEFAULT 0, type TEXT NOT NULL DEFAULT '', text TEXT NOT NULL DEFAULT '',
                  at REAL NOT NULL DEFAULT 0, root TEXT NOT NULL DEFAULT '', parent TEXT NOT NULL DEFAULT '',
                  at_me INTEGER NOT NULL DEFAULT 0, at_all INTEGER NOT NULL DEFAULT 0, sender_type TEXT NOT NULL DEFAULT '',
                  recalled INTEGER NOT NULL DEFAULT 0, deleted INTEGER NOT NULL DEFAULT 0, media TEXT NOT NULL DEFAULT '[]',
                  mentions TEXT NOT NULL DEFAULT '[]', markdown TEXT NOT NULL DEFAULT '', in_topic INTEGER NOT NULL DEFAULT 0,
                  history_only INTEGER NOT NULL DEFAULT 0
                );
            """)
            conn.execute("INSERT INTO chats (id, name, kind, last_at, mute, last_position) VALUES (?, ?, ?, ?, ?, ?)",
                         ("g_mig", "Migrated Group", "group", self.base + 20, "muted", 102))
            conn.execute(
                "INSERT INTO messages (id, chat, position, sender, sender_name, mine, type, text, at, history_only)"
                " VALUES (?, ?, ?, ?, ?, 0, 'TEXT', ?, ?, 0)",
                ("mig_100", "g_mig", 100, "u_a", "Alice", "before", self.base),
            )
            conn.execute(
                "INSERT INTO messages (id, chat, position, sender, sender_name, mine, type, text, at, history_only)"
                " VALUES (?, ?, ?, ?, ?, 0, 'TEXT', ?, ?, 0)",
                ("mig_102", "g_mig", 102, "u_b", "Bob", "after", self.base + 20),
            )
            conn.commit()
            conn.close()

            migrated_store = Store(db_path)
            try:
                self.assertEqual(migrated_store.sync_position("g_mig"), 100)
                self.assertEqual(migrated_store.sync_gaps("g_mig"), [(101, 101)])

                backend = Backend()
                backend.chats["g_mig"] = {"name": "Migrated Group", "last_position": 102, "mute": "muted"}
                m101 = message("mig_101", "g_mig", 101, kind="group", sender="u_a",
                               text="@Alex Chen recovered after migration", at_me=True, at=self.base + 10)
                pulled = []
                backend.history = lambda chat, positions: pulled.append((chat, list(positions))) or (
                    [m101] if 101 in positions else []
                )
                backend.feed_cards = lambda **_: {
                    "chats": [{"id": "g_mig", "name": "Migrated Group", "kind": "group", "mute": "muted",
                               "last_position": 102, "last_at": self.base + 20}],
                    "messages": [],
                }
                c_mig = Connector(backend, migrated_store, Hub())
                c_mig._signed_in = True
                c_mig._link_up = True
                c_mig._account = "Alex Chen"
                c_mig._account_id = ME
                try:
                    c_mig.catch_up()
                    self.assertTrue(any(chat == "g_mig" and 101 in pos for chat, pos in pulled), pulled)
                    self.assertIsNotNone(migrated_store.message("mig_101"))
                    self.assertEqual(migrated_store.sync_position("g_mig"), 102)
                    self.assertEqual(migrated_store.sync_gaps("g_mig"), [])
                finally:
                    c_mig.close()
            finally:
                try:
                    migrated_store.close()
                except Exception:
                    pass

    def test_p1_03_empty_and_capped_history_pulls_never_falsely_close_gaps(self):
        # Sub-case A: empty history response without raising must keep [(101, 101)] open for next reconnect.
        self.backend.chats["g_empty"] = {"name": "Empty Pull", "last_position": 102, "mute": "muted"}
        self.c.on_message(message("e100", "g_empty", 100, kind="group", sender="u_a", text="base", at=self.base))
        self.c.on_message(message("e102", "g_empty", 102, kind="group", sender="u_b", text="later", at=self.base + 20))
        self.assertEqual(self.c.store.sync_position("g_empty"), 100)
        self.assertEqual(self.c.store.sync_gaps("g_empty"), [(101, 101)])

        e101 = message("e101", "g_empty", 101, kind="group", sender="u_a",
                       text="@Alex Chen delayed availability", at_me=True, at=self.base + 10)
        self.backend.feed_cards = lambda **_: {
            "chats": [{"id": "g_empty", "name": "Empty Pull", "kind": "group", "mute": "muted",
                       "last_position": 102, "last_at": self.base + 20}],
            "messages": [],
        }
        calls = []
        self.backend.history = lambda chat, positions: calls.append((chat, list(positions))) or []
        self.c.catch_up()
        self.assertEqual(self.c.store.sync_position("g_empty"), 100)
        self.assertEqual(self.c.store.sync_gaps("g_empty"), [(101, 101)])

        # Next reconnect: 101 is now available and must be pulled and stored.
        calls.clear()
        self.backend.history = lambda chat, positions: calls.append((chat, list(positions))) or (
            [e101] if 101 in positions else []
        )
        self.c.catch_up()
        self.assertTrue(any(chat == "g_empty" and 101 in pos for chat, pos in calls), calls)
        self.assertIsNotNone(self.c.store.message("e101"))
        self.assertEqual(self.c.store.sync_position("g_empty"), 102)
        self.assertEqual(self.c.store.sync_gaps("g_empty"), [])

        # Sub-case B: capped pull (last_pos = 152, 50 missing positions 103..152) must preserve earlier gap [(101, 101)].
        self.c.on_message(message("c100", "g_cap", 100, kind="group", sender="u_a", text="base", at=self.base))
        self.c.on_message(message("c102", "g_cap", 102, kind="group", sender="u_b", text="jump", at=self.base + 2))
        self.assertEqual(self.c.store.sync_gaps("g_cap"), [(101, 101)])
        all_cap = {
            p: message("c%d" % p, "g_cap", p, kind="group", sender="u_a", text="msg %d" % p,
                       at_me=(p == 101), at=self.base + p)
            for p in range(101, 153)
        }
        self.backend.history = lambda chat, positions: [all_cap[p] for p in positions if p in all_cap]
        ok1 = self.c._pull_sync_range("g_cap", 101, 152)
        self.assertFalse(ok1)
        self.assertEqual(self.c.store.sync_gaps("g_cap"), [(101, 101)])
        self.assertEqual(self.c.store.sync_position("g_cap"), 100)
        # Second pass drains the preserved earlier gap 101 and advances sync_position to 152.
        ok2 = self.c._pull_sync_range("g_cap", 101, 152)
        self.assertTrue(ok2)
        self.assertIsNotNone(self.c.store.message("c101"))
        self.assertEqual(self.c.store.sync_gaps("g_cap"), [])
        self.assertEqual(self.c.store.sync_position("g_cap"), 152)

        # Sub-case C: permanently unavailable position retires after bounded retries instead of looping forever.
        self.c.on_message(message("p200", "g_perm", 200, kind="group", sender="u_a", text="base", at=self.base))
        self.c.on_message(message("p202", "g_perm", 202, kind="group", sender="u_b", text="after", at=self.base + 5))
        self.backend.history = lambda chat, positions: []
        self.assertFalse(self.c._pull_sync_range("g_perm", 201, 202))
        self.assertEqual(self.c.store.sync_gaps("g_perm"), [(201, 201)])
        self.assertFalse(self.c._pull_sync_range("g_perm", 201, 202))
        self.assertEqual(self.c.store.sync_gaps("g_perm"), [(201, 201)])
        self.assertTrue(self.c._pull_sync_range("g_perm", 201, 202))
        self.assertEqual(self.c.store.sync_gaps("g_perm"), [])
        self.assertEqual(self.c.store.sync_position("g_perm"), 202)

    def test_p1_04_muted_preview_only_chat_recovers_subsequent_unpushed_mention(self):
        m100 = message("mp100", "g_muted_prev", 100, kind="group", sender="u_a", text="ordinary preview", at=self.base)
        m101 = message("mp101", "g_muted_prev", 101, kind="group", sender="u_b",
                       text="@Alex Chen missed push", at_me=True, at=self.base + 30)
        self.backend.feed_cards = lambda **_: {
            "chats": [{"id": "g_muted_prev", "name": "Muted Preview", "kind": "group", "mute": "muted",
                       "unread": 1, "read_position": 99, "last_position": 100, "last_at": self.base}],
            "messages": [m100],
        }
        self.c._sync_feed_on_connect()
        self.assertIsNotNone(self.c.store.message("mp100"))

        # Make the chat due for stale-mute refresh; server now has unpushed mention at 101.
        self.c.store.mute_chat("g_muted_prev", "muted", 0)
        self.backend.chats["g_muted_prev"] = {"name": "Muted Preview", "last_position": 101, "mute": "muted"}
        self.backend.history = lambda chat, positions: [m101] if chat == "g_muted_prev" and 101 in positions else []

        self.c._refresh_mutes([self.c.store.chat("g_muted_prev")], now=time.time())
        self.assertIsNotNone(self.c.store.message("mp101"))
        things = self._things_by_thread()
        self.assertIn("g_muted_prev", things)
        self.assertEqual(things["g_muted_prev"]["kind"], "mention")
        self.assertIs(things["g_muted_prev"].get("mentioned"), True)

    def test_p1_05_history_only_promotion_and_dm_topic_history_isolation(self):
        # Sub-case A: reading a missing mention via larkx_history caches it as history_only=1;
        # later catch-up must promote it once (with fresh monotonic seq for archive.changes) so inbox sees it.
        self.backend.chats["g_hist"] = {"name": "Hist Group", "last_position": 102, "mute": "muted"}
        self.c.on_message(message("h100", "g_hist", 100, kind="group", sender="u_a", text="start", at=self.base))
        self.c.on_message(message("h102", "g_hist", 102, kind="group", sender="u_b", text="later", at=self.base + 20))
        h101 = message("h101", "g_hist", 101, kind="group", sender="u_a",
                       text="@Alex Chen cached first via history", at_me=True, at=self.base + 10)
        self.backend.history = lambda chat, positions: [h101] if chat == "g_hist" and 101 in positions else []
        self.c.tools_call({"name": "larkx_history", "args": {"chat": "g_hist", "limit": 5}})
        self.assertEqual(self.c.store.message("h101")["history_only"], 1)
        # Advance archive cursor past h100 and h102 before catch-up promotes h101.
        arch1 = self.c.archive_changes({})
        cursor_before = arch1["next"]

        self.backend.feed_cards = lambda **_: {
            "chats": [{"id": "g_hist", "name": "Hist Group", "kind": "group", "mute": "muted",
                       "last_position": 102, "last_at": self.base + 20}],
            "messages": [],
        }
        self.c.catch_up()
        promoted = self.c.store.message("h101")
        self.assertEqual(promoted["history_only"], 0)
        self.assertEqual(self.c.store.sync_position("g_hist"), 102)
        self.assertEqual(self.c.store.sync_gaps("g_hist"), [])
        self.assertEqual(self._things_by_thread()["g_hist"]["kind"], "mention")
        # Archive cursor sees the promoted row once.
        arch2 = self.c.archive_changes({"cursor": cursor_before})
        archived_ids = [m["id"] for b in arch2["batches"] for m in b["messages"]]
        self.assertEqual(archived_ids, ["h101"])
        # Duplicate delivery after promotion returns False.
        self.assertFalse(self.c.on_message(h101))

        # Sub-case B: reading a DM topic reply via larkx_thread (history_only=1) must NOT create inbox or snapshot noise.
        self.c.on_message(message("dm_root", "c_dm_hist", 50, kind="dm", sender=ME, text="my dm", at=self.base))
        dm_hist_reply = message("dm_rep_hist", "c_dm_hist", -3, kind="dm", sender="u_a",
                                text="@Alex Chen cached reply", root="dm_root", parent="dm_root",
                                at_me=True, at=self.base + 30, in_topic=True)
        self.backend.thread_messages = lambda chat, tid, **_: {
            "thread_id": tid, "root_id": "dm_root", "reply_count": 1, "before": 0, "messages": [dm_hist_reply],
        }
        self.c.tools_call({"name": "larkx_thread", "args": {"chat": "c_dm_hist", "thread_id": "dm_root"}})
        self.assertEqual(self.c.store.message("dm_rep_hist")["history_only"], 1)

        dm_thing = self._things_by_thread().get("c_dm_hist")
        self.assertEqual((dm_thing or {}).get("done"), "replied")
        self.assertEqual(self.c.inbox_settle({"threads": ["c_dm_hist"]})["settled"].get("c_dm_hist"), "replied")
        snap = self.c.snapshot_get({})
        self.assertFalse(any(e.get("preview") == "@Alex Chen cached reply" for e in snap["chats"]["at_me"]))

    def test_p1_06_recovered_mention_preserved_independently_for_watch_while_followup_stays_unmarked(self):
        self.backend.chats["g_watch_rec"] = {"name": "Watch Recovery", "last_position": 100, "mute": "muted"}
        self.c.on_message(message("w100", "g_watch_rec", 100, kind="group", sender="u_a", text="base", at=self.base))
        w101 = message("w101", "g_watch_rec", 101, kind="group", sender="u_a",
                       text="@Alex Chen urgent blocker", at_me=True, at=self.base + 10)
        w102 = message("w102", "g_watch_rec", 102, kind="group", sender="u_b",
                       text="ordinary follow-up", at_me=False, at=self.base + 20)
        # 102 arrives first; reconnect recovers 101; collect inbox once.
        self.c.on_message(w102)
        self.backend.history = lambda chat, positions: [w101] if chat == "g_watch_rec" and 101 in positions else []
        self.backend.feed_cards = lambda **_: {
            "chats": [{"id": "g_watch_rec", "name": "Watch Recovery", "kind": "group", "mute": "muted",
                       "unread": 2, "last_position": 102, "last_at": self.base + 20}],
            "messages": [w102],
        }
        self.c.catch_up()

        thing = self._things_by_thread()["g_watch_rec"]
        self.assertEqual(thing["kind"], "mention")
        self.assertEqual(thing["last"], "102")
        self.assertEqual(thing["last_text"], "ordinary follow-up")
        self.assertNotIn("mentioned", thing)
        events = thing.get("mention_events") or []
        self.assertEqual(len(events), 1)
        self.assertEqual(events[0]["id"], "101")
        self.assertEqual(events[0]["sender_id"], "u_a")
        self.assertEqual(events[0]["text"], "@Alex Chen urgent blocker")
        # Idempotent across repeated inbox_collect calls.
        self.assertEqual(self._things_by_thread()["g_watch_rec"], thing)

    def test_p1_07_muted_group_direct_reply_stays_anchored_past_unrelated_chatter_and_context_window(self):
        self.backend.chats["g_reply_win"] = {"name": "Muted Direct Window", "last_position": 0, "mute": "muted"}
        self.c.on_message(message("rw100", "g_reply_win", 100, kind="group", sender=ME,
                                  text="Please confirm the config", at=self.base))
        self.c.on_message(message("rw101", "g_reply_win", 101, kind="group", sender="u_a",
                                  text="Confirmed, ready to go", parent="rw100", at=self.base + 10))
        thing_101 = self._things_by_thread()["g_reply_win"]
        self.assertEqual(thing_101["last"], "101")
        self.assertEqual(thing_101["preview"], "Confirmed, ready to go")

        # 102..108: unrelated chatter must NOT replace the qualifying direct reply as the inbox item's newest message.
        for pos in range(102, 109):
            self.c.on_message(message("rw%d" % pos, "g_reply_win", pos, kind="group", sender="u_b",
                                      text="unrelated chatter %d" % pos, at=self.base + pos))
        thing_108 = self._things_by_thread()["g_reply_win"]
        self.assertEqual(thing_108["last"], "101")
        self.assertEqual(thing_108["preview"], "Confirmed, ready to go")
        self.assertEqual(self.c.inbox_settle({"threads": ["g_reply_win"]})["settled"], {})

        # 109..110: pushes 101 completely outside the 8-message CONTEXT_LINES window; must remain collected and unsettled.
        for pos in (109, 110):
            self.c.on_message(message("rw%d" % pos, "g_reply_win", pos, kind="group", sender="u_b",
                                      text="unrelated chatter %d" % pos, at=self.base + pos))
        thing_110 = self._things_by_thread()["g_reply_win"]
        self.assertEqual(thing_110["last"], "101")
        self.assertEqual(thing_110["preview"], "Confirmed, ready to go")
        self.assertEqual(self.c.inbox_settle({"threads": ["g_reply_win"]})["settled"], {})

        # Owner finally replies -> settles cleanly as replied.
        self.c.on_message(message("rw111", "g_reply_win", 111, kind="group", sender=ME,
                                  text="Thanks!", at=self.base + 111))
        self.assertEqual(self._things_by_thread()["g_reply_win"].get("done"), "replied")
        self.assertEqual(self.c.inbox_settle({"threads": ["g_reply_win"]})["settled"].get("g_reply_win"), "replied")

    def test_p1_08_equal_timestamp_reverse_arrival_and_batch_copy_never_false_replied(self):
        tie_at = time.time() - 25
        # 1) Delayed history recovery reverse arrival in group topic: negative reply inserted FIRST (lower seq),
        # owner positive root inserted SECOND (higher seq), identical timestamp -> must NOT settle as replied.
        self.backend.chats["g_tie_rev"] = {"name": "Tie Group", "last_position": 100, "mute": "normal"}
        self.c.on_message(message("rev_rep", "g_tie_rev", -1, kind="group", sender="u_b",
                                  text="Peer reply arrived first", root="rev_root", parent="rev_root",
                                  at=tie_at, in_topic=True))
        self.c.on_message(message("rev_root", "g_tie_rev", 100, kind="group", sender=ME,
                                  text="Owner root recovered second", at=tie_at))
        self.assertLess(self.c.store.message("rev_rep")["seq"], self.c.store.message("rev_root")["seq"])
        self.assertEqual([r["id"] for r in self.c.store.topic_messages("g_tie_rev", "rev_root", 0, 8)],
                         ["rev_root", "rev_rep"])
        thing = self._things_by_thread()["g_tie_rev:rev_root"]
        self.assertNotIn("done", thing)
        self.assertEqual(thing["last"], "rev_rep")
        self.assertEqual(self.c.inbox_settle({"threads": ["g_tie_rev:rev_root"]})["settled"], {})

        # 2) Same reverse arrival in DM: negative reply inserted first, owner positive root second, equal timestamp.
        self.c.on_message(message("dm_rev_rep", "c_dm_tie_rev", -1, kind="dm", sender="u_a",
                                  text="DM reply arrived first", root="dm_rev_root", parent="dm_rev_root",
                                  at=tie_at, in_topic=True))
        self.c.on_message(message("dm_rev_root", "c_dm_tie_rev", 100, kind="dm", sender=ME,
                                  text="DM root recovered second", at=tie_at))
        self.assertLess(self.c.store.message("dm_rev_rep")["seq"], self.c.store.message("dm_rev_root")["seq"])
        dm_thing = self._things_by_thread()["c_dm_tie_rev"]
        self.assertNotIn("done", dm_thing)
        self.assertEqual(dm_thing["last"], "dm_rev_rep")
        self.assertEqual(self.c.inbox_settle({"threads": ["c_dm_tie_rev"]})["settled"], {})

        # 3) Unrelated ties at identical timestamp keep seq order.
        self.c.on_message(message("unrel_1", "g_unrel", 1, kind="group", sender="u_a", text="first", at=tie_at))
        self.c.on_message(message("unrel_2", "g_unrel", 2, kind="group", sender="u_b", text="second", at=tie_at))
        self.assertEqual([r["id"] for r in self.c.store.recent_messages("g_unrel", 8)], ["unrel_1", "unrel_2"])

        # 4) Batch-copy / thread_messages chronological sorter puts owner positive root BEFORE negative reply on equal at.
        from extensions.larkx.src.larkx_persona.real import _sort_messages_chronologically
        rep_batch = message("b_rep", "g_tie_rev", -1, kind="group", sender="u_b",
                            text="Peer reply", root="b_root", parent="b_root", at=tie_at, in_topic=True)
        root_batch = message("b_root", "g_tie_rev", 100, kind="group", sender=ME,
                             text="Owner root", at=tie_at)
        sorted_batch = _sort_messages_chronologically([rep_batch, root_batch])
        self.assertEqual([m["id"] for m in sorted_batch], ["b_root", "b_rep"])


if __name__ == "__main__":
    unittest.main()
