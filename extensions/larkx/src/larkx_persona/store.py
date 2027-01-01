"""What the program has seen, in SQLite in the plugin's data directory: status and inbox.collect answer from here (apart
from the bounded mute and reaction refreshes), and the archive's cursor is a row number."""
import heapq
import json
import os
import sqlite3
import threading
import time

MIGRATION_GAP_WINDOW = 50
GAP_MISS_LIMIT = 3

SCHEMA = """
CREATE TABLE IF NOT EXISTS chats (
  id TEXT PRIMARY KEY, name TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT 'group', last_at REAL NOT NULL DEFAULT 0,
  mute TEXT NOT NULL DEFAULT 'unknown', checked_at REAL NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS messages (
  seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, chat TEXT NOT NULL, position INTEGER NOT NULL DEFAULT 0,
  sender TEXT NOT NULL DEFAULT '', sender_name TEXT NOT NULL DEFAULT '', mine INTEGER NOT NULL DEFAULT 0,
  type TEXT NOT NULL DEFAULT '', text TEXT NOT NULL DEFAULT '', at REAL NOT NULL DEFAULT 0,
  root TEXT NOT NULL DEFAULT '', parent TEXT NOT NULL DEFAULT '', at_me INTEGER NOT NULL DEFAULT 0,
  media TEXT NOT NULL DEFAULT '[]', mentions TEXT NOT NULL DEFAULT '[]', markdown TEXT NOT NULL DEFAULT '',
  in_topic INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS messages_chat ON messages (chat, position);
CREATE INDEX IF NOT EXISTS messages_topic ON messages (chat, root) WHERE root NOT IN ('', '0');
CREATE TABLE IF NOT EXISTS names (id TEXT PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS sends (key TEXT PRIMARY KEY, result TEXT, account TEXT, owner TEXT);
CREATE TABLE IF NOT EXISTS guest_requests (
  id TEXT PRIMARY KEY, chat TEXT NOT NULL, sender TEXT NOT NULL, claimed INTEGER NOT NULL DEFAULT 0,
  created_at REAL NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS trusted_requests (
  id TEXT PRIMARY KEY, chat TEXT NOT NULL, sender TEXT NOT NULL, scope TEXT NOT NULL DEFAULT '',
  trigger TEXT NOT NULL DEFAULT '', created_at REAL NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS command_threads (
  command_group TEXT NOT NULL, chat TEXT NOT NULL, thread TEXT NOT NULL, created_at REAL NOT NULL,
  PRIMARY KEY (command_group, chat));
CREATE TABLE IF NOT EXISTS reactions (
  id TEXT PRIMARY KEY, mine TEXT NOT NULL DEFAULT '[]', checked_at REAL NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS sync_gaps (
  chat TEXT NOT NULL, start_pos INTEGER NOT NULL, end_pos INTEGER NOT NULL,
  PRIMARY KEY (chat, start_pos, end_pos));
CREATE TABLE IF NOT EXISTS sync_gap_misses (
  chat TEXT NOT NULL, position INTEGER NOT NULL, misses INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (chat, position));
"""


_UPSERT_FEED_CHAT_SQL = """
INSERT INTO chats (id, name, kind, kind_unknown, last_at, mute, checked_at, bot, topic, collapsed, done,
                   unread, read_position, last_position, estimate)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
  name = CASE WHEN excluded.name != '' THEN excluded.name ELSE chats.name END,
  kind = CASE
    WHEN excluded.kind_unknown = 1 THEN chats.kind
    WHEN chats.kind IN ('bot', 'official', 'system') AND excluded.kind IN ('dm', 'group') THEN chats.kind
    WHEN chats.kind = 'dm' AND chats.kind_unknown = 0 AND excluded.kind = 'group' THEN chats.kind
    ELSE excluded.kind
  END,
  kind_unknown = CASE WHEN excluded.kind_unknown = 1 THEN chats.kind_unknown ELSE 0 END,
  last_at = MAX(chats.last_at, excluded.last_at),
  mute = CASE WHEN excluded.mute != 'unknown' THEN excluded.mute ELSE chats.mute END,
  checked_at = CASE WHEN excluded.mute != 'unknown' THEN excluded.checked_at ELSE chats.checked_at END,
  bot = excluded.bot,
  topic = MAX(chats.topic, excluded.topic),
  collapsed = CASE WHEN ? THEN excluded.collapsed ELSE chats.collapsed END,
  done = CASE WHEN ? THEN excluded.done ELSE chats.done END,
  unread = CASE WHEN ? THEN excluded.unread ELSE chats.unread END,
  read_position = MAX(chats.read_position, excluded.read_position),
  last_position = MAX(chats.last_position, excluded.last_position),
  estimate = MAX(chats.estimate, excluded.estimate),
  mention_edit_ack_at = CASE
    WHEN chats.mention_edit_at > chats.mention_edit_ack_at AND (
      excluded.read_position > chats.mention_edit_read_pos
      OR (? AND excluded.done = 1 AND excluded.last_at > chats.mention_edit_at)
    ) THEN MAX(chats.mention_edit_ack_at, ?)
    ELSE chats.mention_edit_ack_at
  END
"""

# Split the OR predicate into indexed arms so SQLite uses messages_topic (chat, root)
# and sqlite_autoindex_messages_1 (id) instead of scanning messages_chat, and order by
# timestamp + root-before-reply + monotonic seq so negative-position topic replies sort after their root.
_TOPIC_MESSAGES_SQL = """
SELECT * FROM (
    SELECT * FROM messages
    WHERE chat = ? AND root = ? AND root NOT IN ('', '0')
      AND (? = 1 OR (history_only = 0 AND recalled = 0 AND deleted = 0))
      AND (? = 0 OR position < ?)
    UNION ALL
    SELECT * FROM messages
    WHERE chat = ? AND id = ? AND root != ?
      AND (? = 1 OR (history_only = 0 AND recalled = 0 AND deleted = 0))
      AND (? = 0 OR position < ?)
)
ORDER BY at DESC, CASE WHEN id = ? THEN 0 ELSE 1 END DESC, seq DESC
LIMIT ?
"""


def _topo_order_tie_bucket(bucket):
    """Order one equal-timestamp oldest-first bucket so any root/parent precedes its descendants,
    preserving original (seq) order for unrelated ties."""
    by_id = {}
    for idx, m in enumerate(bucket):
        mid = str(m.get("id") or "").strip()
        if mid and mid not in by_id:
            by_id[mid] = idx
    k = len(bucket)
    deps = [set() for _ in range(k)]
    children = [[] for _ in range(k)]
    for idx, m in enumerate(bucket):
        mid = str(m.get("id") or "").strip()
        for ref_key in ("root", "parent"):
            ref = str(m.get(ref_key) or "").strip()
            if ref and ref not in ("0", mid) and ref in by_id:
                anc = by_id[ref]
                if anc != idx and anc not in deps[idx]:
                    deps[idx].add(anc)
                    children[anc].append(idx)
    if not any(deps):
        return list(bucket)
    indeg = [len(d) for d in deps]
    ready = [idx for idx in range(k) if indeg[idx] == 0]
    heapq.heapify(ready)
    ordered = []
    picked = [False] * k
    while ready:
        cur = heapq.heappop(ready)
        picked[cur] = True
        ordered.append(bucket[cur])
        for ch in children[cur]:
            indeg[ch] -= 1
            if indeg[ch] == 0:
                heapq.heappush(ready, ch)
    if len(ordered) < k:
        for idx in range(k):
            if not picked[idx]:
                ordered.append(bucket[idx])
    return ordered


def _order_same_timestamp_causally(rows):
    """Within each equal-timestamp run of oldest-first message rows, enforce parent/root-before-descendant order."""
    if len(rows) < 2:
        return rows
    out = []
    i = 0
    n = len(rows)
    while i < n:
        j = i + 1
        at_val = rows[i].get("at")
        while j < n and rows[j].get("at") == at_val:
            j += 1
        if j - i == 1:
            out.append(rows[i])
        else:
            out.extend(_topo_order_tie_bucket(rows[i:j]))
        i = j
    return out


def _contiguous_intervals(positions):
    """Collapse a set/iterable of positive integers into sorted inclusive (lo, hi) ranges."""
    ordered = sorted({int(p) for p in positions if int(p) > 0})
    if not ordered:
        return []
    out = [[ordered[0], ordered[0]]]
    for p in ordered[1:]:
        if p == out[-1][1] + 1:
            out[-1][1] = p
        else:
            out.append([p, p])
    return [(lo, hi) for lo, hi in out]


def _feed_chat_params(item, checked_at):
    if not isinstance(item, dict):
        return None
    cid = str(item.get("id") or "").strip()
    if not cid:
        return None
    name = str(item.get("name") or "").strip()
    raw_kind = item.get("kind")
    kind_unknown = bool(item.get("kind_unknown")) or not raw_kind
    kind = raw_kind or "group"
    if kind not in ("dm", "group", "bot", "official", "system"):
        kind = "group"
        kind_unknown = True
    mute = item.get("mute") or "unknown"
    if mute not in ("muted", "normal", "unknown"):
        mute = "unknown"
    last_at = float(item.get("last_at") or 0)
    bot = 1 if item.get("bot") else 0
    topic = 1 if item.get("topic") else 0
    has_collapsed = "collapsed" in item
    collapsed = 1 if item.get("collapsed") else 0
    has_done = "done" in item
    done = 1 if item.get("done") else 0
    has_unread = "unread" in item
    unread = max(0, int(item.get("unread") or 0))
    read_pos = max(0, int(item.get("read_position") or 0))
    last_pos = max(0, int(item.get("last_position") or 0))
    estimate = max(0, int(item.get("estimate") or last_pos))
    return (
        cid, name, kind, 1 if kind_unknown else 0, last_at, mute, float(checked_at) if mute != "unknown" else 0.0,
        bot, topic, collapsed, done, unread, read_pos, last_pos, estimate,
        1 if has_collapsed else 0, 1 if has_done else 0, 1 if has_unread else 0,
        1 if has_done else 0, float(checked_at),
    )


class Store:
    def __init__(self, path):
        fd = os.open(path, os.O_CREAT | os.O_RDWR, 0o600)
        os.close(fd)
        self._lock = threading.Lock()
        self._db = sqlite3.connect(path, check_same_thread=False)
        self._db.row_factory = sqlite3.Row
        self._db.execute("PRAGMA secure_delete = ON")
        self._db.executescript(SCHEMA)
        columns = {r["name"] for r in self._db.execute("PRAGMA table_info(sends)")}
        if "account" not in columns:
            self._db.execute("ALTER TABLE sends ADD COLUMN account TEXT")
        if "owner" not in columns:
            self._db.execute("ALTER TABLE sends ADD COLUMN owner TEXT")
        # Databases from before self-mentions have no mention metadata column. Keep those messages inert.
        columns = {r["name"] for r in self._db.execute("PRAGMA table_info(messages)")}
        if "mentions" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN mentions TEXT NOT NULL DEFAULT '[]'")
        # Older messages have no verified safe Markdown representation and keep their original plain-text display.
        if "markdown" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN markdown TEXT NOT NULL DEFAULT ''")
        # Older messages have no explicit thread-membership signal; treat them as non-topic unless normalized with one.
        if "in_topic" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN in_topic INTEGER NOT NULL DEFAULT 0")
        if "history_only" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN history_only INTEGER NOT NULL DEFAULT 0")
        if "at_all" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN at_all INTEGER NOT NULL DEFAULT 0")
        if "sender_type" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN sender_type TEXT NOT NULL DEFAULT ''")
        if "recalled" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN recalled INTEGER NOT NULL DEFAULT 0")
        if "deleted" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN deleted INTEGER NOT NULL DEFAULT 0")
        if "edited" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN edited INTEGER NOT NULL DEFAULT 0")
        if "edited_at" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN edited_at REAL NOT NULL DEFAULT 0")
        if "mention_added_at" not in columns:
            self._db.execute("ALTER TABLE messages ADD COLUMN mention_added_at REAL NOT NULL DEFAULT 0")
        # Legacy databases may hold recalled/deleted rows with stale mention metadata; scrub them once on open.
        self._db.execute(
            "UPDATE messages SET at_me = 0, at_all = 0, mentions = '[]', mention_added_at = 0"
            " WHERE (recalled = 1 OR deleted = 1)"
            " AND (at_me != 0 OR at_all != 0 OR mentions != '[]' OR mention_added_at != 0)"
        )
        # Older chats have no verified mute or feed state. Keep their existing inbox behavior until a refresh succeeds.
        columns = {r["name"] for r in self._db.execute("PRAGMA table_info(chats)")}
        if "mute" not in columns:
            self._db.execute("ALTER TABLE chats ADD COLUMN mute TEXT NOT NULL DEFAULT 'unknown'")
        if "checked_at" not in columns:
            self._db.execute("ALTER TABLE chats ADD COLUMN checked_at REAL NOT NULL DEFAULT 0")
        for col, ddl in (
            ("bot", "INTEGER NOT NULL DEFAULT 0"),
            ("topic", "INTEGER NOT NULL DEFAULT 0"),
            ("collapsed", "INTEGER NOT NULL DEFAULT 0"),
            ("done", "INTEGER NOT NULL DEFAULT 0"),
            ("unread", "INTEGER NOT NULL DEFAULT 0"),
            ("read_position", "INTEGER NOT NULL DEFAULT 0"),
            ("last_position", "INTEGER NOT NULL DEFAULT 0"),
            ("estimate", "INTEGER NOT NULL DEFAULT 0"),
            ("kind_unknown", "INTEGER NOT NULL DEFAULT 0"),
            ("mention_edit_at", "REAL NOT NULL DEFAULT 0"),
            ("mention_edit_read_pos", "INTEGER NOT NULL DEFAULT 0"),
            ("mention_edit_ack_at", "REAL NOT NULL DEFAULT 0"),
        ):
            if col not in columns:
                self._db.execute("ALTER TABLE chats ADD COLUMN %s %s" % (col, ddl))
        if "sync_position" not in columns:
            self._db.execute("ALTER TABLE chats ADD COLUMN sync_position INTEGER NOT NULL DEFAULT 0")
            # Derive a conservative contiguous watermark from retained positive non-history positions and
            # reconstruct any recent missing intervals into sync_gaps so pre-existing gaps are not skipped.
            rows = self._db.execute(
                "SELECT chat, position FROM messages WHERE history_only = 0 AND position > 0"
                " GROUP BY chat, position ORDER BY chat, position ASC"
            ).fetchall()
            by_chat = {}
            for r in rows:
                by_chat.setdefault(r["chat"], []).append(int(r["position"]))
            for chat_id, positions in by_chat.items():
                max_pos = positions[-1]
                window_lo = max(1, max_pos - MIGRATION_GAP_WINDOW + 1)
                recent = [p for p in positions if p >= window_lo]
                prev_before = 0
                for p in positions:
                    if p < window_lo:
                        prev_before = p
                    else:
                        break
                gaps = []
                if prev_before > 0 and recent and recent[0] > prev_before + 1:
                    gaps.append((max(prev_before + 1, window_lo), recent[0] - 1))
                for a, b in zip(recent, recent[1:]):
                    if b > a + 1:
                        gaps.append((a + 1, b - 1))
                if gaps:
                    sync_pos = gaps[0][0] - 1
                    for lo, hi in gaps:
                        self._add_sync_gap_locked(chat_id, lo, hi)
                else:
                    sync_pos = max_pos
                self._db.execute("UPDATE chats SET sync_position = ? WHERE id = ?", (sync_pos, chat_id))
        # 0.1 named a direct chat it saw only through the user's own messages 私聊 ("direct chat") for good.
        self._db.execute("UPDATE chats SET name = '' WHERE kind = 'dm' AND name = '私聊'")
        self._db.commit()

    def close(self):
        with self._lock:
            self._db.close()

    def _all(self, sql, *args):
        with self._lock:
            return [dict(r) for r in self._db.execute(sql, args).fetchall()]

    def _one(self, sql, *args):
        rows = self._all(sql, *args)
        return rows[0] if rows else None

    def _do(self, sql, *args):
        with self._lock:
            cur = self._db.execute(sql, args)
            self._db.commit()
            return cur.rowcount

    def add_message(self, m, sender_name, mine, *, history_only=False, preview=False, from_history_sync=False):
        """Keeps a message once; True when it is new (or promoted once from history_only to live/synced). If an
        existing message is later edited or recalled/deleted, persists that state in place (preserving monotonic seq)
        while still returning False.

        For positive non-history positions, maintains the chat's contiguous sync_position watermark and durable
        sync_gaps so an out-of-order feed preview or live push can never advance the watermark over missing messages."""
        return self.upsert_message(
            m, sender_name, mine,
            history_only=history_only, preview=preview, from_history_sync=from_history_sync,
        )["inserted"]

    def upsert_message(self, m, sender_name, mine, *, history_only=False, preview=False, from_history_sync=False):
        """Insert or update a message while preserving monotonic seq for already-live rows.

        Returns a dict:
          - inserted: True when newly inserted or promoted once from history_only=1 to history_only=0
          - updated: True when an existing row's content, mention metadata, edit marker, or recall/delete state changed
          - recalled: True when an existing row newly transitioned to recalled or deleted
          - added_at_me: True when an edit transitioned an existing non-recalled row from at_me=0 to at_me=1
        """
        recalled = 1 if m.get("recalled") else 0
        deleted = 1 if m.get("deleted") else 0
        gone = bool(recalled or deleted)
        pos = int(m.get("position") or 0)
        chat = m["chat"]
        text = m.get("text") or ""
        markdown = m.get("markdown") or ""
        at_me = 0 if gone else (1 if m.get("at_me") else 0)
        at_all = 0 if gone else (1 if m.get("at_all") else 0)
        media_json = json.dumps(m.get("media") or [], ensure_ascii=False)
        mentions_json = "[]" if gone else json.dumps(m.get("mentions") or [], ensure_ascii=False)
        edited = 1 if m.get("edited") else 0
        edited_at = float(m.get("edited_at") or m.get("updated_at") or 0)
        params = (
            m["id"], chat, pos, m.get("sender") or "", sender_name, 1 if mine else 0,
            m.get("type") or "", text, m.get("at") or 0, m.get("root") or "", m.get("parent") or "",
            at_me, at_all, m.get("sender_type") or "",
            recalled, deleted, media_json, mentions_json, markdown,
            1 if m.get("in_topic") else 0, int(history_only), edited, edited_at, 0.0,
        )
        outcome = {"inserted": False, "updated": False, "recalled": False, "added_at_me": False}
        with self._lock:
            prev_max = 0
            if not history_only and pos > 0:
                row = self._db.execute(
                    "SELECT MAX(position) AS p FROM messages WHERE history_only = 0 AND chat = ? AND position > 0",
                    (chat,),
                ).fetchone()
                prev_max = int((row["p"] if row else 0) or 0)
            cur = self._db.execute(
                "INSERT OR IGNORE INTO messages (id, chat, position, sender, sender_name, mine, type, text, at, root, parent,"
                " at_me, at_all, sender_type, recalled, deleted, media, mentions, markdown, in_topic, history_only,"
                " edited, edited_at, mention_added_at)"
                " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
                params,
            )
            inserted = cur.rowcount > 0
            if inserted:
                outcome["inserted"] = True
            else:
                existing = self._db.execute(
                    "SELECT history_only, text, markdown, mentions, media, at_me, at_all, recalled, deleted,"
                    " edited, edited_at, mention_added_at FROM messages WHERE id = ?",
                    (m["id"],),
                ).fetchone()
                if existing is not None:
                    ex_history = int(existing["history_only"] or 0)
                    ex_recalled = int(existing["recalled"] or 0)
                    ex_deleted = int(existing["deleted"] or 0)
                    ex_gone = bool(ex_recalled or ex_deleted)
                    ex_at_me = int(existing["at_me"] or 0)
                    ex_at_all = int(existing["at_all"] or 0)
                    ex_edited = int(existing["edited"] or 0)
                    ex_edited_at = float(existing["edited_at"] or 0)
                    ex_mention_added_at = float(existing["mention_added_at"] or 0)
                    ex_text = existing["text"] or ""
                    ex_markdown = existing["markdown"] or ""
                    ex_mentions = existing["mentions"] or "[]"
                    ex_media = existing["media"] or "[]"

                    if not history_only and ex_history == 1:
                        # Promote an independently confirmed live/synced message out of history-only cache exactly once,
                        # assigning a fresh monotonic seq so archive cursor reads (seq > cursor) never miss it.
                        merged_recalled = max(recalled, ex_recalled)
                        merged_deleted = max(deleted, ex_deleted)
                        merged_gone = bool(merged_recalled or merged_deleted)
                        final_at_me = 0 if merged_gone else at_me
                        final_at_all = 0 if merged_gone else at_all
                        final_mentions = "[]" if merged_gone else mentions_json
                        content_changed = (
                            not merged_gone
                            and (text != ex_text or markdown != ex_markdown or final_mentions != ex_mentions
                                 or final_at_me != ex_at_me or final_at_all != ex_at_all)
                        )
                        final_edited = max(edited, ex_edited, 1 if content_changed else 0)
                        final_edited_at = max(edited_at, ex_edited_at)
                        if final_edited and final_edited_at <= 0:
                            final_edited_at = time.time()
                        promoted_params = (
                            params[:11]
                            + (final_at_me, final_at_all, params[13], merged_recalled, merged_deleted,
                               media_json, final_mentions, markdown, params[19], 0,
                               final_edited, final_edited_at, 0.0)
                        )
                        self._db.execute("DELETE FROM messages WHERE id = ? AND history_only = 1", (m["id"],))
                        self._db.execute(
                            "INSERT INTO messages (id, chat, position, sender, sender_name, mine, type, text, at, root, parent,"
                            " at_me, at_all, sender_type, recalled, deleted, media, mentions, markdown, in_topic, history_only,"
                            " edited, edited_at, mention_added_at)"
                            " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
                            promoted_params,
                        )
                        outcome["inserted"] = True
                        if not merged_gone and ex_at_me == 0 and final_at_me == 1 and content_changed:
                            outcome["added_at_me"] = True
                    elif gone:
                        # Recall / delete is terminal: persist state and strip mention/reply eligibility in place.
                        newly_recalled = (recalled > ex_recalled) or (deleted > ex_deleted)
                        needs_strip = ex_at_me != 0 or ex_at_all != 0 or ex_mentions != "[]" or ex_mention_added_at != 0
                        if newly_recalled or needs_strip:
                            self._db.execute(
                                "UPDATE messages SET recalled = MAX(recalled, ?), deleted = MAX(deleted, ?),"
                                " at_me = 0, at_all = 0, mentions = '[]', mention_added_at = 0 WHERE id = ?",
                                (recalled, deleted, m["id"]),
                            )
                            outcome["updated"] = True
                            outcome["recalled"] = newly_recalled or needs_strip
                    elif not ex_gone:
                        # Existing non-recalled message: apply genuine edits in place while preserving seq.
                        # Never let an unversioned preview or older edit overwrite a confirmed newer revision.
                        stale_edit = (
                            (edited_at > 0 and ex_edited_at > 0 and edited_at < ex_edited_at)
                            or (preview and (ex_edited == 1 or ex_edited_at > 0) and not edited and edited_at <= 0)
                            or (not edited and edited_at <= 0 and ex_edited_at > 0 and ex_at_me == 1 and at_me == 0)
                        )
                        if not stale_edit:
                            new_text = ex_text if (preview and not text) else text
                            same_text = new_text == ex_text
                            new_markdown = ex_markdown if (preview and not markdown and same_text) else markdown
                            new_mentions = ex_mentions if (preview and mentions_json == "[]" and same_text) else mentions_json
                            new_media = ex_media if (preview and not m.get("media")) else media_json
                            new_at_me = ex_at_me if (preview and not edited and ex_at_me == 1 and same_text) else at_me
                            new_at_all = ex_at_all if (preview and not edited and ex_at_all == 1 and same_text) else at_all
                            changed = (
                                new_text != ex_text
                                or new_markdown != ex_markdown
                                or new_mentions != ex_mentions
                                or new_media != ex_media
                                or new_at_me != ex_at_me
                                or new_at_all != ex_at_all
                                or (edited and not ex_edited)
                                or (edited_at > ex_edited_at)
                            )
                            if changed:
                                added_at_me = (ex_at_me == 0 and new_at_me == 1)
                                final_edited = 1
                                final_edited_at = max(edited_at, ex_edited_at)
                                if final_edited_at <= 0:
                                    final_edited_at = time.time()
                                if added_at_me:
                                    final_mention_added_at = final_edited_at
                                elif new_at_me == 0:
                                    final_mention_added_at = 0.0
                                else:
                                    final_mention_added_at = ex_mention_added_at
                                self._db.execute(
                                    "UPDATE messages SET text = ?, markdown = ?, mentions = ?, media = ?,"
                                    " at_me = ?, at_all = ?, edited = ?, edited_at = ?, mention_added_at = ?"
                                    " WHERE id = ?",
                                    (new_text, new_markdown, new_mentions, new_media,
                                     new_at_me, new_at_all, final_edited, final_edited_at, final_mention_added_at,
                                     m["id"]),
                                )
                                outcome["updated"] = True
                                outcome["added_at_me"] = added_at_me
                                if added_at_me:
                                    outcome["mention_added_at"] = final_mention_added_at
            if not history_only and pos > 0:
                self._db.execute("DELETE FROM sync_gap_misses WHERE chat = ? AND position = ?", (chat, pos))
                self._record_sync_locked(chat, pos, prev_max, preview=preview, from_history_sync=from_history_sync)
            self._db.commit()
            return outcome

    def _add_sync_gap_locked(self, chat, start_pos, end_pos):
        start_pos, end_pos = int(start_pos), int(end_pos)
        if start_pos <= 0 or end_pos < start_pos:
            return
        rows = self._db.execute(
            "SELECT start_pos, end_pos FROM sync_gaps WHERE chat = ? ORDER BY start_pos, end_pos",
            (chat,),
        ).fetchall()
        intervals = [(int(r["start_pos"]), int(r["end_pos"])) for r in rows]
        intervals.append((start_pos, end_pos))
        intervals.sort()
        merged = []
        for lo, hi in intervals:
            if merged and lo <= merged[-1][1] + 1:
                merged[-1] = (merged[-1][0], max(merged[-1][1], hi))
            else:
                merged.append((lo, hi))
        self._db.execute("DELETE FROM sync_gaps WHERE chat = ?", (chat,))
        self._db.executemany(
            "INSERT INTO sync_gaps (chat, start_pos, end_pos) VALUES (?, ?, ?)",
            [(chat, lo, hi) for lo, hi in merged],
        )

    def _remove_sync_range_locked(self, chat, lo, hi):
        lo, hi = int(lo), int(hi)
        if hi < lo:
            return
        rows = self._db.execute(
            "SELECT start_pos, end_pos FROM sync_gaps WHERE chat = ? ORDER BY start_pos, end_pos",
            (chat,),
        ).fetchall()
        if not rows:
            return
        kept = []
        for r in rows:
            s, e = int(r["start_pos"]), int(r["end_pos"])
            if e < lo or s > hi:
                kept.append((s, e))
                continue
            if s < lo:
                kept.append((s, lo - 1))
            if e > hi:
                kept.append((hi + 1, e))
        self._db.execute("DELETE FROM sync_gaps WHERE chat = ?", (chat,))
        if kept:
            self._db.executemany(
                "INSERT INTO sync_gaps (chat, start_pos, end_pos) VALUES (?, ?, ?)",
                [(chat, s, e) for s, e in kept],
            )

    def _advance_contiguous_sync_locked(self, chat, sync_pos):
        """Advance sync_pos across contiguous stored positive positions that are not blocked by an open sync gap."""
        rows = self._db.execute(
            "SELECT DISTINCT position FROM messages WHERE history_only = 0 AND chat = ? AND position > ?"
            " ORDER BY position ASC",
            (chat, sync_pos),
        ).fetchall()
        if not rows:
            return sync_pos
        gaps = [
            (int(r["start_pos"]), int(r["end_pos"]))
            for r in self._db.execute(
                "SELECT start_pos, end_pos FROM sync_gaps WHERE chat = ? ORDER BY start_pos, end_pos",
                (chat,),
            ).fetchall()
        ]
        first_gap = gaps[0][0] if gaps else None
        cur = sync_pos
        for r in rows:
            p = int(r["position"])
            if first_gap is not None and p >= first_gap:
                break
            if p == cur + 1:
                cur = p
            elif p > cur + 1:
                break
        return cur

    def _record_sync_locked(self, chat, pos, prev_max, *, preview=False, from_history_sync=False):
        row = self._db.execute("SELECT sync_position FROM chats WHERE id = ?", (chat,)).fetchone()
        if row is None:
            return
        sync_pos = int(row["sync_position"] or 0)
        if preview:
            # A feed preview message must never advance the contiguous sync watermark over missing messages.
            if sync_pos > 0 and pos > sync_pos + 1:
                gap_start = max(sync_pos, prev_max) + 1
                if pos > gap_start:
                    self._add_sync_gap_locked(chat, gap_start, pos - 1)
            elif sync_pos == 0 and prev_max > 0 and pos > prev_max + 1:
                self._add_sync_gap_locked(chat, prev_max + 1, pos - 1)
            return
        if from_history_sync:
            self._remove_sync_range_locked(chat, pos, pos)
            if sync_pos > 0 and pos == sync_pos + 1:
                new_sync = self._advance_contiguous_sync_locked(chat, pos)
                self._db.execute("UPDATE chats SET sync_position = ? WHERE id = ?", (new_sync, chat))
            return
        # Normal live / direct ingestion.
        if sync_pos == 0:
            has_gaps = self._db.execute("SELECT 1 FROM sync_gaps WHERE chat = ? LIMIT 1", (chat,)).fetchone() is not None
            if not has_gaps and (prev_max == 0 or pos == prev_max + 1):
                new_sync = self._advance_contiguous_sync_locked(chat, pos)
                self._db.execute("UPDATE chats SET sync_position = ? WHERE id = ?", (new_sync, chat))
            elif prev_max > 0 and pos > prev_max + 1:
                self._add_sync_gap_locked(chat, prev_max + 1, pos - 1)
            return
        if pos == sync_pos + 1:
            self._remove_sync_range_locked(chat, pos, pos)
            new_sync = self._advance_contiguous_sync_locked(chat, pos)
            self._db.execute("UPDATE chats SET sync_position = ? WHERE id = ?", (new_sync, chat))
        elif pos > sync_pos + 1:
            gap_start = max(sync_pos, prev_max) + 1
            if pos > gap_start:
                self._add_sync_gap_locked(chat, gap_start, pos - 1)
        else:
            self._remove_sync_range_locked(chat, pos, pos)

    def sync_position(self, chat):
        """Highest contiguous synced positive position for chat (0 if never contiguously synced)."""
        row = self._one("SELECT sync_position FROM chats WHERE id = ?", chat)
        return int((row or {}).get("sync_position") or 0)

    def sync_gaps(self, chat):
        """Persisted missing positive-position intervals [(start_pos, end_pos), ...] for chat."""
        rows = self._all("SELECT start_pos, end_pos FROM sync_gaps WHERE chat = ? ORDER BY start_pos, end_pos", chat)
        return [(int(r["start_pos"]), int(r["end_pos"])) for r in rows]

    def chats_with_sync_gaps(self):
        """Chat IDs that currently have persisted missing positive-position intervals."""
        rows = self._all("SELECT DISTINCT chat FROM sync_gaps ORDER BY chat")
        return [r["chat"] for r in rows]

    def add_sync_gap(self, chat, start_pos, end_pos):
        with self._lock:
            self._add_sync_gap_locked(chat, start_pos, end_pos)
            self._db.commit()

    def stored_positions_in_range(self, chat, lo, hi):
        """Positive positions already stored as non-history messages for chat in [lo, hi]."""
        rows = self._all(
            "SELECT DISTINCT position FROM messages WHERE history_only = 0 AND chat = ?"
            " AND position >= ? AND position <= ?",
            chat, int(lo), int(hi),
        )
        return {int(r["position"]) for r in rows}

    def mark_range_synced(self, chat, lo, hi, *, allow_cap_advance=False):
        """Record that every position in [lo, hi] is confirmed synced. Never clears gaps before lo."""
        lo, hi = int(lo), int(hi)
        if hi < lo or hi <= 0:
            return
        with self._lock:
            self._remove_sync_range_locked(chat, lo, hi)
            self._db.execute(
                "DELETE FROM sync_gap_misses WHERE chat = ? AND position >= ? AND position <= ?",
                (chat, lo, hi),
            )
            row = self._db.execute("SELECT sync_position FROM chats WHERE id = ?", (chat,)).fetchone()
            if row is not None:
                cur = int(row["sync_position"] or 0)
                gap_row = self._db.execute(
                    "SELECT start_pos FROM sync_gaps WHERE chat = ? ORDER BY start_pos ASC LIMIT 1",
                    (chat,),
                ).fetchone()
                first_gap = int(gap_row["start_pos"]) if gap_row else None
                if first_gap is None or first_gap > hi:
                    if cur == 0 or lo <= cur + 1 or allow_cap_advance:
                        new_sync = max(cur, hi)
                        new_sync = self._advance_contiguous_sync_locked(chat, new_sync)
                        self._db.execute("UPDATE chats SET sync_position = ? WHERE id = ?", (new_sync, chat))
            self._db.commit()

    def reconcile_sync_pull(self, chat, requested, *, window_lo=0, window_hi=0, miss_limit=GAP_MISS_LIMIT,
                            allow_cap_advance=False):
        """Verify actual stored coverage after a history() pull, keeping unreturned positions open in sync_gaps
        until stored or retired after miss_limit separate empty pulls, and advancing sync_position only across
        confirmed contiguous coverage with no earlier open gap."""
        req_set = sorted({int(p) for p in (requested or ()) if int(p) > 0})
        window_lo, window_hi = int(window_lo), int(window_hi)
        check_lo = min(req_set[0] if req_set else window_lo, window_lo if window_lo > 0 else (req_set[0] if req_set else 0))
        check_hi = max(req_set[-1] if req_set else window_hi, window_hi)
        if check_lo <= 0 or check_hi < check_lo:
            return []
        with self._lock:
            stored = {
                int(r["position"])
                for r in self._db.execute(
                    "SELECT DISTINCT position FROM messages WHERE history_only = 0 AND chat = ?"
                    " AND position >= ? AND position <= ?",
                    (chat, check_lo, check_hi),
                ).fetchall()
            }
            confirmed = set()
            if window_lo > 0 and window_hi >= window_lo:
                for p in stored:
                    if window_lo <= p <= window_hi:
                        confirmed.add(p)
            still_missing = []
            for p in req_set:
                if p in stored:
                    self._db.execute("DELETE FROM sync_gap_misses WHERE chat = ? AND position = ?", (chat, p))
                    confirmed.add(p)
                else:
                    row = self._db.execute(
                        "SELECT misses FROM sync_gap_misses WHERE chat = ? AND position = ?",
                        (chat, p),
                    ).fetchone()
                    misses = int(row["misses"] if row else 0) + 1
                    if misses >= int(miss_limit):
                        self._db.execute("DELETE FROM sync_gap_misses WHERE chat = ? AND position = ?", (chat, p))
                        confirmed.add(p)
                    else:
                        self._db.execute(
                            "INSERT INTO sync_gap_misses (chat, position, misses) VALUES (?, ?, ?)"
                            " ON CONFLICT (chat, position) DO UPDATE SET misses = excluded.misses",
                            (chat, p, misses),
                        )
                        still_missing.append(p)
            for lo, hi in _contiguous_intervals(confirmed):
                self._remove_sync_range_locked(chat, lo, hi)
            for lo, hi in _contiguous_intervals(still_missing):
                self._add_sync_gap_locked(chat, lo, hi)
            row = self._db.execute("SELECT sync_position FROM chats WHERE id = ?", (chat,)).fetchone()
            if row is not None:
                cur = int(row["sync_position"] or 0)
                gap_row = self._db.execute(
                    "SELECT start_pos FROM sync_gaps WHERE chat = ? ORDER BY start_pos ASC LIMIT 1",
                    (chat,),
                ).fetchone()
                first_gap = int(gap_row["start_pos"]) if gap_row else None
                new_sync = cur
                for lo, hi in _contiguous_intervals(confirmed):
                    if first_gap is not None and first_gap <= lo:
                        break
                    if new_sync == 0 or lo <= new_sync + 1 or (allow_cap_advance and lo == window_lo):
                        cap_hi = hi if first_gap is None else min(hi, first_gap - 1)
                        if cap_hi > new_sync:
                            new_sync = cap_hi
                if new_sync > 0:
                    new_sync = self._advance_contiguous_sync_locked(chat, new_sync)
                if new_sync > cur:
                    self._db.execute("UPDATE chats SET sync_position = ? WHERE id = ?", (new_sync, chat))
            self._db.commit()
            return still_missing

    def mark_recalled(self, msg_id):
        self._do(
            "UPDATE messages SET recalled = 1, at_me = 0, at_all = 0, mentions = '[]', mention_added_at = 0 WHERE id = ?",
            str(msg_id),
        )

    def mark_deleted(self, msg_id):
        self._do(
            "UPDATE messages SET deleted = 1, at_me = 0, at_all = 0, mentions = '[]', mention_added_at = 0 WHERE id = ?",
            str(msg_id),
        )

    def update_message_text(self, msg_id, text):
        self._do(
            "UPDATE messages SET text = ?, edited = 1, edited_at = ? WHERE id = ?",
            str(text), time.time(), str(msg_id),
        )

    def mark_chat_mention_edited(self, chat, *, edited_at=0.0, position=0):
        """Persist outstanding edit-mention acknowledgement state separately from positional read receipts
        so an existing read_position at or above the edited message cannot cancel the newly added @me."""
        at = float(edited_at or time.time())
        pos = max(0, int(position or 0))
        self._do(
            "UPDATE chats SET done = 0, unread = MAX(unread, 1),"
            " mention_edit_at = MAX(mention_edit_at, ?),"
            " mention_edit_read_pos = CASE"
            "   WHEN mention_edit_at <= mention_edit_ack_at THEN MAX(read_position, ?)"
            "   ELSE MAX(mention_edit_read_pos, ?) END"
            " WHERE id = ?",
            at, pos, pos, str(chat),
        )

    def ack_chat_mention_edit(self, chat, ack_at=0.0):
        """Record post-edit acknowledgement for chat (e.g. explicit mark-read or owner reply after edit)."""
        at = float(ack_at or time.time())
        self._do(
            "UPDATE chats SET mention_edit_ack_at = MAX(mention_edit_ack_at, ?) WHERE id = ?",
            at, str(chat),
        )

    def repair_card(self, m, previous):
        self._do("UPDATE messages SET text=? WHERE chat=? AND id=? AND position=? AND type='CARD' AND text=?",
                 m["text"], m["chat"], m["id"], m["position"], previous)

    def repair_calendar(self, m, placeholder):
        self._do("UPDATE messages SET text=? WHERE chat=? AND id=? AND position=?"
                 " AND type='GENERAL_CALENDAR' AND text=?",
                 m["text"], m["chat"], m["id"], m["position"], placeholder)

    def touch_chat(self, chat, kind, at, *, unknown=False):
        unknown_flag = 1 if unknown else 0
        self._do(
            "INSERT INTO chats (id, kind, kind_unknown, last_at) VALUES (?, ?, ?, ?)"
            " ON CONFLICT (id) DO UPDATE SET last_at = MAX(last_at, excluded.last_at),"
            " kind = CASE"
            "   WHEN excluded.kind_unknown = 1 THEN chats.kind"
            "   WHEN chats.kind IN ('bot', 'official', 'system') AND excluded.kind IN ('dm', 'group') THEN chats.kind"
            "   WHEN chats.kind = 'dm' AND chats.kind_unknown = 0 AND excluded.kind = 'group' THEN chats.kind"
            "   ELSE excluded.kind END,"
            " kind_unknown = CASE WHEN excluded.kind_unknown = 1 THEN chats.kind_unknown ELSE 0 END",
            chat, kind, unknown_flag, at)

    def upsert_feed_chats(self, items, checked_at):
        """Batch-upsert conversation metadata from PullFeedCards or chat_read_states in one transaction."""
        rows = []
        for item in items:
            params = _feed_chat_params(item, checked_at)
            if params is not None:
                rows.append(params)
        if not rows:
            return
        with self._lock:
            self._db.executemany(_UPSERT_FEED_CHAT_SQL, rows)
            self._db.commit()

    def upsert_feed_chat(self, item, checked_at):
        """Upsert rich conversation metadata from PullFeedCards or chat_read_states."""
        self.upsert_feed_chats((item,), checked_at)

    def name_chat(self, chat, name):
        self._do("UPDATE chats SET name = ? WHERE id = ?", name, chat)

    def mute_chat(self, chat, mute, checked_at):
        if mute not in ("muted", "normal", "unknown"):
            raise ValueError("unknown chat mute state")
        self._do("UPDATE chats SET mute = ?, checked_at = ? WHERE id = ?", mute, checked_at, chat)

    def record_incoming_unread(self, chat, position):
        pos = max(0, int(position or 0))
        self._do(
            "UPDATE chats SET unread = unread + 1, done = 0, last_position = MAX(last_position, ?)"
            " WHERE id = ?", pos, chat)

    def mark_chat_read(self, chat, position, *, ack_at=0.0):
        pos = max(0, int(position or 0))
        at = float(ack_at or time.time())
        self._do(
            "UPDATE chats SET read_position = MAX(read_position, ?),"
            " last_position = MAX(last_position, ?),"
            " unread = CASE WHEN ? >= last_position THEN 0 ELSE unread END,"
            " mention_edit_ack_at = MAX(mention_edit_ack_at, ?)"
            " WHERE id = ?", pos, pos, pos, at, chat)

    def chat(self, chat):
        return self._one("SELECT * FROM chats WHERE id = ?", chat)

    def chats(self, limit, query="", *, unread_only=False):
        like = "%" + query + "%"
        if unread_only:
            return self._all("SELECT * FROM chats WHERE name LIKE ? AND unread > 0 ORDER BY last_at DESC LIMIT ?",
                             like, limit)
        return self._all("SELECT * FROM chats WHERE name LIKE ? ORDER BY last_at DESC LIMIT ?", like, limit)

    def all_chats(self, limit=2000):
        return self._all("SELECT * FROM chats ORDER BY last_at DESC, id LIMIT ?", limit)

    def unread_chats(self, limit=20):
        return self._all("SELECT * FROM chats WHERE unread > 0 ORDER BY last_at DESC, id LIMIT ?", limit)

    def chat_page(self, offset, limit):
        return self._all("SELECT * FROM chats ORDER BY last_at DESC, id LIMIT ? OFFSET ?", limit, offset)

    def chats_since(self, at, limit):
        return self._all("SELECT * FROM chats WHERE last_at >= ? ORDER BY last_at DESC LIMIT ?", at, limit)

    def message(self, msg_id):
        return _message(self._one("SELECT * FROM messages WHERE id = ?", msg_id))

    def messages_range(self, chat, lo, hi):
        """Cached messages of chat with position in [lo, hi], oldest first."""
        rows = self._all(
            "SELECT * FROM messages WHERE chat = ? AND position >= ? AND position <= ?"
            " ORDER BY position ASC, at ASC, seq ASC",
            chat, int(lo), int(hi))
        return [_message(r) for r in rows]

    def search_messages(self, query="", *, chat="", sender="", at_me=False, mine_only=False,
                        since=0, until=0, limit=20, offset=0):
        """Local SQLite fallback message search, newest first."""
        clauses, args = ["type != 'SYSTEM'", "recalled = 0", "deleted = 0"], []
        if query:
            clauses.append("text LIKE ?")
            args.append("%" + query + "%")
        if chat:
            clauses.append("chat = ?")
            args.append(str(chat))
        if sender:
            clauses.append("sender = ?")
            args.append(str(sender))
        if at_me:
            clauses.append("at_me = 1")
        if mine_only:
            clauses.append("mine = 1")
        if since:
            clauses.append("at >= ?")
            args.append(float(since))
        if until:
            clauses.append("at <= ?")
            args.append(float(until))
        sql = ("SELECT * FROM messages WHERE %s ORDER BY at DESC, position DESC, seq DESC LIMIT ? OFFSET ?"
               % " AND ".join(clauses))
        rows = self._all(sql, *args, int(limit), int(offset))
        return [_message(r) for r in rows]

    def messages(self, chat, before, limit):
        """Up to limit messages of chat, oldest first: the newest ones, or those before position before."""
        where, args = "chat = ?", [chat]
        if before:
            where, args = "chat = ? AND position < ?", [chat, before]
        rows = self._all("SELECT * FROM messages WHERE %s ORDER BY position DESC, at DESC, seq DESC LIMIT ?" % where, *args, limit)
        return [_message(r) for r in reversed(rows)]

    def recent_messages(self, chat, limit, *, include_history=True):
        """Up to limit messages of chat by time, oldest first, topic replies included.
        Pass include_history=False for inbox/snapshot projections so cached history-only and recalled rows never leak."""
        if include_history:
            rows = self._all("SELECT * FROM messages WHERE chat = ? ORDER BY at DESC, seq DESC LIMIT ?", chat, int(limit))
        else:
            rows = self._all(
                "SELECT * FROM messages WHERE history_only = 0 AND recalled = 0 AND deleted = 0 AND chat = ?"
                " ORDER BY at DESC, seq DESC LIMIT ?",
                chat, int(limit),
            )
        return _order_same_timestamp_causally([_message(r) for r in reversed(rows)])

    def own_messages(self, chat, since):
        """The user's own messages of chat since the given time, oldest first, for cross-topic reply evidence."""
        rows = self._all(
            "SELECT * FROM messages WHERE history_only = 0 AND recalled = 0 AND deleted = 0 AND chat = ? AND mine = 1"
            " AND type != 'SYSTEM' AND at >= ? ORDER BY at, seq", chat, float(since))
        return [_message(r) for r in rows]

    def original_topic_newest_incoming(self, chat, topic):
        """The newest incoming message of chat written under root topic ("" for the main timeline), by the message's
        own root: one that later got replies of its own still counts where it was written."""
        return _message(self._one(
            "SELECT * FROM messages WHERE history_only = 0 AND recalled = 0 AND deleted = 0 AND chat = ? AND mine = 0"
            " AND type != 'SYSTEM' AND (CASE WHEN root IN ('', '0') THEN '' ELSE root END) = ?"
            " ORDER BY at DESC, seq DESC LIMIT 1",
            chat, topic))

    def incoming_between(self, chat, topic, first, second, asker=""):
        """Whether somebody else wrote under root topic after message first and before message second. The asker's
        own messages there (asker: a sender id) go on with their question and are not counted."""
        return self._one(
            "SELECT 1 FROM messages WHERE chat = ? AND root = ? AND mine = 0 AND type != 'SYSTEM'"
            " AND recalled = 0 AND deleted = 0 AND (? = '' OR sender != ?)"
            " AND (at > ? OR (at = ? AND seq > ?)) AND (at < ? OR (at = ? AND seq < ?)) LIMIT 1",
            chat, topic, asker or "", asker or "",
            first["at"], first["at"], first["seq"], second["at"], second["at"], second["seq"]) is not None

    def open_mentions_before(self, chat, topic, question, since):
        """The incoming messages that mention the user, written under root topic ("" for the main timeline) since the
        given time and before message question, that the user wrote nothing for after in that same place; oldest
        first. What the user wrote there counts when it names no message at all (a plain message of the timeline) or
        names the mention itself; one that names another message answers that message, not the mention. An answer
        written elsewhere is not looked at here."""
        rows = self._all(
            "SELECT * FROM messages AS m WHERE m.history_only = 0 AND m.recalled = 0 AND m.deleted = 0"
            " AND m.chat = ? AND m.mine = 0 AND m.at_me = 1"
            " AND m.type != 'SYSTEM' AND (CASE WHEN m.root IN ('', '0') THEN '' ELSE m.root END) = ?"
            " AND MAX(m.at, m.mention_added_at) >= ?"
            " AND (m.at < ? OR (m.at = ? AND m.seq < ?))"
            " AND NOT EXISTS (SELECT 1 FROM messages AS o WHERE o.chat = m.chat AND o.mine = 1 AND o.type != 'SYSTEM'"
            " AND o.recalled = 0 AND o.deleted = 0"
            " AND (CASE WHEN o.root IN ('', '0') THEN '' ELSE o.root END) = ?"
            " AND (o.parent IN ('', '0') OR o.parent = m.id)"
            " AND (o.at > MAX(m.at, m.mention_added_at)"
            "      OR (m.mention_added_at <= m.at AND o.at = m.at AND o.seq > m.seq))) ORDER BY m.at, m.seq",
            chat, topic, float(since), question["at"], question["at"], question["seq"], topic)
        return [_message(r) for r in rows]

    def first_reply_naming(self, chat, message):
        """The user's first message after message that names it as both its parent and the root of its topic."""
        return _message(self._one(
            "SELECT * FROM messages WHERE chat = ? AND mine = 1 AND type != 'SYSTEM'"
            " AND recalled = 0 AND deleted = 0 AND root = ? AND parent = ?"
            " AND (at > ? OR (at = ? AND seq > ?)) ORDER BY at, seq LIMIT 1",
            chat, message["id"], message["id"], message["at"], message["at"], message["seq"]))

    def topic_after(self, chat, topic, after, limit):
        """Up to limit messages written under root topic ("" for the main timeline) after message after, oldest first."""
        rows = self._all(
            "SELECT * FROM messages WHERE chat = ? AND type != 'SYSTEM' AND recalled = 0 AND deleted = 0"
            " AND (CASE WHEN root IN ('', '0') THEN '' ELSE root END) = ?"
            " AND (at > ? OR (at = ? AND seq > ?)) ORDER BY at, seq LIMIT ?",
            chat, topic, after["at"], after["at"], after["seq"], int(limit))
        return [_message(r) for r in rows]

    def inbox_topics(self, chat, since, limit):
        """Recent group messages partitioned by topic, with the empty key for chat-level traffic."""
        # Ranked by time, not position: every reply inside a topic shares one non-positive position.
        # Within a topic at equal timestamp, the topic's own root sorts before replies regardless of seq.
        rows = self._all(
            """
            WITH scoped AS (
                SELECT m.seq, m.id, m.position, m.at,
                    CASE WHEN m.root NOT IN ('', '0') THEN m.root
                         WHEN EXISTS (SELECT 1 FROM messages AS reply
                                      WHERE reply.history_only = 0 AND reply.recalled = 0 AND reply.deleted = 0
                                        AND reply.chat = m.chat AND reply.root = m.id
                                        AND reply.root NOT IN ('', '0') AND reply.type != 'SYSTEM') THEN m.id
                         ELSE '' END AS topic
                FROM messages AS m
                WHERE m.history_only = 0 AND m.recalled = 0 AND m.deleted = 0
                  AND m.chat = ? AND m.at >= ? AND m.type != 'SYSTEM'
            ), ranked AS (
                SELECT seq, topic, ROW_NUMBER() OVER (
                    PARTITION BY topic ORDER BY at DESC, CASE WHEN topic != '' AND id = topic THEN 0 ELSE 1 END DESC, seq DESC
                ) AS rank FROM scoped
            )
            SELECT messages.*, ranked.topic FROM ranked JOIN messages USING (seq)
            WHERE ranked.rank <= ? ORDER BY ranked.topic, ranked.rank DESC
            """, chat, since, limit)
        topics = {}
        for row in rows:
            topic = row.pop("topic")
            topics.setdefault(topic, []).append(_message(row))
        return {topic: _order_same_timestamp_causally(msgs) for topic, msgs in topics.items()}

    def topic_messages(self, chat, root, before, limit, *, include_history=True):
        root = str(root or "")
        if root in ("", "0"):
            return []
        inc = 1 if include_history else 0
        rows = self._all(
            _TOPIC_MESSAGES_SQL,
            chat, root, inc, before, before,
            chat, root, root, inc, before, before,
            root, limit,
        )
        return _order_same_timestamp_causally([_message(row) for row in reversed(rows)])

    def latest_unanswered_direct_reply(self, chat, root, since):
        """Newest unanswered live/synced incoming message in (chat, root) since `since` that directly replies
        to an owner-authored message in `chat`, independent of the presentation context window."""
        clean_root = str(root or "").strip()
        if clean_root == "0":
            clean_root = ""
        if clean_root:
            row = self._one(
                "SELECT m.* FROM messages AS m"
                " WHERE m.history_only = 0 AND m.recalled = 0 AND m.deleted = 0"
                "   AND m.chat = ? AND m.mine = 0 AND m.type != 'SYSTEM'"
                "   AND m.at >= ? AND m.root = ? AND m.parent NOT IN ('', '0')"
                "   AND EXISTS (SELECT 1 FROM messages AS p WHERE p.chat = m.chat AND p.id = m.parent"
                "               AND p.mine = 1 AND p.type != 'SYSTEM' AND p.recalled = 0 AND p.deleted = 0)"
                "   AND NOT EXISTS (SELECT 1 FROM messages AS o WHERE o.history_only = 0 AND o.recalled = 0"
                "                   AND o.deleted = 0 AND o.chat = m.chat"
                "                   AND o.mine = 1 AND o.type != 'SYSTEM' AND o.root = ?"
                "                   AND (o.at > m.at OR (o.at = m.at AND o.seq > m.seq)))"
                " ORDER BY m.at DESC, m.seq DESC LIMIT 1",
                chat, float(since), clean_root, clean_root,
            )
        else:
            row = self._one(
                "SELECT m.* FROM messages AS m"
                " WHERE m.history_only = 0 AND m.recalled = 0 AND m.deleted = 0"
                "   AND m.chat = ? AND m.mine = 0 AND m.type != 'SYSTEM'"
                "   AND m.at >= ? AND m.root IN ('', '0') AND m.parent NOT IN ('', '0')"
                "   AND NOT EXISTS (SELECT 1 FROM messages AS r WHERE r.history_only = 0 AND r.recalled = 0"
                "                   AND r.deleted = 0 AND r.chat = m.chat"
                "                   AND r.root = m.id AND r.root NOT IN ('', '0') AND r.type != 'SYSTEM')"
                "   AND EXISTS (SELECT 1 FROM messages AS p WHERE p.chat = m.chat AND p.id = m.parent"
                "               AND p.mine = 1 AND p.type != 'SYSTEM' AND p.recalled = 0 AND p.deleted = 0)"
                "   AND NOT EXISTS (SELECT 1 FROM messages AS o WHERE o.history_only = 0 AND o.recalled = 0"
                "                   AND o.deleted = 0 AND o.chat = m.chat"
                "                   AND o.mine = 1 AND o.type != 'SYSTEM' AND o.root IN ('', '0')"
                "                   AND NOT EXISTS (SELECT 1 FROM messages AS r2 WHERE r2.history_only = 0"
                "                                   AND r2.recalled = 0 AND r2.deleted = 0"
                "                                   AND r2.chat = o.chat AND r2.root = o.id"
                "                                   AND r2.root NOT IN ('', '0') AND r2.type != 'SYSTEM')"
                "                   AND (o.at > m.at OR (o.at = m.at AND o.seq > m.seq)))"
                " ORDER BY m.at DESC, m.seq DESC LIMIT 1",
                chat, float(since),
            )
        return _message(row)

    def unanswered_mentions(self, chat, root, since):
        """All unanswered live/synced incoming at_me messages in (chat, root) since `since`, oldest first,
        independent of the presentation context window. Uses effective mention time MAX(at, mention_added_at)
        so an owner reply written before an edit added @me never settles the newly added mention."""
        clean_root = str(root or "").strip()
        if clean_root == "0":
            clean_root = ""
        if clean_root:
            rows = self._all(
                "SELECT m.* FROM messages AS m"
                " WHERE m.history_only = 0 AND m.recalled = 0 AND m.deleted = 0"
                "   AND m.chat = ? AND m.mine = 0 AND m.at_me = 1"
                "   AND m.type != 'SYSTEM' AND MAX(m.at, m.mention_added_at) >= ?"
                "   AND (m.root = ? OR m.id = ?)"
                "   AND NOT EXISTS (SELECT 1 FROM messages AS o WHERE o.history_only = 0 AND o.recalled = 0"
                "                   AND o.deleted = 0 AND o.chat = m.chat"
                "                   AND o.mine = 1 AND o.type != 'SYSTEM' AND o.root = ?"
                "                   AND (o.at > MAX(m.at, m.mention_added_at)"
                "                        OR (m.mention_added_at <= m.at AND o.at = m.at AND o.seq > m.seq)))"
                " ORDER BY MAX(m.at, m.mention_added_at) ASC, CASE WHEN m.id = ? THEN 0 ELSE 1 END ASC, m.seq ASC",
                chat, float(since), clean_root, clean_root, clean_root, clean_root,
            )
        else:
            rows = self._all(
                "SELECT m.* FROM messages AS m"
                " WHERE m.history_only = 0 AND m.recalled = 0 AND m.deleted = 0"
                "   AND m.chat = ? AND m.mine = 0 AND m.at_me = 1"
                "   AND m.type != 'SYSTEM' AND MAX(m.at, m.mention_added_at) >= ? AND m.root IN ('', '0')"
                "   AND NOT EXISTS (SELECT 1 FROM messages AS r WHERE r.history_only = 0 AND r.recalled = 0"
                "                   AND r.deleted = 0 AND r.chat = m.chat"
                "                   AND r.root = m.id AND r.root NOT IN ('', '0') AND r.type != 'SYSTEM')"
                "   AND NOT EXISTS (SELECT 1 FROM messages AS o WHERE o.history_only = 0 AND o.recalled = 0"
                "                   AND o.deleted = 0 AND o.chat = m.chat"
                "                   AND o.mine = 1 AND o.type != 'SYSTEM' AND o.root IN ('', '0')"
                "                   AND NOT EXISTS (SELECT 1 FROM messages AS r2 WHERE r2.history_only = 0"
                "                                   AND r2.recalled = 0 AND r2.deleted = 0"
                "                                   AND r2.chat = o.chat AND r2.root = o.id"
                "                                   AND r2.root NOT IN ('', '0') AND r2.type != 'SYSTEM')"
                "                   AND (o.parent IN ('', '0') OR o.parent = m.id)"
                "                   AND (o.at > MAX(m.at, m.mention_added_at)"
                "                        OR (m.mention_added_at <= m.at AND o.at = m.at AND o.seq > m.seq)))"
                " ORDER BY MAX(m.at, m.mention_added_at) ASC, m.seq ASC",
                chat, float(since),
            )
        return _order_same_timestamp_causally([_message(r) for r in rows])

    def has_unanswered_mention(self, chat, since):
        """Whether chat currently has any live/synced non-recalled unanswered at_me message since `since`."""
        return self._one(
            "SELECT 1 FROM messages AS m"
            " WHERE m.history_only = 0 AND m.recalled = 0 AND m.deleted = 0"
            "   AND m.chat = ? AND m.mine = 0 AND m.at_me = 1 AND m.type != 'SYSTEM'"
            "   AND MAX(m.at, m.mention_added_at) >= ?"
            "   AND NOT EXISTS (SELECT 1 FROM messages AS o WHERE o.history_only = 0 AND o.recalled = 0"
            "                   AND o.deleted = 0 AND o.chat = m.chat AND o.mine = 1 AND o.type != 'SYSTEM'"
            "                   AND (CASE WHEN o.root IN ('', '0') THEN '' ELSE o.root END) ="
            "                       (CASE WHEN m.root IN ('', '0') THEN '' ELSE m.root END)"
            "                   AND (o.at > MAX(m.at, m.mention_added_at)"
            "                        OR (m.mention_added_at <= m.at AND o.at = m.at AND o.seq > m.seq)))"
            " LIMIT 1",
            chat, float(since),
        ) is not None

    def recalled_cursors_after(self, chat, root, after_at, after_seq, since=0.0, limit=50):
        """Cursor strings of live/synced recalled or deleted non-SYSTEM messages in (chat, root)
        that occurred after (after_at, after_seq), so the hub can settle/replace an open item whose
        current cursor was recalled without rewinding on ordinary older notifications."""
        clean_root = str(root or "").strip()
        if clean_root == "0":
            clean_root = ""
        if clean_root:
            rows = self._all(
                "SELECT id, position FROM messages WHERE history_only = 0 AND chat = ? AND type != 'SYSTEM'"
                " AND (recalled = 1 OR deleted = 1) AND at >= ? AND (root = ? OR id = ?)"
                " AND (at > ? OR (at = ? AND seq > ?)) ORDER BY at DESC, seq DESC LIMIT ?",
                chat, float(since), clean_root, clean_root,
                float(after_at), float(after_at), int(after_seq), int(limit),
            )
        else:
            rows = self._all(
                "SELECT id, position FROM messages WHERE history_only = 0 AND chat = ? AND type != 'SYSTEM'"
                " AND (recalled = 1 OR deleted = 1) AND at >= ? AND root IN ('', '0')"
                " AND (at > ? OR (at = ? AND seq > ?)) ORDER BY at DESC, seq DESC LIMIT ?",
                chat, float(since),
                float(after_at), float(after_at), int(after_seq), int(limit),
            )
        out, seen = [], set()
        for r in rows:
            pos = int(r.get("position") or 0)
            cur = str(pos if pos > 0 else r["id"])
            if cur and cur not in seen:
                seen.add(cur)
                out.append(cur)
        return out

    def scope_messages_upto(self, chat, root, target, limit):
        """Up to limit live/synced non-SYSTEM messages in (chat, root) up to and including target, oldest first."""
        clean_root = str(root or "").strip()
        if clean_root == "0":
            clean_root = ""
        if clean_root:
            rows = self._all(
                "SELECT * FROM ("
                "  SELECT * FROM messages WHERE history_only = 0 AND recalled = 0 AND deleted = 0"
                "    AND chat = ? AND root = ? AND root NOT IN ('', '0')"
                "    AND type != 'SYSTEM' AND (at < ? OR (at = ? AND seq <= ?))"
                "  UNION ALL"
                "  SELECT * FROM messages WHERE history_only = 0 AND recalled = 0 AND deleted = 0"
                "    AND chat = ? AND id = ? AND root != ?"
                "    AND type != 'SYSTEM' AND (at < ? OR (at = ? AND seq <= ?))"
                ") ORDER BY at DESC, CASE WHEN id = ? THEN 0 ELSE 1 END DESC, seq DESC LIMIT ?",
                chat, clean_root, target["at"], target["at"], target["seq"],
                chat, clean_root, clean_root, target["at"], target["at"], target["seq"],
                clean_root, int(limit),
            )
        else:
            rows = self._all(
                "SELECT m.* FROM messages AS m"
                " WHERE m.history_only = 0 AND m.recalled = 0 AND m.deleted = 0"
                "   AND m.chat = ? AND m.type != 'SYSTEM' AND m.root IN ('', '0')"
                "   AND NOT EXISTS (SELECT 1 FROM messages AS r WHERE r.history_only = 0 AND r.recalled = 0"
                "                   AND r.deleted = 0 AND r.chat = m.chat"
                "                   AND r.root = m.id AND r.root NOT IN ('', '0') AND r.type != 'SYSTEM')"
                "   AND (m.at < ? OR (m.at = ? AND m.seq <= ?))"
                " ORDER BY m.at DESC, m.seq DESC LIMIT ?",
                chat, target["at"], target["at"], target["seq"], int(limit),
            )
        return _order_same_timestamp_causally([_message(r) for r in reversed(rows)])

    def has_own_topic_message(self, chat, root):
        """Whether the signed-in user has posted in the topic rooted at root (as root or as a reply)."""
        root = str(root or "").strip()
        if root in ("", "0"):
            return False
        return self._one(
            "SELECT 1 FROM messages WHERE chat = ? AND root = ? AND root NOT IN ('', '0')"
            " AND mine = 1 AND type != 'SYSTEM' AND recalled = 0 AND deleted = 0"
            " UNION ALL "
            "SELECT 1 FROM messages WHERE chat = ? AND id = ? AND mine = 1 AND type != 'SYSTEM'"
            " AND recalled = 0 AND deleted = 0"
            " LIMIT 1",
            chat, root, chat, root,
        ) is not None

    def has_recalled_in_scope(self, chat, root, since=0.0):
        """Whether (chat, root) contains any live/synced recalled or deleted non-SYSTEM message since `since`."""
        clean_root = str(root or "").strip()
        if clean_root == "0":
            clean_root = ""
        if clean_root:
            return self._one(
                "SELECT 1 FROM messages WHERE history_only = 0 AND chat = ? AND type != 'SYSTEM'"
                " AND (recalled = 1 OR deleted = 1) AND at >= ? AND (root = ? OR id = ?) LIMIT 1",
                chat, float(since), clean_root, clean_root,
            ) is not None
        return self._one(
            "SELECT 1 FROM messages WHERE history_only = 0 AND chat = ? AND type != 'SYSTEM'"
            " AND (recalled = 1 OR deleted = 1) AND at >= ? AND root IN ('', '0') LIMIT 1",
            chat, float(since),
        ) is not None

    def oldest_position(self, chat):
        row = self._one("SELECT MIN(position) AS p FROM messages WHERE chat = ? AND position > 0", chat)
        return (row or {}).get("p") or 0

    def newest_position(self, chat):
        row = self._one("SELECT MAX(position) AS p FROM messages WHERE history_only = 0 AND chat = ? AND position > 0", chat)
        return (row or {}).get("p") or 0

    def after(self, seq, limit):
        """Up to limit messages kept after row seq, in the order they were kept."""
        return [_message(r) for r in self._all("SELECT * FROM messages WHERE history_only = 0 AND seq > ? ORDER BY seq LIMIT ?", seq, limit)]

    def get_meta(self, key, default=""):
        row = self._one("SELECT value FROM meta WHERE key = ?", key)
        return row["value"] if row else default

    def set_meta(self, key, value):
        self._do("INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value",
                 key, str(value))

    def prune(self, before_at, upto_seq=None):
        """Prune expired rows. Only live rows need to wait for their archive cursor."""
        with self._lock:
            if upto_seq is None:
                cur = self._db.execute("DELETE FROM messages WHERE at < ?", (before_at,))
            else:
                cur = self._db.execute("DELETE FROM messages WHERE at < ? AND (history_only = 1 OR seq <= ?)", (before_at, upto_seq))
            gone = cur.rowcount
            self._db.execute("DELETE FROM reactions WHERE id NOT IN (SELECT id FROM messages)")
            self._db.execute("DELETE FROM guest_requests WHERE id NOT IN (SELECT id FROM messages)")
            self._db.execute("DELETE FROM trusted_requests WHERE id NOT IN (SELECT id FROM messages)")
            self._db.execute("DELETE FROM meta WHERE key GLOB 'route:*' AND substr(key, 7) NOT IN (SELECT id FROM messages)")
            self._db.commit()
            if gone > 0:
                self._db.execute("VACUUM")
            return gone

    def owner_reactions(self, ids):
        """The user's own reactions last read for messages ids: {id: (reaction types, when read)}; unread ids are absent."""
        if not ids:
            return {}
        rows = self._all("SELECT * FROM reactions WHERE id IN (%s)" % ",".join("?" * len(ids)), *ids)
        return {r["id"]: (json.loads(r["mine"] or "[]"), r["checked_at"]) for r in rows}

    def set_owner_reactions(self, msg_id, types, checked_at):
        self._do("INSERT INTO reactions (id, mine, checked_at) VALUES (?, ?, ?)"
                 " ON CONFLICT (id) DO UPDATE SET mine = excluded.mine, checked_at = excluded.checked_at",
                 msg_id, json.dumps(list(types), ensure_ascii=False), checked_at)

    def name(self, key):
        row = self._one("SELECT name FROM names WHERE id = ?", key)
        return row["name"] if row else ""

    def command_thread(self, group, chat, thread, now, ttl_seconds, reset):
        """Keep the active thread until its fixed lifetime ends, or replace it on reset."""
        with self._lock, self._db:
            self._db.execute(
                "INSERT INTO command_threads (command_group, chat, thread, created_at) VALUES (?, ?, ?, ?)"
                " ON CONFLICT (command_group, chat) DO UPDATE"
                " SET thread = excluded.thread, created_at = excluded.created_at"
                " WHERE ? OR command_threads.created_at <= ?",
                (group, chat, thread, now, reset, now - ttl_seconds),
            )
            row = self._db.execute(
                "SELECT thread FROM command_threads WHERE command_group = ? AND chat = ?", (group, chat),
            ).fetchone()
        return row["thread"]

    def forget_thread(self, group, chat, thread):
        self._do("DELETE FROM command_threads WHERE command_group = ? AND chat = ? AND thread = ?", group, chat, thread)

    def index_sent_messages(self):
        self._do("CREATE INDEX IF NOT EXISTS sends_result ON sends (result, account)")

    def sent_message(self, ident, account):
        return self._one("SELECT 1 FROM sends WHERE result = ? AND account = ?", ident, account) is not None

    def record_sent_message(self, key, ident, account):
        """Durably record an echoed outgoing message id so sent_message recognizes it."""
        self._do("INSERT OR IGNORE INTO sends (key, result, account) VALUES (?, ?, ?)", key, ident, account)

    def set_name(self, key, name):
        self._do("INSERT INTO names (id, name) VALUES (?, ?) ON CONFLICT (id) DO UPDATE SET name = excluded.name", key, name)

    def claim_send(self, key, *, account=None, owner=None):
        """Claim a new send or a released attempt by the same account. Never replay a different account's result."""
        if (account is None) != (owner is None):
            raise ValueError("a channel claim requires both account and owner")
        with self._lock, self._db:
            cur = self._db.execute(
                "INSERT INTO sends (key, account, owner) VALUES (?, ?, ?)"
                " ON CONFLICT(key) DO UPDATE SET owner = excluded.owner"
                " WHERE sends.account = excluded.account AND sends.owner IS NULL AND sends.result IS NULL",
                (key, account, owner))
            if cur.rowcount > 0:
                return True, ""
            row = self._db.execute("SELECT account, result FROM sends WHERE key = ?", (key,)).fetchone()
        if row["account"] != account:
            return False, None
        return False, row["result"] or ""

    def claimed(self, key):
        """True when key was taken for a send, whatever that send ended with."""
        return self._one("SELECT 1 FROM sends WHERE key = ? AND (account IS NULL OR owner IS NOT NULL)", key) is not None

    def register_guest_request(self, msg_id, chat, sender, created_at):
        """Records a request handed to the hub. The row is durable so a later answer can be checked after a restart."""
        self._do(
            "INSERT INTO guest_requests (id, chat, sender, claimed, created_at) VALUES (?, ?, ?, 0, ?)"
            " ON CONFLICT (id) DO UPDATE SET chat = excluded.chat, sender = excluded.sender",
            msg_id, chat, sender, created_at)

    def guest_request(self, msg_id):
        return self._one("SELECT * FROM guest_requests WHERE id = ?", msg_id)

    def guest_chain_messages(self, chat, root, req_id):
        """Messages in the same DM that reply directly to req_id or share its verified quote root, oldest first."""
        rows = self._all(
            "SELECT * FROM messages WHERE chat = ? AND ("
            "parent = ? OR (? != '' AND root = ?)) ORDER BY position ASC, at ASC, seq ASC",
            str(chat), str(req_id), str(root or ""), str(root or ""))
        return [_message(r) for r in rows]

    def mark_guest_answered(self, msg_id):
        """Marks that an answer was sent; delivery idempotency itself stays in the sends table keyed by ref."""
        self._do("UPDATE guest_requests SET claimed = 1 WHERE id = ?", msg_id)

    def register_trusted_request(self, msg_id, chat, sender, scope, trigger, created_at):
        """Records a trusted-sender full /agent request handed to the hub so channel.send can verify it across restarts."""
        self._do(
            "INSERT INTO trusted_requests (id, chat, sender, scope, trigger, created_at) VALUES (?, ?, ?, ?, ?, ?)"
            " ON CONFLICT (id) DO UPDATE SET chat = excluded.chat, sender = excluded.sender,"
            " scope = excluded.scope, trigger = excluded.trigger",
            msg_id, chat, sender, scope, trigger, created_at)

    def trusted_request(self, msg_id):
        return self._one("SELECT * FROM trusted_requests WHERE id = ?", msg_id)

    def finish_send(self, key, result, *, owner=None):
        self._do("UPDATE sends SET result = ? WHERE key = ? AND owner IS ? AND result IS NULL"
                 " AND (account IS NULL OR owner IS NOT NULL)",
                 result, key, owner)

    def release_send(self, key, *, owner=None):
        """Release only the failed attempt. Keep a channel ref bound to its original account across retries."""
        if owner is None:
            self._do("DELETE FROM sends WHERE key = ? AND account IS NULL AND result IS NULL"
                     " AND key NOT LIKE 'channel:%' AND key NOT LIKE 'command-ack:%'", key)
        else:
            self._do("UPDATE sends SET owner = NULL WHERE key = ? AND owner = ? AND result IS NULL", key, owner)


def _message(row):
    if row is None:
        return None
    row = dict(row)
    row["media"] = json.loads(row.get("media") or "[]")
    row["mentions"] = json.loads(row.get("mentions") or "[]")
    row["mine"] = bool(row.get("mine"))
    row["at_me"] = bool(row.get("at_me"))
    row["at_all"] = bool(row.get("at_all"))
    row["recalled"] = bool(row.get("recalled"))
    row["deleted"] = bool(row.get("deleted"))
    row["edited"] = bool(row.get("edited"))
    row["edited_at"] = float(row.get("edited_at") or 0)
    row["mention_added_at"] = float(row.get("mention_added_at") or 0)
    row["in_topic"] = bool(row.get("in_topic"))
    return row
