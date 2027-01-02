"""Behavioral revert-to-red tests for LarkX WS health observability & deduplicated alerting:
- Prolonged WS disconnect (grace window, sustained transition, clean reset on recovery).
- Silent WS stall (breaks stuck socket, cancels heartbeat, surfaces timeout, clears on frame).
- Sustained HTTP 429 rate-limit tracking across interleaved 30s status polls (W2-R1-08 Counterexample A)
  and isolation from unrelated HTTP 200 backend calls (W2-R1-08 Counterexample B).
- Single transient 429 expiration/recovery without false escalation (W2-R1-09).
- Auth/session expiry surfacing reconnect sync_health without leaking sensitive details.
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

from test_connector import Backend, Hub, message  # noqa: E402
from test_ws_receive import LifecycleClient, _backend, _fake_modules  # noqa: E402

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


class LarkXWSHealthAlertsTest(unittest.TestCase):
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

        class _Client:
            def api(self, req_name, payload):
                if calls["fail"]:
                    raise _RateLimit429()
                return {"messages": {}}

        backend._client = _Client()
        with self.assertRaises(RateLimitedError):
            backend._api_call("messages.PullMessagesByPositionsRequest", {})
        h1 = backend.connection_health()
        self.assertEqual(h1["state"], "rate_limited")
        self.assertEqual(h1["code"], "rate_limited")
        self.assertFalse(h1["sustained"])

        # Sustained 429 past grace window becomes sustained=True.
        self.clock.advance(getattr(real, "RATE_LIMIT_GRACE_SECONDS", 120) + 5)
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

        # Healthy call on the same affected API clears rate-limit state cleanly.
        calls["fail"] = False
        backend._api_call("messages.PullMessagesByPositionsRequest", {})
        self.assertEqual(backend.connection_health()["state"], "healthy")
        self.assertEqual(c.status({})["sync_health"][0]["state"], "healthy")

    def test_interleaved_30s_polls_do_not_clear_repeated_sid_429_history(self):
        """W2-R1-08 Counterexample A: under 30s production status polling with 5s Retry-After windows
        and continuing WS frames, repeated SID 429s at 0s, 60s, 120s must reach sustained=True."""
        modules, _, L = _fake_modules()
        backend = _backend()
        backend._now = self.clock.time
        backend._note_ws_connected()
        backend._note_ws_frame()

        c, _ = self._new_connector()
        c.backend = backend

        class _RateLimit5s(Exception):
            def __init__(self):
                super().__init__("HTTP 429 rate limit")
                self.response = types.SimpleNamespace(status_code=429, headers={"Retry-After": "5"})

        fail_sid = {"on": True}

        class _PullClient:
            def api(self, req_name, payload):
                if req_name == "improto.PullPacketsBySidsRequest" and fail_sid["on"]:
                    raise _RateLimit5s()
                return {"packets": {}, "messages": {}}

        client = _PullClient()
        sid_payload = b"\x0a\x06s_rl_1"  # field 1 string "s_rl_1"
        t0 = self.clock.now

        async def run_timeline():
            # t=0s: first SID 429 with 5s retry window.
            await backend._handle_push_sid(sid_payload, client, lambda m: asyncio.sleep(0), L)

            # t=15s & t=45s: interleaved 30s status polls + live WS frames after 5s window elapsed.
            # Must report healthy (no single-hit alert), yet MUST preserve episode history.
            self.clock.advance(15)
            backend._note_ws_frame()
            self.assertEqual(c.status({})["sync_health"][0]["state"], "healthy")

            self.clock.advance(30)  # t=45s
            backend._note_ws_frame()
            self.assertEqual(c.status({})["sync_health"][0]["state"], "healthy")

            # t=60s: second SID 429 (same episode since t0).
            self.clock.advance(15)  # t=60s
            await backend._handle_push_sid(sid_payload, client, lambda m: asyncio.sleep(0), L)

            # t=75s & t=105s: interleaved 30s polls -> rate_limited but still under 120s grace.
            self.clock.advance(15)  # t=75s
            backend._note_ws_frame()
            h75 = backend.connection_health()
            self.assertEqual(h75["state"], "rate_limited")
            self.assertFalse(h75["sustained"])
            self.assertEqual(h75["failure_since"], t0)
            self.assertEqual(h75["failures"], 2)

            self.clock.advance(30)  # t=105s
            backend._note_ws_frame()
            h105 = backend.connection_health()
            self.assertEqual(h105["state"], "rate_limited")
            self.assertFalse(h105["sustained"])

            # t=120s: third SID 429 -> spans >= 120s grace from t0.
            self.clock.advance(15)  # t=120s
            await backend._handle_push_sid(sid_payload, client, lambda m: asyncio.sleep(0), L)

            # t=135s: next 30s poll (after 5s retry window elapsed!) must surface sustained=True.
            self.clock.advance(15)  # t=135s
            backend._note_ws_frame()
            h135 = backend.connection_health()
            self.assertEqual(h135["state"], "rate_limited")
            self.assertEqual(h135["code"], "rate_limited")
            self.assertTrue(h135["sustained"])
            self.assertEqual(h135["failure_since"], t0)
            self.assertEqual(h135["failures"], 3)

            sh135 = c.status({})["sync_health"][0]
            self.assertEqual(sh135["state"], "partial_failure")
            self.assertEqual(sh135["code"], "rate_limited")
            self.assertTrue(sh135.get("sustained"))

            # t=165s: still sustained on subsequent poll until recovery.
            self.clock.advance(30)
            backend._note_ws_frame()
            self.assertTrue(c.status({})["sync_health"][0].get("sustained"))

            # t=180s: SID pull recovers -> immediately healthy.
            self.clock.advance(15)
            fail_sid["on"] = False
            await backend._handle_push_sid(sid_payload, client, lambda m: asyncio.sleep(0), L)
            self.assertEqual(backend.connection_health()["state"], "healthy")
            self.assertEqual(c.status({})["sync_health"][0]["state"], "healthy")

        with mock.patch.dict(sys.modules, modules), contextlib.redirect_stderr(io.StringIO()):
            asyncio.run(run_timeline())

    def test_unrelated_backend_200_does_not_clear_active_429_until_affected_op_recovers(self):
        """W2-R1-08 Counterexample B: unrelated HTTP 200 backend calls must NOT clear active 429
        tracking on SID/batch-copy/feed fetches; only recovery of the affected operation clears it."""
        modules, _, L = _fake_modules()
        backend = _backend()
        backend._now = self.clock.time
        backend._note_ws_connected()
        backend._note_ws_frame()

        class _RateLimit5s(Exception):
            def __init__(self):
                super().__init__("HTTP 429 rate limit")
                self.response = types.SimpleNamespace(status_code=429, headers={"Retry-After": "5"})

        fail_ops = {"improto.PullPacketsBySidsRequest": True, "messages.PullMessagesByIdsRequest": True}

        class _Client:
            def api(self, req_name, payload):
                if fail_ops.get(req_name):
                    raise _RateLimit5s()
                return {"packets": {}, "messages": {}, "chats": {}}

        client = _Client()
        backend._client = client
        sid_payload = b"\x0a\x06s_rl_1"
        batch_payload = b"\x08\x63"  # field 1 varint message id 99

        async def run_isolation():
            # 1) SID pull gets 429 at t=0s, t=65s, t=125s with unrelated 200s in between.
            await backend._handle_push_sid(sid_payload, client, lambda m: asyncio.sleep(0), L)
            self.clock.advance(20)
            backend._api_call("chats.PullChatsByIdsRequest", {"chatIds": ["c1"]})
            backend._api_call("messages.PullMessagesByPositionsRequest", {"chatId": "c1"})
            backend._note_ws_frame()

            self.clock.advance(45)  # t=65s
            await backend._handle_push_sid(sid_payload, client, lambda m: asyncio.sleep(0), L)
            self.clock.advance(20)  # t=85s
            backend._api_call("chats.PullChatsByIdsRequest", {"chatIds": ["c2"]})
            h85 = backend.connection_health()
            self.assertEqual(h85["state"], "rate_limited")
            self.assertEqual(h85["failures"], 2)

            self.clock.advance(40)  # t=125s
            await backend._handle_push_sid(sid_payload, client, lambda m: asyncio.sleep(0), L)
            self.clock.advance(10)  # t=135s
            # Unrelated 200 AFTER sustained=True must STILL not clear SID throttling.
            backend._api_call("chats.PullChatsByIdsRequest", {"chatIds": ["c3"]})
            h135 = backend.connection_health()
            self.assertEqual(h135["state"], "rate_limited")
            self.assertTrue(h135["sustained"])

            # Recovery of SID pull itself clears it immediately.
            fail_ops["improto.PullPacketsBySidsRequest"] = False
            await backend._handle_push_sid(sid_payload, client, lambda m: asyncio.sleep(0), L)
            self.assertEqual(backend.connection_health()["state"], "healthy")

            # 2) Batch-copy pull gets 429 across interleaved polls despite unrelated 200s.
            await backend._handle_batch_copy(batch_payload, client, lambda m: asyncio.sleep(0), L)
            self.clock.advance(30)
            backend._api_call("chats.PullChatsByIdsRequest", {"chatIds": ["c4"]})
            self.assertEqual(backend.connection_health()["state"], "healthy")  # single hit preserved, not alerted
            self.clock.advance(100)  # +130s from first batch_copy hit
            await backend._handle_batch_copy(batch_payload, client, lambda m: asyncio.sleep(0), L)
            self.clock.advance(15)
            backend._api_call("chats.PullChatsByIdsRequest", {"chatIds": ["c5"]})
            hb = backend.connection_health()
            self.assertEqual(hb["state"], "rate_limited")
            self.assertTrue(hb["sustained"])

            # Recovery of batch-copy pull clears it.
            fail_ops["messages.PullMessagesByIdsRequest"] = False
            await backend._handle_batch_copy(batch_payload, client, lambda m: asyncio.sleep(0), L)
            self.assertEqual(backend.connection_health()["state"], "healthy")

        with mock.patch.dict(sys.modules, modules), contextlib.redirect_stderr(io.StringIO()):
            asyncio.run(run_isolation())

        # 3) Connector-level scopes are also isolated: feed_cards recovery never clears active reactions 429.
        c, _ = self._new_connector()
        c.record_rate_limit(5000, scope="reactions")
        self.clock.advance(30)
        c.clear_rate_limit(scope="feed_cards")
        self.clock.advance(100)
        c.record_rate_limit(5000, scope="reactions")
        c.clear_rate_limit(scope="feed_cards")
        sh = c.status({})["sync_health"][0]
        self.assertEqual(sh["state"], "partial_failure")
        self.assertEqual(sh["code"], "rate_limited")
        self.assertTrue(sh.get("sustained"))
        c.clear_rate_limit(scope="reactions")
        self.assertEqual(c.status({})["sync_health"][0]["state"], "healthy")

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

            # Retry succeeds at T+35s -> clears rate_limit cleanly.
            fail["on"] = False
            self.clock.advance(35)
            c.inbox_collect({})
            self.assertEqual(c.status({})["sync_health"][0]["state"], "healthy")

            # Advance past 120s -> must stay healthy (no delayed false alert).
            self.clock.advance(120)
            self.assertEqual(c.status({})["sync_health"][0]["state"], "healthy")

        # Also verify a single un-retried 429 with 5s Retry-After reports healthy once its retry window ends
        # and expires cleanly without ever flipping sustained=True.
        c.record_rate_limit(5000, scope="reactions")
        self.assertFalse(c.status({})["sync_health"][0].get("sustained", False))
        self.clock.advance(130)
        sh_mid = c.status({})["sync_health"][0]
        self.assertEqual(sh_mid["state"], "healthy")
        self.assertFalse(sh_mid.get("sustained", False))
        self.clock.advance(200)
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
