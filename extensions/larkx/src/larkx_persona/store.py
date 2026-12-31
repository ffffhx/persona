"""What the program has seen, in SQLite in the plugin's data directory: status and inbox.collect answer from here (apart
from the bounded mute and reaction refreshes), and the archive's cursor is a row number."""
import json
import os
import sqlite3
import threading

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
CREATE TABLE IF NOT EXISTS doc_mentions (
  account_id TEXT NOT NULL DEFAULT '', dedup_key TEXT NOT NULL, thread TEXT NOT NULL DEFAULT '',
  doc_token TEXT NOT NULL DEFAULT '', comment_id TEXT NOT NULL DEFAULT '', reply_id TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL DEFAULT '', at REAL NOT NULL DEFAULT 0, seen_at REAL NOT NULL DEFAULT 0,
  delivered_at REAL NOT NULL DEFAULT 0, settled INTEGER NOT NULL DEFAULT 0, payload TEXT NOT NULL DEFAULT '{}',
  PRIMARY KEY (account_id, dedup_key));
"""


_UPSERT_FEED_CHAT_SQL = """
INSERT INTO chats (id, name, kind, last_at, mute, checked_at, bot, topic, collapsed, done,
                   unread, read_position, last_position, estimate)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
  name = CASE WHEN excluded.name != '' THEN excluded.name ELSE chats.name END,
  kind = excluded.kind,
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
  estimate = MAX(chats.estimate, excluded.estimate)
"""

# Split the OR predicate into indexed arms and keep +position outside so SQLite uses
# messages_topic (chat, root) and sqlite_autoindex_messages_1 (id) instead of scanning messages_chat.
_TOPIC_MESSAGES_SQL = """
SELECT * FROM (
    SELECT * FROM messages
    WHERE chat = ? AND root = ? AND root NOT IN ('', '0')
      AND (? = 0 OR position < ?)
    UNION ALL
    SELECT * FROM messages
    WHERE chat = ? AND id = ? AND root != ?
      AND (? = 0 OR position < ?)
)
ORDER BY +position DESC, at DESC, seq DESC
LIMIT ?
"""


def _feed_chat_params(item, checked_at):
    if not isinstance(item, dict):
        return None
    cid = str(item.get("id") or "").strip()
    if not cid:
        return None
    name = str(item.get("name") or "").strip()
    kind = item.get("kind") or "group"
    if kind not in ("dm", "group", "bot", "official", "system"):
        kind = "group"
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
        cid, name, kind, last_at, mute, float(checked_at) if mute != "unknown" else 0.0,
        bot, topic, collapsed, done, unread, read_pos, last_pos, estimate,
        1 if has_collapsed else 0, 1 if has_done else 0, 1 if has_unread else 0,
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
        ):
            if col not in columns:
                self._db.execute("ALTER TABLE chats ADD COLUMN %s %s" % (col, ddl))
        # 0.1 named a direct chat it saw only through the user's own messages 私聊 ("direct chat") for good.
        self._db.execute("UPDATE chats SET name = '' WHERE kind = 'dm' AND name = '私聊'")
        # Migrate pre-account-scoped doc_mentions tables idempotently so old unowned rows never leak across accounts.
        dm_cols = {r["name"] for r in self._db.execute("PRAGMA table_info(doc_mentions)")}
        if dm_cols and not {"account_id", "thread", "delivered_at"}.issubset(dm_cols):
            self._db.executescript("""
                ALTER TABLE doc_mentions RENAME TO doc_mentions_legacy;
                CREATE TABLE doc_mentions (
                  account_id TEXT NOT NULL DEFAULT '', dedup_key TEXT NOT NULL, thread TEXT NOT NULL DEFAULT '',
                  doc_token TEXT NOT NULL DEFAULT '', comment_id TEXT NOT NULL DEFAULT '', reply_id TEXT NOT NULL DEFAULT '',
                  source TEXT NOT NULL DEFAULT '', at REAL NOT NULL DEFAULT 0, seen_at REAL NOT NULL DEFAULT 0,
                  delivered_at REAL NOT NULL DEFAULT 0, settled INTEGER NOT NULL DEFAULT 0, payload TEXT NOT NULL DEFAULT '{}',
                  PRIMARY KEY (account_id, dedup_key));
                INSERT OR IGNORE INTO doc_mentions
                  (account_id, dedup_key, thread, doc_token, comment_id, reply_id, source, at, seen_at, delivered_at, settled, payload)
                SELECT '', dedup_key, '', doc_token, comment_id, reply_id, source, at, seen_at, 0, settled, payload
                FROM doc_mentions_legacy;
                DROP TABLE doc_mentions_legacy;
            """)
        self._db.execute(
            "CREATE INDEX IF NOT EXISTS doc_mentions_account_at ON doc_mentions (account_id, settled, delivered_at, at)"
        )
        self._db.execute(
            "CREATE INDEX IF NOT EXISTS doc_mentions_account_thread ON doc_mentions (account_id, thread)"
        )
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

    def add_message(self, m, sender_name, mine, *, history_only=False):
        """Keeps a message once; True when it is new. If an existing message is later seen as recalled or deleted,
        persists that state while still returning False."""
        recalled = 1 if m.get("recalled") else 0
        deleted = 1 if m.get("deleted") else 0
        inserted = self._do(
            "INSERT OR IGNORE INTO messages (id, chat, position, sender, sender_name, mine, type, text, at, root, parent,"
            " at_me, at_all, sender_type, recalled, deleted, media, mentions, markdown, in_topic, history_only)"
            " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
            m["id"], m["chat"], m.get("position") or 0, m.get("sender") or "", sender_name, 1 if mine else 0,
            m.get("type") or "", m.get("text") or "", m.get("at") or 0, m.get("root") or "", m.get("parent") or "",
            1 if m.get("at_me") else 0, 1 if m.get("at_all") else 0, m.get("sender_type") or "",
            recalled, deleted, json.dumps(m.get("media") or [], ensure_ascii=False),
            json.dumps(m.get("mentions") or [], ensure_ascii=False), m.get("markdown") or "",
            1 if m.get("in_topic") else 0, int(history_only)) > 0
        if not inserted and (recalled or deleted):
            self._do("UPDATE messages SET recalled = MAX(recalled, ?), deleted = MAX(deleted, ?) WHERE id = ?",
                     recalled, deleted, m["id"])
        return inserted

    def mark_recalled(self, msg_id):
        self._do("UPDATE messages SET recalled = 1 WHERE id = ?", str(msg_id))

    def mark_deleted(self, msg_id):
        self._do("UPDATE messages SET deleted = 1 WHERE id = ?", str(msg_id))

    def update_message_text(self, msg_id, text):
        self._do("UPDATE messages SET text = ? WHERE id = ?", str(text), str(msg_id))

    def repair_card(self, m, previous):
        self._do("UPDATE messages SET text=? WHERE chat=? AND id=? AND position=? AND type='CARD' AND text=?",
                 m["text"], m["chat"], m["id"], m["position"], previous)

    def repair_calendar(self, m, placeholder):
        self._do("UPDATE messages SET text=? WHERE chat=? AND id=? AND position=?"
                 " AND type='GENERAL_CALENDAR' AND text=?",
                 m["text"], m["chat"], m["id"], m["position"], placeholder)

    def touch_chat(self, chat, kind, at):
        self._do(
            "INSERT INTO chats (id, kind, last_at) VALUES (?, ?, ?)"
            " ON CONFLICT (id) DO UPDATE SET last_at = MAX(last_at, excluded.last_at),"
            " kind = CASE WHEN chats.kind IN ('bot', 'official', 'system') AND excluded.kind IN ('dm', 'group')"
            "             THEN chats.kind ELSE excluded.kind END",
            chat, kind, at)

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

    def mark_chat_read(self, chat, position):
        pos = max(0, int(position or 0))
        self._do(
            "UPDATE chats SET read_position = MAX(read_position, ?),"
            " last_position = MAX(last_position, ?),"
            " unread = CASE WHEN ? >= last_position THEN 0 ELSE unread END"
            " WHERE id = ?", pos, pos, pos, chat)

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

    def recent_messages(self, chat, limit):
        """Up to limit messages of chat by time, oldest first, topic replies included (read group messages)."""
        rows = self._all("SELECT * FROM messages WHERE chat = ? ORDER BY at DESC, seq DESC LIMIT ?", chat, int(limit))
        return [_message(r) for r in reversed(rows)]

    def own_messages(self, chat, since):
        """The user's own messages of chat since the given time, oldest first, for cross-topic reply evidence."""
        rows = self._all(
            "SELECT * FROM messages WHERE history_only = 0 AND chat = ? AND mine = 1 AND type != 'SYSTEM'"
            " AND at >= ? ORDER BY at, seq", chat, float(since))
        return [_message(r) for r in rows]

    def original_topic_newest_incoming(self, chat, topic):
        """The newest incoming message of chat written under root topic ("" for the main timeline), by the message's
        own root: one that later got replies of its own still counts where it was written."""
        return _message(self._one(
            "SELECT * FROM messages WHERE history_only = 0 AND chat = ? AND mine = 0 AND type != 'SYSTEM'"
            " AND (CASE WHEN root IN ('', '0') THEN '' ELSE root END) = ? ORDER BY at DESC, seq DESC LIMIT 1",
            chat, topic))

    def incoming_between(self, chat, topic, first, second, asker=""):
        """Whether somebody else wrote under root topic after message first and before message second. The asker's
        own messages there (asker: a sender id) go on with their question and are not counted."""
        return self._one(
            "SELECT 1 FROM messages WHERE chat = ? AND root = ? AND mine = 0 AND type != 'SYSTEM'"
            " AND (? = '' OR sender != ?)"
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
            "SELECT * FROM messages AS m WHERE m.history_only = 0 AND m.chat = ? AND m.mine = 0 AND m.at_me = 1"
            " AND m.type != 'SYSTEM' AND (CASE WHEN m.root IN ('', '0') THEN '' ELSE m.root END) = ? AND m.at >= ?"
            " AND (m.at < ? OR (m.at = ? AND m.seq < ?))"
            " AND NOT EXISTS (SELECT 1 FROM messages AS o WHERE o.chat = m.chat AND o.mine = 1 AND o.type != 'SYSTEM'"
            " AND (CASE WHEN o.root IN ('', '0') THEN '' ELSE o.root END) = ?"
            " AND (o.parent IN ('', '0') OR o.parent = m.id)"
            " AND (o.at > m.at OR (o.at = m.at AND o.seq > m.seq))) ORDER BY m.at, m.seq",
            chat, topic, float(since), question["at"], question["at"], question["seq"], topic)
        return [_message(r) for r in rows]

    def first_reply_naming(self, chat, message):
        """The user's first message after message that names it as both its parent and the root of its topic."""
        return _message(self._one(
            "SELECT * FROM messages WHERE chat = ? AND mine = 1 AND type != 'SYSTEM' AND root = ? AND parent = ?"
            " AND (at > ? OR (at = ? AND seq > ?)) ORDER BY at, seq LIMIT 1",
            chat, message["id"], message["id"], message["at"], message["at"], message["seq"]))

    def topic_after(self, chat, topic, after, limit):
        """Up to limit messages written under root topic ("" for the main timeline) after message after, oldest first."""
        rows = self._all(
            "SELECT * FROM messages WHERE chat = ? AND type != 'SYSTEM'"
            " AND (CASE WHEN root IN ('', '0') THEN '' ELSE root END) = ?"
            " AND (at > ? OR (at = ? AND seq > ?)) ORDER BY at, seq LIMIT ?",
            chat, topic, after["at"], after["at"], after["seq"], int(limit))
        return [_message(r) for r in rows]

    def inbox_topics(self, chat, since, limit):
        """Recent group messages partitioned by topic, with the empty key for chat-level traffic."""
        # Ranked by time, not position: every reply inside a topic shares one non-positive position.
        rows = self._all(
            """
            WITH scoped AS (
                SELECT m.seq, m.position, m.at,
                    CASE WHEN m.root NOT IN ('', '0') THEN m.root
                         WHEN EXISTS (SELECT 1 FROM messages AS reply
                                      WHERE reply.history_only = 0 AND reply.chat = m.chat AND reply.root = m.id
                                        AND reply.root NOT IN ('', '0') AND reply.type != 'SYSTEM') THEN m.id
                         ELSE '' END AS topic
                FROM messages AS m WHERE m.history_only = 0 AND m.chat = ? AND m.at >= ? AND m.type != 'SYSTEM'
            ), ranked AS (
                SELECT seq, topic, ROW_NUMBER() OVER (
                    PARTITION BY topic ORDER BY at DESC, seq DESC
                ) AS rank FROM scoped
            )
            SELECT messages.*, ranked.topic FROM ranked JOIN messages USING (seq)
            WHERE ranked.rank <= ? ORDER BY ranked.topic, ranked.rank DESC
            """, chat, since, limit)
        topics = {}
        for row in rows:
            topic = row.pop("topic")
            topics.setdefault(topic, []).append(_message(row))
        return topics

    def topic_messages(self, chat, root, before, limit):
        root = str(root or "")
        if root in ("", "0"):
            return []
        rows = self._all(
            _TOPIC_MESSAGES_SQL,
            chat, root, before, before,
            chat, root, root, before, before,
            limit,
        )
        return [_message(row) for row in reversed(rows)]

    def oldest_position(self, chat):
        row = self._one("SELECT MIN(position) AS p FROM messages WHERE chat = ? AND position > 0", chat)
        return (row or {}).get("p") or 0

    def newest_position(self, chat):
        row = self._one("SELECT MAX(position) AS p FROM messages WHERE history_only = 0 AND chat = ?", chat)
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
            self._db.execute("DELETE FROM doc_mentions WHERE seen_at > 0 AND seen_at < ?", (before_at,))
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

    def add_doc_mention(self, account_id, event, seen_at):
        """Persist one account-scoped deduplicated cloud document mention event; returns True only when new."""
        acct = str(account_id or "").strip()
        if not acct or not isinstance(event, dict):
            return False
        key = str(event.get("dedup_key") or "").strip()
        if not key:
            return False
        from .doc_mentions import doc_mention_thread
        thread = doc_mention_thread(event)
        return self._do(
            "INSERT OR IGNORE INTO doc_mentions"
            " (account_id, dedup_key, thread, doc_token, comment_id, reply_id, source, at, seen_at, delivered_at, settled, payload)"
            " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?)",
            acct,
            key,
            thread,
            str(event.get("doc_token") or ""),
            str(event.get("comment_id") or ""),
            str(event.get("reply_id") or ""),
            str(event.get("source") or ""),
            float(event.get("at") or 0.0),
            float(seen_at or 0.0),
            json.dumps(event, ensure_ascii=False),
        ) > 0

    def has_doc_mention(self, account_id, dedup_key):
        acct = str(account_id or "").strip()
        if not acct:
            return False
        return self._one(
            "SELECT 1 FROM doc_mentions WHERE account_id = ? AND dedup_key = ?",
            acct, str(dedup_key or ""),
        ) is not None

    def doc_mentions_for_inbox(self, account_id, since, limit=50, *, now=None):
        """Return (events, has_more_undelivered) for account_id within since, draining undelivered rows oldest-first
        so >limit mentions never starve, while keeping active delivered rows refreshed once the backlog is drained."""
        acct = str(account_id or "").strip()
        if not acct or limit <= 0:
            return [], False
        since_ts = float(since or 0.0)
        mark_ts = float(now if now is not None else 0.0)
        with self._lock:
            undelivered = [
                dict(r) for r in self._db.execute(
                    "SELECT dedup_key, thread, at, seen_at, payload, settled FROM doc_mentions"
                    " WHERE account_id = ? AND settled = 0 AND delivered_at = 0 AND (at = 0 OR at >= ?)"
                    " ORDER BY at ASC, seen_at ASC, dedup_key ASC LIMIT ?",
                    (acct, since_ts, int(limit) + 1),
                ).fetchall()
            ]
            has_more_undelivered = len(undelivered) > int(limit)
            chosen_undelivered = undelivered[:int(limit)]
            if chosen_undelivered and mark_ts > 0:
                self._db.executemany(
                    "UPDATE doc_mentions SET delivered_at = ? WHERE account_id = ? AND dedup_key = ? AND delivered_at = 0",
                    [(mark_ts, acct, r["dedup_key"]) for r in chosen_undelivered],
                )
                self._db.commit()
            remaining_slots = int(limit) - len(chosen_undelivered)
            delivered = []
            if remaining_slots > 0:
                delivered = [
                    dict(r) for r in self._db.execute(
                        "SELECT dedup_key, thread, at, seen_at, payload, settled FROM doc_mentions"
                        " WHERE account_id = ? AND settled = 0 AND delivered_at > 0 AND (at = 0 OR at >= ?)"
                        " ORDER BY at DESC, seen_at DESC, dedup_key DESC LIMIT ?",
                        (acct, since_ts, remaining_slots),
                    ).fetchall()
                ]
        # Collapse same-thread rows within one batch to the newest move so same-second replies do not collide.
        by_thread = {}
        order = []
        for row in chosen_undelivered + list(reversed(delivered)):
            try:
                ev = json.loads(row["payload"] or "{}")
            except ValueError:
                continue
            if not isinstance(ev, dict):
                continue
            ev["settled"] = bool(row["settled"])
            th = row["thread"] or ev.get("dedup_key") or ""
            prev = by_thread.get(th)
            if prev is None:
                order.append(th)
                by_thread[th] = (float(row["at"] or 0.0), float(row["seen_at"] or 0.0), row["dedup_key"], ev)
            else:
                cur_rank = (float(row["at"] or 0.0), float(row["seen_at"] or 0.0), row["dedup_key"])
                if cur_rank >= prev[:3]:
                    by_thread[th] = (cur_rank[0], cur_rank[1], cur_rank[2], ev)
        return [by_thread[th][3] for th in order], has_more_undelivered

    def doc_mentions_since(self, account_id, since, limit=50, *, include_settled=False):
        """Return stored doc mention events for account_id newer than since, oldest first."""
        acct = str(account_id or "").strip()
        if not acct:
            return []
        where = "account_id = ? AND (at = 0 OR at >= ?)" if include_settled else "account_id = ? AND settled = 0 AND (at = 0 OR at >= ?)"
        rows = self._all(
            "SELECT payload, settled FROM doc_mentions WHERE %s ORDER BY at DESC, seen_at DESC LIMIT ?" % where,
            acct,
            float(since or 0.0),
            int(limit),
        )
        out = []
        for r in reversed(rows):
            try:
                ev = json.loads(r["payload"] or "{}")
            except ValueError:
                continue
            if isinstance(ev, dict):
                ev["settled"] = bool(r["settled"])
                out.append(ev)
        return out

    def doc_thread_settled(self, account_id, thread):
        """True only when account_id has stored rows for thread and all of them are marked settled."""
        acct = str(account_id or "").strip()
        th = str(thread or "").strip()
        if not acct or not th:
            return False
        row = self._one(
            "SELECT COUNT(*) AS total, SUM(CASE WHEN settled = 0 THEN 1 ELSE 0 END) AS open_count"
            " FROM doc_mentions WHERE account_id = ? AND thread = ?",
            acct, th,
        )
        return bool(row and int(row.get("total") or 0) > 0 and int(row.get("open_count") or 0) == 0)

    def settle_doc_mention(self, account_id, dedup_key):
        acct = str(account_id or "").strip()
        if not acct:
            return
        self._do("UPDATE doc_mentions SET settled = 1 WHERE account_id = ? AND dedup_key = ?", acct, str(dedup_key or ""))

    def settle_doc_thread(self, account_id, thread):
        acct = str(account_id or "").strip()
        if not acct:
            return
        self._do("UPDATE doc_mentions SET settled = 1 WHERE account_id = ? AND thread = ?", acct, str(thread or ""))

    def prune_doc_mentions(self, before_at, *, account_id=None):
        if account_id:
            return self._do(
                "DELETE FROM doc_mentions WHERE account_id = ? AND seen_at > 0 AND seen_at < ?",
                str(account_id).strip(), float(before_at or 0.0),
            )
        return self._do("DELETE FROM doc_mentions WHERE seen_at > 0 AND seen_at < ?", float(before_at or 0.0))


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
    row["in_topic"] = bool(row.get("in_topic"))
    return row
