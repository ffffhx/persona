"""Unit tests for Feishu cloud document @mention monitoring (DOC=3 feed cards, PushDocFeedRequest,
structured comment/reply & body/table scanning, overlap-window dedup, zero-token diff gate, and
zero-regression chat/muted-group behavior)."""
import asyncio
import contextlib
import io
import json
import os
import sys
import tempfile
import time
import types
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "src"))

from larkx_persona import doc_mentions, feed, main
from larkx_persona.connector import Connector
from larkx_persona.fixture import FixtureBackend, ME, _message
from larkx_persona.real import RealBackend
from larkx_persona.store import Store


def _pb_str(field_no, text):
    raw = text.encode("utf-8")
    return bytes([(field_no << 3) | 2, len(raw)]) + raw


def _at_prop(user_id, label):
    return _pb_str(1, user_id) + _pb_str(2, label)


def _text_prop(text):
    return _pb_str(1, text)


class _FakeHub:
    def __init__(self):
        self.events = []
        self.calls = []
        self.logs = []

    def emit(self, name, params):
        self.events.append((name, params))

    def call(self, method, params):
        self.calls.append((method, params))
        return {}

    def log(self, line):
        self.logs.append(line)


class DocFeedCardParsingTest(unittest.TestCase):
    def test_doc_card_comment_mention_captured_and_chat_cards_untouched(self):
        resp = {
            "cards": [
                {"id": "c_100", "type": 1, "feedType": 1, "status": 1, "updateTimeMs": 1700000100000},
                {"id": "c_app", "type": 8, "feedType": 1, "status": 1, "updateTimeMs": 1700000101000},
                {"id": "df_300", "type": 3, "feedType": 1, "status": 1, "updateTimeMs": 1700000102000},
            ],
            "chats": {
                "c_100": {"id": "c_100", "name": "Direct Peer", "type": 1, "isRemind": True,
                          "lastMessagePosition": 5, "readPosition": 4},
                "c_app": {"id": "c_app", "name": "Deploy Bot", "type": 1, "isRemind": True,
                          "lastMessagePosition": 2, "readPosition": 1},
            },
            "docFeeds": {
                "df_300": {
                    "id": "df_300",
                    "title": "Q4 Launch Checklist",
                    "type": 8,
                    "token": "doxcnLaunch12345",
                    "url": "https://example.feishu.cn/docx/doxcnLaunch12345",
                    "updateTime": 1700000102,
                },
            },
            "docMessages": {
                "dm_1": {
                    "id": "dm_1",
                    "type": 2,  # COMMENT
                    "docFeedId": "df_300",
                    "fromId": "7002",
                    "createTime": 1700000102,
                    "isAtMe": True,
                    "richText": {
                        "elementIds": ["1", "2"],
                        "elements": {
                            "dictionary": {
                                "1": {"tag": 5, "property": _at_prop("9001", "@Alice")},
                                "2": {"tag": 1, "property": _text_prop(" please confirm the rollout date")},
                            }
                        },
                    },
                    "extra": json.dumps({
                        "comment_id": "cmt_42",
                        "reply_id": "rep_99",
                        "quote": "Target rollout window",
                        "sender_name": "Bob",
                    }),
                },
            },
            "nextCursor": 0,
        }

        # Existing chat feed parser still keeps ONLY CHAT / APP_CHAT and skips DOC=3.
        items, _, _, _ = feed.parse_feed_cards_response(resp)
        self.assertEqual({x["id"] for x in items}, {"c_100", "c_app"})
        by_id = {x["id"]: x for x in items}
        self.assertEqual(by_id["c_100"]["kind"], "dm")
        self.assertEqual(by_id["c_app"]["kind"], "bot")

        # Separate DOC=3 parser captures the comment mention accurately.
        events = feed.parse_feed_doc_cards(resp, owner_ids=("9001",))
        self.assertEqual(len(events), 1)
        ev = events[0]
        self.assertEqual(ev["dedup_key"], "doxcnLaunch12345:cmt_42:rep_99")
        self.assertEqual(ev["doc_token"], "doxcnLaunch12345")
        self.assertEqual(ev["doc_title"], "Q4 Launch Checklist")
        self.assertEqual(ev["doc_url"], "https://example.feishu.cn/docx/doxcnLaunch12345")
        self.assertEqual(ev["comment_id"], "cmt_42")
        self.assertEqual(ev["reply_id"], "rep_99")
        self.assertEqual(ev["sender_id"], "7002")
        self.assertEqual(ev["sender_name"], "Bob")
        self.assertEqual(ev["quote"], "Target rollout window")
        self.assertIn("please confirm the rollout date", ev["text"])
        self.assertEqual(ev["source"], "doc_feed")

    def test_non_mention_doc_activity_and_malformed_doc_cards_never_alert_or_crash(self):
        resp = {
            "cards": [
                "not-a-dict",
                {"id": "df_hidden", "type": 3, "isHide": True, "status": 1},
                {"id": "df_deleted", "type": 3, "status": 3},
                {"id": "df_ok", "type": 3, "status": 1},
                {"id": "", "type": 3},
            ],
            "docFeeds": {
                "df_hidden": {"id": "df_hidden", "token": "doxcnHidden111", "title": "Hidden"},
                "df_deleted": {"id": "df_deleted", "token": "doxcnDeleted11", "title": "Deleted"},
                "df_ok": {"id": "df_ok", "token": "doxcnNoise1234", "title": "Team Notes"},
                "df_bad": "malformed",
            },
            "docMessages": {
                "m_hidden": {"id": "m_hidden", "type": 1, "docFeedId": "df_hidden", "fromId": "7002", "isAtMe": True},
                "m_deleted": {"id": "m_deleted", "type": 1, "docFeedId": "df_deleted", "fromId": "7002", "isAtMe": True},
                # Ordinary comment without @me (plain text "@Alice" must not trigger).
                "m_plain_comment": {
                    "id": "m_plain_comment", "type": 2, "docFeedId": "df_ok", "fromId": "7002",
                    "content": "@Alice looks good", "isAtMe": False,
                },
                # Mention of someone else, not owner.
                "m_other_mention": {
                    "id": "m_other_mention", "type": 1, "docFeedId": "df_ok", "fromId": "7002",
                    "isAtMe": False,
                    "richText": {"elementIds": ["1"], "elements": {"dictionary": {"1": {"tag": 5, "property": _at_prop("8888", "@Other")}}}},
                },
                # Self-authored mention must not self-alert.
                "m_self": {
                    "id": "m_self", "type": 1, "docFeedId": "df_ok", "fromId": "9001",
                    "isAtMe": True, "content": "note to self",
                },
                # Non-mention event types must be ignored even if stale isAtMe=True.
                "m_share": {"id": "m_share", "type": 5, "docFeedId": "df_ok", "fromId": "7002", "isAtMe": True},
                "m_solve": {"id": "m_solve", "type": 4, "docFeedId": "df_ok", "fromId": "7002", "isAtMe": True},
                "m_react": {"id": "m_react", "type": 7, "docFeedId": "df_ok", "fromId": "7002", "isAtMe": True},
                "m_withdraw": {"id": "m_withdraw", "type": 9, "docFeedId": "df_ok", "fromId": "7002", "isAtMe": True},
                # Corrupted extra JSON and missing fields degrade safely.
                "m_corrupt": {"id": "m_corrupt", "type": 2, "docFeedId": "df_bad", "extra": "{bad-json", "fromId": "7002"},
                "m_not_dict": "bad",
            },
        }
        self.assertEqual(feed.parse_feed_doc_cards(resp, owner_ids=("9001",)), [])
        # PushDocFeedRequest with DELETE(3) or READ(4) status is also ignored.
        for status in (3, 4, "DELETE", "READ"):
            self.assertEqual(
                doc_mentions.extract_doc_feed_mentions({
                    "status": status,
                    "docFeed": {"id": "df_ok", "token": "doxcnNoise1234", "title": "Notes"},
                    "docMessages": {"m1": {"id": "m1", "type": 1, "docFeedId": "df_ok", "fromId": "7002", "isAtMe": True}},
                }, owner_ids=("9001",)),
                [],
            )


class CommentAndBodyMentionsTest(unittest.TestCase):
    def test_structured_comment_person_user_id_and_reply_capture(self):
        doc_meta = {
            "token": "doxcnSpec98765",
            "title": "API Migration Plan",
            "doc_type": "docx",
            "url": "https://example.feishu.cn/docx/doxcnSpec98765",
        }
        comments_payload = {
            "code": 0,
            "data": {
                "items": [
                    {
                        "comment_id": "cmt_10",
                        "user_id": "ou_bob",
                        "create_time": 1700000200,
                        "update_time": 1700000250,
                        "is_solved": False,
                        "quote": "Backward compatibility section",
                        "reply_list": {
                            "replies": [
                                {
                                    "reply_id": "rep_10_1",
                                    "user_id": "ou_bob",
                                    "create_time": 1700000200,
                                    "content": {
                                        "elements": [
                                            {"type": "text_run", "text_run": {"text": "Plain text @Alice without person tag"}},
                                        ]
                                    },
                                },
                                {
                                    "reply_id": "rep_10_2",
                                    "user_id": "ou_carol",
                                    "create_time": 1700000250,
                                    "content": {
                                        "elements": [
                                            {"type": "person", "person": {"user_id": "ou_owner_test", "name": "Alice"}},
                                            {"type": "text_run", "text_run": {"text": " please review the schema change"}},
                                        ]
                                    },
                                },
                                # Self-authored reply mentioning self must be ignored.
                                {
                                    "reply_id": "rep_10_3",
                                    "user_id": "ou_owner_test",
                                    "create_time": 1700000260,
                                    "content": {
                                        "elements": [
                                            {"type": "person", "person": {"user_id": "ou_owner_test", "name": "Alice"}},
                                            {"type": "text_run", "text_run": {"text": " self reminder"}},
                                        ]
                                    },
                                },
                            ]
                        },
                    },
                    # Solved comment is ignored by default.
                    {
                        "comment_id": "cmt_solved",
                        "user_id": "ou_bob",
                        "create_time": 1700000300,
                        "is_solved": True,
                        "reply_list": {
                            "replies": [
                                {
                                    "reply_id": "rep_solved_1",
                                    "user_id": "ou_bob",
                                    "create_time": 1700000300,
                                    "content": {
                                        "elements": [
                                            {"type": "person", "person": {"user_id": "ou_owner_test", "name": "Alice"}},
                                            {"type": "text_run", "text_run": {"text": " already done"}},
                                        ]
                                    },
                                }
                            ]
                        },
                    },
                ]
            },
        }
        events = doc_mentions.extract_comment_mentions(doc_meta, comments_payload, owner_ids=("ou_owner_test",))
        self.assertEqual(len(events), 1)
        ev = events[0]
        self.assertEqual(ev["dedup_key"], "doxcnSpec98765:cmt_10:rep_10_2")
        self.assertEqual(ev["comment_id"], "cmt_10")
        self.assertEqual(ev["reply_id"], "rep_10_2")
        self.assertEqual(ev["sender_id"], "ou_carol")
        self.assertEqual(ev["quote"], "Backward compatibility section")
        self.assertEqual(ev["event_type"], "reply")
        self.assertIn("please review the schema change", ev["text"])
        self.assertEqual(ev["mentioned_ids"], ["ou_owner_test"])

    def test_docx_body_and_table_mentions_in_client_vars_and_openapi_formats(self):
        # Format 1: LarkX client_vars block_map with paragraph + table cell @mentions.
        client_vars_doc = {
            "token": "doxcnBody11111",
            "title": "Weekly Plan",
            "url": "https://example.feishu.cn/docx/doxcnBody11111",
            "kind": "docx",
            "blocks": {
                "blk_para": {
                    "id": "blk_para",
                    "data": {
                        "type": "text",
                        "text": {
                            "apool": {"numToAttrib": {"0": ["inline-component", json.dumps({"type": "user", "data": {"uid": "ou_owner_test"}})]}},
                            "initialAttributedTexts": {"text": {"0": "Owner: @Alice finalize milestone"}},
                        },
                    },
                },
                "blk_cell": {"id": "blk_cell", "data": {"type": "table_cell", "children": ["blk_cell_txt"]}},
                "blk_cell_txt": {
                    "id": "blk_cell_txt",
                    "data": {
                        "type": "text",
                        "text": {
                            "apool": {"numToAttrib": {"0": ["inline-component", json.dumps({"type": "user", "data": {"uid": "9001"}})]}},
                            "initialAttributedTexts": {"text": {"0": "Action item for @Alice"}},
                        },
                    },
                },
                "blk_other": {
                    "id": "blk_other",
                    "data": {
                        "type": "text",
                        "text": {
                            "apool": {"numToAttrib": {"0": ["inline-component", json.dumps({"type": "user", "data": {"uid": "ou_someone_else"}})]}},
                            "initialAttributedTexts": {"text": {"0": "Assigned to @Bob"}},
                        },
                    },
                },
            },
        }
        body_events = doc_mentions.extract_body_mentions(client_vars_doc, owner_ids=("ou_owner_test", "9001"))
        self.assertEqual(
            {e["dedup_key"] for e in body_events},
            {"doxcnBody11111:body:blk_para", "doxcnBody11111:table:blk_cell_txt"},
        )

        # Format 2: OpenAPI docx blocks list with table cell (block_type=32) + mention_user.
        openapi_blocks = {
            "data": {
                "items": [
                    {"block_id": "tc_1", "block_type": 32},
                    {
                        "block_id": "p_in_table",
                        "parent_id": "tc_1",
                        "block_type": 2,
                        "text": {
                            "elements": [
                                {"mention_user": {"user_id": "ou_owner_test"}},
                                {"text_run": {"content": " please fill metrics"}},
                            ]
                        },
                    },
                ]
            }
        }
        oa_events = doc_mentions.extract_body_mentions(
            openapi_blocks,
            owner_ids=("ou_owner_test",),
            doc_meta={"token": "doxcnTable222", "title": "Metrics Sheet"},
        )
        self.assertEqual(len(oa_events), 1)
        self.assertEqual(oa_events[0]["dedup_key"], "doxcnTable222:table:p_in_table")
        self.assertIn("please fill metrics", oa_events[0]["text"])


class OverlapWindowDedupAndZeroTokenGateTest(unittest.TestCase):
    def test_overlap_window_dedup_cross_source_and_partial_failure_watermark(self):
        with tempfile.TemporaryDirectory() as tmp:
            state_path = os.path.join(tmp, "doc_mentions_state.json")
            state = doc_mentions.FileMentionState(state_path)
            scanner = doc_mentions.DocMentionScanner(
                state,
                owner_ids=("ou_owner_test", "9001"),
                overlap_seconds=300,
                lookback_seconds=3600,
            )

            doc_meta = {"token": "doxcnShared1", "title": "Shared Spec", "url": "https://example.feishu.cn/docx/doxcnShared1"}
            # Same (doc_token, comment_id, reply_id) arrives via BOTH DOC=3 feed card and comment API.
            feed_payload = {
                "status": 1,
                "docFeed": {"id": "df_1", "token": "doxcnShared1", "title": "Shared Spec", "url": doc_meta["url"]},
                "docMessages": {
                    "dm_1": {
                        "id": "dm_1", "type": 2, "docFeedId": "df_1", "fromId": "7002",
                        "createTime": 1700001000, "isAtMe": True, "content": "Check this",
                        "extra": json.dumps({"comment_id": "cmt_1", "reply_id": "rep_1"}),
                    }
                },
            }
            comment_payload = {
                "items": [{
                    "comment_id": "cmt_1",
                    "user_id": "ou_bob",
                    "create_time": 1700001000,
                    "reply_list": {
                        "replies": [{
                            "reply_id": "rep_1",
                            "user_id": "ou_bob",
                            "create_time": 1700001000,
                            "content": {
                                "elements": [
                                    {"type": "person", "person": {"user_id": "ou_owner_test"}},
                                    {"type": "text_run", "text_run": {"text": " Check this"}},
                                ]
                            },
                        }]
                    },
                }]
            }

            r1 = scanner.scan(
                docs=[doc_meta],
                list_comments=lambda _: comment_payload,
                feed_payloads=[feed_payload],
                now=1700001050.0,
            )
            self.assertTrue(r1["changed"])
            self.assertEqual(len(r1["new_events"]), 1)
            self.assertEqual(r1["skipped_duplicates"], 1)
            self.assertEqual(r1["watermark"], 1700001050.0)

            # Second run within overlap window: same item re-fetched, zero-token diff gate reports changed=False.
            reloaded_state = doc_mentions.FileMentionState(state_path)
            scanner2 = doc_mentions.DocMentionScanner(reloaded_state, owner_ids=("ou_owner_test", "9001"), overlap_seconds=300)
            r2 = scanner2.scan(
                docs=[doc_meta],
                list_comments=lambda _: comment_payload,
                feed_payloads=[feed_payload],
                now=1700001150.0,
            )
            self.assertFalse(r2["changed"])
            self.assertEqual(r2["new_events"], [])
            self.assertEqual(r2["scan_since"], 1700001050.0 - 300)
            self.assertEqual(r2["skipped_duplicates"], 2)

            # Delayed mention with timestamp inside the overlap window IS caught while earlier ones stay deduped.
            delayed_comments = {
                "items": [
                    comment_payload["items"][0],
                    {
                        "comment_id": "cmt_2",
                        "user_id": "ou_carol",
                        "create_time": 1700001020,  # earlier than watermark 1700001150, inside overlap [850..1150]
                        "reply_list": {
                            "replies": [{
                                "reply_id": "rep_2",
                                "user_id": "ou_carol",
                                "create_time": 1700001020,
                                "content": {
                                    "elements": [
                                        {"type": "person", "person": {"user_id": "ou_owner_test"}},
                                        {"type": "text_run", "text_run": {"text": " delayed indexing mention"}},
                                    ]
                                },
                            }]
                        },
                    },
                ]
            }
            r3 = scanner2.scan(docs=[doc_meta], list_comments=lambda _: delayed_comments, now=1700001200.0)
            self.assertTrue(r3["changed"])
            self.assertEqual([e["dedup_key"] for e in r3["new_events"]], ["doxcnShared1:cmt_2:rep_2"])

            # Partial API error must NOT advance watermark past the failed window.
            wm_before_err = reloaded_state.watermark()
            r_err = scanner2.scan(
                docs=[doc_meta],
                list_comments=mock.Mock(side_effect=RuntimeError("transient upstream failure")),
                now=1700001500.0,
            )
            self.assertTrue(r_err["errors"])
            self.assertEqual(reloaded_state.watermark(), wm_before_err)

    def test_cli_zero_token_diff_gate_exits_silently_when_unchanged(self):
        with tempfile.TemporaryDirectory() as tmp:
            state_path = os.path.join(tmp, "state.json")
            input_path = os.path.join(tmp, "input.json")
            bundle = {
                "docs": [{"token": "doxcnCli123", "title": "CLI Spec", "url": "https://example.feishu.cn/docx/doxcnCli123"}],
                "comments_by_token": {
                    "doxcnCli123": {
                        "items": [{
                            "comment_id": "c1",
                            "user_id": "ou_bob",
                            "create_time": 1700002000,
                            "reply_list": {
                                "replies": [{
                                    "reply_id": "r1",
                                    "user_id": "ou_bob",
                                    "create_time": 1700002000,
                                    "content": {
                                        "elements": [
                                            {"type": "person", "person": {"user_id": "ou_owner_test"}},
                                            {"type": "text_run", "text_run": {"text": " ping from cli"}},
                                        ]
                                    },
                                }]
                            },
                        }]
                    }
                },
            }
            with open(input_path, "w", encoding="utf-8") as f:
                json.dump(bundle, f)

            buf1 = io.StringIO()
            with contextlib.redirect_stdout(buf1):
                rc1 = doc_mentions.main([
                    "--state-file", state_path,
                    "--owner-id", "ou_owner_test",
                    "--input-json", input_path,
                    "--now", "1700002010",
                ])
            self.assertEqual(rc1, 0)
            out1 = json.loads(buf1.getvalue())
            self.assertTrue(out1["changed"])
            self.assertEqual(len(out1["new_events"]), 1)

            # Second run with identical overlapping input: zero output (zero-token silent exit).
            buf2 = io.StringIO()
            with contextlib.redirect_stdout(buf2):
                rc2 = doc_mentions.main([
                    "--state-file", state_path,
                    "--owner-id", "ou_owner_test",
                    "--input-json", input_path,
                    "--now", "1700002060",
                ])
            self.assertEqual(rc2, 0)
            self.assertEqual(buf2.getvalue(), "")


class ConnectorAndRealBackendIntegrationTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.backend = FixtureBackend()
        self.store = Store(os.path.join(self.tmp.name, "larkx.db"))
        self.hub = _FakeHub()
        self.c = Connector(self.backend, self.store, self.hub)
        self.c._signed_in = True
        self.c._link_up = True
        self.c._account = "Test Account"
        self.c._account_id = ME

    def tearDown(self):
        self.c.close()
        self.store.close()
        self.tmp.cleanup()

    def test_opt_in_doc_mentions_deliver_to_inbox_without_regressing_chats_or_muted_groups(self):
        now = time.time()
        # Seed normal DM, normal group, muted group with plain message + muted group with @me + @all.
        self.store.upsert_feed_chats([
            {"id": "c_dm", "name": "Direct Peer", "kind": "dm", "mute": "normal", "unread": 1, "last_position": 1, "last_at": now},
            {"id": "c_muted_plain", "name": "Muted Plain Group", "kind": "group", "mute": "muted", "unread": 1, "last_position": 1, "last_at": now},
            {"id": "c_muted_atme", "name": "Muted Mention Group", "kind": "group", "mute": "muted", "unread": 1, "last_position": 2, "last_at": now},
            {"id": "c_muted_atall", "name": "Muted AtAll Group", "kind": "group", "mute": "muted", "unread": 1, "last_position": 1, "last_at": now},
            {"id": "c_app", "name": "App Bot", "kind": "bot", "bot": True, "mute": "normal", "unread": 1, "last_position": 1, "last_at": now},
        ], now)
        self.c.on_message(_message("m_dm_1", "c_dm", "dm", 1, "u_a", "hello"))
        self.c.on_message(_message("m_mp_1", "c_muted_plain", "group", 1, "u_b", "ordinary chatter"))
        self.c.on_message(_message("m_ma_1", "c_muted_atme", "group", 2, "u_b", "@me please check", at_me=True))
        self.c.on_message(_message("m_mall_1", "c_muted_atall", "group", 1, "u_b", "@all announcement", at_me=False, at_all=True))
        self.c.on_message(_message("m_bot_1", "c_app", "bot", 1, "u_bot", "CI green", sender_type="bot"))

        doc_feed_push = {
            "status": 1,
            "docFeed": {"id": "df_9", "token": "doxcnLiveDoc9", "title": "Release Doc", "url": "https://example.feishu.cn/docx/doxcnLiveDoc9"},
            "docMessages": {
                "dm_9": {
                    "id": "dm_9", "type": 2, "docFeedId": "df_9", "fromId": "u_b",
                    "createTime": int(now), "isAtMe": True, "content": "Please sign off",
                    "extra": json.dumps({"comment_id": "cmt_9", "reply_id": "rep_9", "sender_name": "Bob"}),
                }
            },
        }

        # Default disabled: DOC feed push does nothing.
        self.assertFalse(self.c.doc_mention_monitor_enabled)
        self.c._on_doc_feed(doc_feed_push)
        things_off = {t["thread"]: t for t in self.c.inbox_collect({})["things"]}
        self.assertNotIn("doc:doxcnLiveDoc9:cmt_9", things_off)
        # Muted group behavior with monitor off: muted plain and @all (without @me) stay suppressed, muted @me passes.
        self.assertIn("c_dm", things_off)
        self.assertIn("c_app", things_off)
        self.assertIn("c_muted_atme", things_off)
        self.assertEqual(things_off["c_muted_atme"]["kind"], "mention")
        self.assertNotIn("c_muted_plain", things_off)
        self.assertNotIn("c_muted_atall", things_off)

        # Enable monitor: DOC feed push is captured, deduplicated, and appears in inbox with zero impact on chats.
        self.c.doc_mention_monitor_enabled = True
        self.c.doc_mention_owner_open_id = "ou_owner_test"
        self.c._on_doc_feed(doc_feed_push)
        # Duplicate live push is ignored.
        self.c._on_doc_feed(doc_feed_push)

        # Doc feed card must never pollute the chats table.
        self.assertIsNone(self.store.chat("df_9"))
        self.assertIsNone(self.store.chat("doxcnLiveDoc9"))

        things_on = {t["thread"]: t for t in self.c.inbox_collect({})["things"]}
        self.assertIn("doc:doxcnLiveDoc9:cmt_9", things_on)
        doc_thing = things_on["doc:doxcnLiveDoc9:cmt_9"]
        self.assertEqual(doc_thing["kind"], "mention")
        self.assertFalse(doc_thing["can_reply"])
        self.assertIn("Release Doc", doc_thing["title"])
        self.assertIn("https://example.feishu.cn/docx/doxcnLiveDoc9", doc_thing["context"])
        self.assertEqual(doc_thing["extra"]["rule_tier"], "action")

        # All existing chat/bot/muted-group results remain identical.
        self.assertIn("c_dm", things_on)
        self.assertIn("c_app", things_on)
        self.assertIn("c_muted_atme", things_on)
        self.assertNotIn("c_muted_plain", things_on)
        self.assertNotIn("c_muted_atall", things_on)

        # Incremental scan_doc_mentions sees the same (doxcnLiveDoc9, cmt_9, rep_9) via comment API -> deduplicated.
        scan_res = self.c.scan_doc_mentions(
            docs=[{"token": "doxcnLiveDoc9", "title": "Release Doc", "url": "https://example.feishu.cn/docx/doxcnLiveDoc9"}],
            list_comments=lambda _: {
                "items": [{
                    "comment_id": "cmt_9",
                    "user_id": "ou_bob",
                    "create_time": int(now),
                    "reply_list": {
                        "replies": [{
                            "reply_id": "rep_9",
                            "user_id": "ou_bob",
                            "create_time": int(now),
                            "content": {
                                "elements": [
                                    {"type": "person", "person": {"user_id": "ou_owner_test"}},
                                    {"type": "text_run", "text_run": {"text": " Please sign off"}},
                                ]
                            },
                        }]
                    },
                }]
            },
            now=now + 10,
        )
        self.assertFalse(scan_res["changed"])
        self.assertEqual(scan_res["skipped_duplicates"], 1)

    def test_real_backend_ws_cmd_14004_and_feed_cards_doc_mentions(self):
        backend = RealBackend(os.path.join(os.path.dirname(__file__), ".."), "", "test")
        backend._client = mock.Mock()
        backend._auth = mock.Mock(user_id="9001")
        backend._lark = mock.Mock(AuthExpired=type("AuthExpired", (Exception,), {}))

        # feed_cards extracts DOC=3 doc_mentions alongside ordinary chats.
        backend._client.api.side_effect = [
            {
                "cards": [
                    {"id": "10", "type": 1, "feedType": 1, "status": 1, "updateTimeMs": 1700000000000},
                    {"id": "df_77", "type": 3, "feedType": 1, "status": 1, "updateTimeMs": 1700000005000},
                ],
                "chats": {"10": {"id": "10", "name": "DM", "type": 1, "isRemind": True, "lastMessagePosition": 3, "readPosition": 2}},
                "docFeeds": {"df_77": {"id": "df_77", "token": "doxcnFeed77", "title": "Design Doc", "type": 8}},
                "docMessages": {"dm_77": {"id": "dm_77", "type": 1, "docFeedId": "df_77", "fromId": "7002", "isAtMe": True, "content": "Review needed"}},
                "nextCursor": 0,
            },
        ]
        res = backend.feed_cards(limit=50, include_done=False, include_box=False)
        self.assertEqual([c["id"] for c in res["chats"]], ["10"])
        self.assertEqual([e["dedup_key"] for e in res["doc_mentions"]], ["doxcnFeed77:doc_msg:dm_77"])

        # WebSocket cmd=14004 PushDocFeedRequest dispatches cleanly to on_doc_feed without touching received().
        class _FakeFrame:
            payloadEncoding = ""
            payloadType = ""
            payload = b"pkt"

            def ParseFromString(self, _raw):
                return None

        class _FakePacket:
            sid = "sid_doc_1"
            cmd = 14004
            payload = b"doc_push"

            def ParseFromString(self, _raw):
                return None

        class _FakePushDocFeedRequest:
            status = 1
            docFeed = types.SimpleNamespace(
                id="df_88", title="Live Doc", type=8, url="https://example.feishu.cn/docx/doxcnLive88",
                token="doxcnLive88", strType="docx", updateTime=1700003000,
            )
            docMessages = {
                "dm_88": types.SimpleNamespace(
                    id="dm_88", type=2, createTime=1700003000, updateTime=1700003000,
                    content="Check line 12", docFeedId="df_88", fromId="7002",
                    isAtMe=True, extra='{"comment_id":"c88","reply_id":"r88"}',
                )
            }

            def ParseFromString(self, _raw):
                return None

        P = types.SimpleNamespace(Frame=_FakeFrame, Packet=_FakePacket)
        L = types.SimpleNamespace(docs=types.SimpleNamespace(PushDocFeedRequest=_FakePushDocFeedRequest))

        ws_client = mock.Mock()
        ws_client.send_ack = mock.AsyncMock()
        chat_received = []
        doc_received = []

        async def _on_chat(m):
            chat_received.append(m)

        async def _on_doc(p):
            doc_received.append(p)

        asyncio.run(backend._handle_ws_raw(b"raw", object(), ws_client, _on_chat, P, L, on_doc_feed=_on_doc))
        ws_client.send_ack.assert_awaited_once()
        self.assertEqual(chat_received, [])
        self.assertEqual(len(doc_received), 1)
        extracted = doc_mentions.extract_doc_feed_mentions(doc_received[0], owner_ids=("9001",))
        self.assertEqual([e["dedup_key"] for e in extracted], ["doxcnLive88:c88:r88"])

    def test_plugin_initialize_wires_doc_mention_settings(self):
        with tempfile.TemporaryDirectory() as d:
            with open(os.path.join(main.ROOT, "persona-extension.json"), encoding="utf-8") as f:
                manifest = json.load(f)
            plugin = main.Plugin(manifest, lambda _dir, _region: FixtureBackend())
            plugin.peer = _FakeHub()
            plugin.initialize({
                "protocol": main.PROTOCOL,
                "extension": {"data_dir": d},
                "config": {
                    "doc_mention_monitor_enabled": True,
                    "doc_mention_owner_open_id": "ou_owner_cfg",
                    "doc_mention_overlap_seconds": 600,
                },
            })
            self.addCleanup(plugin.connector.close)
            self.assertTrue(plugin.connector.doc_mention_monitor_enabled)
            self.assertEqual(plugin.connector.doc_mention_owner_open_id, "ou_owner_cfg")
            self.assertEqual(plugin.connector.doc_mention_overlap_seconds, 600)


if __name__ == "__main__":
    unittest.main()
