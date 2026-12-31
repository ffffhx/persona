"""Feishu / Lark cloud document @mention detection, deduplication, and incremental scanning.

Pure standard-library helpers covering two complementary read-only paths:
1. Feishu Web Feed DOC (type=3) cards and PushDocFeedRequest (cmd=14004) notifications.
2. Structured document comment/reply API payloads (`person.user_id`) and docx body/table
   mention blocks (`inline-component` user uid or OpenAPI `mention_user.user_id`).

Both paths normalize into a single event shape keyed by `(doc_token, comment_id, reply_id)`
(or fallback `(doc_token, scope, item_id)` when a feed card lacks comment/reply IDs), with
overlap-window scanning and a zero-token diff gate that stays silent when nothing new exists.
"""
import argparse
from datetime import datetime, timezone
import json
import os
import re
import sys
import tempfile
import time

DOC_CARD_TYPE = 3
DEFAULT_OVERLAP_SECONDS = 300
MIN_OVERLAP_SECONDS = 0
MAX_OVERLAP_SECONDS = 3600
DEFAULT_LOOKBACK_SECONDS = 86400
DEFAULT_RETENTION_DAYS = 30
MAX_TEXT_CHARS = 2000
MAX_PREVIEW_CHARS = 200
MAX_QUOTE_CHARS = 300
META_DOC_MENTION_WATERMARK = "doc_mention_watermark"

_DOC_URL_RE = re.compile(
    r"https?://[A-Za-z0-9.-]+/(docx|docs|doc|wiki|sheets|base|slides|mindnotes|file)/([A-Za-z0-9_-]{6,100})",
    re.IGNORECASE,
)

# lark.entities.DocFeed.Type
DOC_FEED_TYPE_NAMES = {
    1: "doc",
    2: "sheet",
    3: "bitable",
    4: "mindnote",
    5: "file",
    6: "slide",
    7: "wiki",
    8: "docx",
    9: "folder",
    10: "catalog",
    11: "slides",
    13: "docx",
}

# lark.entities.DocMessage.Type
DOC_MSG_TYPE_NAMES = {
    0: "UNKNOWN_TYPE",
    1: "MENTION",
    2: "COMMENT",
    3: "REPLY",
    4: "SOLVE",
    5: "SHARE",
    6: "REOPEN",
    7: "COMMENT_REACTION",
    8: "TEMPLATE_CARD",
    9: "WITHDRAW",
    10: "CONTENT_REACTION",
    11: "WITHDRAW_CONTENT_REACTION",
}
_DOC_MSG_TYPE_ENUM = {name: num for num, name in DOC_MSG_TYPE_NAMES.items()}

# Non-mention / retraction doc events that must never alert even if stale flags are set.
NON_MENTION_DOC_MSG_TYPES = frozenset((4, 5, 6, 7, 9, 10, 11))

# lark.docs.PushDocFeedRequest.Status
_PUSH_DOC_STATUS_ENUM = {
    "UNKNOWN_STATUS": 0,
    "NEW": 1,
    "UPDATE": 2,
    "DELETE": 3,
    "READ": 4,
    "CREATE": 5,
}
_SKIP_PUSH_STATUSES = frozenset((3, 4))

# lark.entities.FeedCard.Status
_CARD_STATUS_ENUM = {
    "UNKNOWN_STATUS": 0,
    "NORMAL": 1,
    "PENDING_DELETE": 2,
    "DELETED": 3,
    "COOLING_OFF": 4,
}


MAX_TIMESTAMP_SECONDS = 4102444800.0  # 2100-01-01T00:00:00Z


class DocMentionAPIError(RuntimeError):
    """Raised when an upstream API payload returns a non-zero code or explicit error."""


def _int(value, default=0):
    if isinstance(value, bool) or value is None:
        return default
    if isinstance(value, int):
        return value
    if isinstance(value, float):
        return int(value)
    if isinstance(value, str):
        s = value.strip()
        if s and (s.isdecimal() or (s[0] == "-" and s[1:].isdecimal())):
            return int(s)
    return default


def _enum_int(value, names=None):
    if isinstance(value, bool) or value is None:
        return 0
    if isinstance(value, int):
        return value
    if isinstance(value, str):
        s = value.strip()
        if s.isdecimal():
            return int(s)
        if names and s.upper() in names:
            return names[s.upper()]
    return 0


def _timestamp(value, fallback=0):
    for raw in (value, fallback):
        ts = _int(raw)
        if ts > 0:
            if ts > 1e15:
                return ts / 1e9
            if ts > 1e12:
                return ts / 1000.0
            return float(ts)
    return 0.0


def _rfc3339(at):
    try:
        ts = float(at or 0)
    except (TypeError, ValueError):
        ts = 0.0
    if ts <= 0 or ts > MAX_TIMESTAMP_SECONDS:
        ts = time.time()
    try:
        return datetime.fromtimestamp(ts, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    except (OverflowError, OSError, ValueError):
        return datetime.fromtimestamp(time.time(), timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def _clean_str(value, limit=0):
    if value is None or isinstance(value, (dict, list, bool)):
        return ""
    text = str(value).strip()
    if limit > 0 and len(text) > limit:
        return text[:limit].rstrip()
    return text


def normalize_owner_ids(owner_ids):
    """Return a frozenset of non-empty stable owner user/open IDs."""
    if owner_ids is None:
        return frozenset()
    if isinstance(owner_ids, str):
        owner_ids = (owner_ids,)
    out = set()
    for item in owner_ids:
        if isinstance(item, bool) or item is None:
            continue
        s = str(item).strip()
        if s and s != "0":
            out.add(s)
    return frozenset(out)


def normalize_overlap_seconds(value):
    """Clamp overlap window to [MIN_OVERLAP_SECONDS, MAX_OVERLAP_SECONDS]."""
    if isinstance(value, bool) or not isinstance(value, int):
        return DEFAULT_OVERLAP_SECONDS
    if value < MIN_OVERLAP_SECONDS or value > MAX_OVERLAP_SECONDS:
        return DEFAULT_OVERLAP_SECONDS
    return value


def make_dedup_key(doc_token, comment_id="", reply_id=""):
    """Build the canonical deduplication key from `(doc_token, comment_id, reply_id)`."""
    dt = _clean_str(doc_token) or "unknown"
    cid = _clean_str(comment_id) or "doc"
    rid = _clean_str(reply_id) or cid
    return "%s:%s:%s" % (dt, cid, rid)


def doc_mention_thread(event):
    """Canonical inbox thread key `doc:<doc_token>:<anchor>` for a DocMentionEvent."""
    if not isinstance(event, dict):
        return ""
    doc_token = _clean_str(event.get("doc_token")) or "doc"
    anchor = (
        _clean_str(event.get("comment_id"))
        or _clean_str(event.get("block_id"))
        or _clean_str(event.get("doc_message_id"))
        or "mention"
    )
    return "doc:%s:%s" % (doc_token, anchor)


def validate_api_payload(payload, source_name="api"):
    """Validate an API response dict; raises DocMentionAPIError on non-zero code or explicit error.

    Returns a list of non-fatal completeness error markers (e.g. `has_more=True` truncated pagination)
    so callers keep partial results while refusing to advance the scan watermark past un-fetched pages.
    """
    if not isinstance(payload, dict):
        return []
    if "code" in payload:
        raw_code = payload.get("code")
        if raw_code not in (None, 0, "0"):
            msg = _clean_str(payload.get("msg") or payload.get("message") or payload.get("error"), 120)
            detail = "code=%s%s" % (raw_code, (" " + msg) if msg else "")
            raise DocMentionAPIError("%s:%s" % (source_name, detail))
    if payload.get("ok") is False or (payload.get("error") not in (None, "", False)):
        msg = _clean_str(payload.get("error") or payload.get("msg") or payload.get("message"), 120)
        raise DocMentionAPIError("%s:error%s" % (source_name, (":" + msg) if msg else ""))
    incomplete = []
    data = payload.get("data") if isinstance(payload.get("data"), dict) else None
    if payload.get("has_more") is True or (data is not None and data.get("has_more") is True):
        incomplete.append("incomplete_pagination:%s" % source_name)
    items = None
    if data is not None and isinstance(data.get("items"), list):
        items = data["items"]
    elif isinstance(payload.get("items"), list):
        items = payload["items"]
    elif isinstance(payload.get("comments"), list):
        items = payload["comments"]
    if isinstance(items, list):
        for item in items:
            if not isinstance(item, dict):
                continue
            rl = item.get("reply_list") if isinstance(item.get("reply_list"), dict) else {}
            if rl.get("has_more") is True or item.get("reply_more") is True:
                incomplete.append("incomplete_replies:%s" % source_name)
                break
    return incomplete


def extract_doc_feed_ids(payload):
    """Return non-hidden, non-deleted DOC (type=3) feed IDs seen in a PullFeedCardsResponse or PushDocFeedRequest."""
    if not isinstance(payload, dict):
        return []
    if "status" in payload and "docFeed" in payload:
        push_status = _enum_int(payload.get("status"), _PUSH_DOC_STATUS_ENUM)
        if push_status in _SKIP_PUSH_STATUSES:
            return []
    hidden = set()
    found = []
    seen = set()

    def add(fid):
        s = _clean_str(fid)
        if s and s != "0" and s not in hidden and s not in seen:
            seen.add(s)
            found.append(s)

    cards = payload.get("cards")
    if isinstance(cards, list):
        for card in cards:
            if not isinstance(card, dict):
                continue
            ctype = _enum_int(card.get("type"), {"DOC": DOC_CARD_TYPE})
            if ctype != DOC_CARD_TYPE:
                continue
            fid = _clean_str(card.get("id"))
            if not fid or fid == "0":
                continue
            status = _enum_int(card.get("status"), _CARD_STATUS_ENUM)
            if card.get("isHide") is True or status in (2, 3):
                hidden.add(fid)
                continue
            add(fid)
    raw_feeds = payload.get("docFeeds")
    if isinstance(raw_feeds, dict):
        for k, df in raw_feeds.items():
            if isinstance(df, dict):
                add(df.get("id") or k)
    single_feed = payload.get("docFeed")
    if isinstance(single_feed, dict):
        add(single_feed.get("id") or single_feed.get("token"))
    return [fid for fid in found if fid not in hidden]


def _extract_doc_token_from_url(url):
    m = _DOC_URL_RE.search(str(url or ""))
    if not m:
        return "", ""
    kind = m.group(1).lower()
    if kind == "doc":
        kind = "docs"
    return kind, m.group(2)


def _proto_fields(raw):
    """Read length-delimited protobuf fields without requiring generated classes."""
    if not isinstance(raw, (bytes, bytearray, memoryview)):
        return {}
    data = bytes(raw)
    out, i, n = {}, 0, len(data)

    def varint():
        nonlocal i
        shift = value = 0
        while i < n and shift < 70:
            b = data[i]
            i += 1
            value |= (b & 0x7F) << shift
            if not (b & 0x80):
                return value
            shift += 7
        raise ValueError("bad varint")

    try:
        while i < n:
            key = varint()
            number, wire = key >> 3, key & 7
            if wire == 0:
                varint()
                continue
            size = {1: 8, 5: 4}.get(wire)
            if wire == 2:
                size = varint()
            if size is None or i + size > n:
                break
            if wire == 2:
                out[number] = data[i:i + size]
            i += size
    except ValueError:
        pass
    return out


def _proto_string(raw, field_no):
    value = _proto_fields(raw).get(field_no) or b""
    return value if isinstance(value, str) else value.decode("utf-8", "replace")


def _extract_richtext_mentions_and_text(rich):
    """Extract (mention_user_ids, plain_text) from a RichText dict (wire bytes or decoded dicts)."""
    if not isinstance(rich, dict):
        return [], ""
    holder = rich.get("elements")
    dictionary = holder.get("dictionary") if isinstance(holder, dict) else None
    if not isinstance(dictionary, dict):
        return [], ""
    raw_ids = rich.get("elementIds")
    ordered_keys = [k for k in raw_ids if isinstance(k, str) and k in dictionary] if isinstance(raw_ids, list) else []
    listed = set(ordered_keys)
    rest = [k for k in dictionary if k not in listed]
    if not ordered_keys:
        try:
            rest.sort(key=int)
        except (TypeError, ValueError):
            pass
    ordered_keys.extend(rest)

    mentioned = []
    parts = []
    for key in ordered_keys:
        elem = dictionary.get(key)
        if not isinstance(elem, dict):
            continue
        tag = _enum_int(elem.get("tag"), {"TEXT": 1, "P": 3, "AT": 5, "A": 6, "B": 7, "I": 8, "U": 9, "LINK": 17})
        prop = elem.get("property")
        if tag == 5:
            uid, label = "", ""
            if isinstance(prop, (bytes, bytearray, memoryview)):
                uid = _proto_string(prop, 1).strip()
                label = _proto_string(prop, 2)
            elif isinstance(prop, dict):
                uid = _clean_str(prop.get("userId") or prop.get("user_id") or prop.get("open_id"))
                label = _clean_str(prop.get("content") or prop.get("text"))
            if uid and uid not in mentioned:
                mentioned.append(uid)
            if label:
                parts.append(label)
        elif tag in (1, 3, 7, 8, 9, 17):
            text_val = ""
            if isinstance(prop, (bytes, bytearray, memoryview)):
                text_val = _proto_string(prop, 1)
            elif isinstance(prop, dict):
                text_val = _clean_str(prop.get("content") or prop.get("text") or prop.get("url"))
            if text_val:
                parts.append(text_val + ("\n" if tag == 3 else ""))
        elif tag == 6:
            href, title = "", ""
            if isinstance(prop, (bytes, bytearray, memoryview)):
                href = _proto_string(prop, 1).strip()
                title = (_proto_string(prop, 2) or _proto_string(prop, 3)).strip()
            elif isinstance(prop, dict):
                href = _clean_str(prop.get("href") or prop.get("url"))
                title = _clean_str(prop.get("content") or prop.get("textContent"))
            piece = title or href
            if piece:
                parts.append(piece)
    return mentioned, "".join(parts).strip()


def _parse_extra_json(raw_extra):
    if isinstance(raw_extra, dict):
        return raw_extra
    if not isinstance(raw_extra, str) or not raw_extra.strip():
        return {}
    try:
        parsed = json.loads(raw_extra)
        return parsed if isinstance(parsed, dict) else {}
    except (ValueError, TypeError):
        return {}


def _extract_i18n_info(i18n):
    """Extract (mention_user_ids, fallback_text) from DocMessage.i18nInfo."""
    if not isinstance(i18n, dict):
        return [], ""
    mentioned = []
    texts = []

    richtexts = i18n.get("i18nRichtexts")
    if isinstance(richtexts, dict):
        for lang in ("zh_cn", "zh_CN", "en_us", "en_US"):
            rt = richtexts.get(lang)
            if isinstance(rt, dict):
                uids, txt = _extract_richtext_mentions_and_text(rt)
                for u in uids:
                    if u not in mentioned:
                        mentioned.append(u)
                if txt and not texts:
                    texts.append(txt)
        for rt in richtexts.values():
            if isinstance(rt, dict):
                uids, txt = _extract_richtext_mentions_and_text(rt)
                for u in uids:
                    if u not in mentioned:
                        mentioned.append(u)
                if txt and not texts:
                    texts.append(txt)

    for param_map_key in ("textTmplParamsV3", "textTmplParamsV2"):
        param_map = i18n.get(param_map_key)
        if not isinstance(param_map, dict):
            continue
        for entry in param_map.values():
            elems = []
            if isinstance(entry, dict):
                if isinstance(entry.get("tmplParamElementList"), list):
                    elems = entry["tmplParamElementList"]
                else:
                    elems = [entry]
            elif isinstance(entry, list):
                elems = entry
            for el in elems:
                if not isinstance(el, dict):
                    continue
                etype = _enum_int(el.get("type"), {"UNKNOWN": 0, "USER_ID": 1, "TEXT": 2, "I18N_KEY": 3})
                content = _clean_str(el.get("content"))
                if etype == 1 and content and content not in mentioned:
                    mentioned.append(content)

    titles = i18n.get("i18nTitles")
    if not texts and isinstance(titles, dict):
        for lang in ("zh_cn", "zh_CN", "en_us", "en_US"):
            val = _clean_str(titles.get(lang))
            if val:
                texts.append(val)
                break
        if not texts:
            for val in titles.values():
                s = _clean_str(val)
                if s:
                    texts.append(s)
                    break

    return mentioned, texts[0] if texts else ""


def _extra_mention_ids(extra):
    out = []
    if not isinstance(extra, dict):
        return out
    for key in ("mention_user_ids", "mentionUserIds", "at_user_ids", "atUserIds", "mentioned_user_ids", "mentionedUserIds"):
        raw = extra.get(key)
        if isinstance(raw, list):
            for item in raw:
                uid = _clean_str(item.get("user_id") or item.get("open_id") or item.get("id") if isinstance(item, dict) else item)
                if uid and uid not in out:
                    out.append(uid)
        elif isinstance(raw, str) and raw.strip():
            for part in raw.split(","):
                uid = part.strip()
                if uid and uid not in out:
                    out.append(uid)
    for key in ("mention_user_id", "at_user_id", "target_user_id"):
        uid = _clean_str(extra.get(key))
        if uid and uid not in out:
            out.append(uid)
    return out


def extract_doc_feed_mentions(payload, *, owner_ids=()):
    """Parse DOC=3 feed cards, PullFeedCardsResponse, PushDocFeedRequest, or PullDocFeedsByIdsResponse
    into deduplicated DocMentionEvent dicts.

    Safely degrades on unknown, partial, or malformed payloads and never raises.
    """
    if not isinstance(payload, dict):
        return []
    owners = normalize_owner_ids(owner_ids)

    # PushDocFeedRequest status guard: skip DELETE(3) and READ(4).
    if "status" in payload and "docFeed" in payload:
        push_status = _enum_int(payload.get("status"), _PUSH_DOC_STATUS_ENUM)
        if push_status in _SKIP_PUSH_STATUSES:
            return []

    # Collect DOC=3 feed card visibility and metadata when present.
    hidden_feed_ids = set()
    doc_card_timestamps = {}
    cards = payload.get("cards")
    if isinstance(cards, list):
        for card in cards:
            if not isinstance(card, dict):
                continue
            ctype = _enum_int(card.get("type"), {"DOC": DOC_CARD_TYPE})
            if ctype != DOC_CARD_TYPE:
                continue
            fid = _clean_str(card.get("id"))
            if not fid or fid == "0":
                continue
            status = _enum_int(card.get("status"), _CARD_STATUS_ENUM)
            if card.get("isHide") is True or status in (2, 3):
                hidden_feed_ids.add(fid)
                continue
            ts = _timestamp(card.get("updateTimeMs"), card.get("updateTime"))
            if ts > 0:
                doc_card_timestamps[fid] = max(doc_card_timestamps.get(fid, 0.0), ts)

    # Collect DocFeed metadata map.
    doc_feeds = {}
    raw_feeds = payload.get("docFeeds")
    if isinstance(raw_feeds, dict):
        for k, df in raw_feeds.items():
            if isinstance(df, dict):
                fid = _clean_str(df.get("id") or k)
                if fid:
                    doc_feeds[fid] = df
    single_feed = payload.get("docFeed")
    if isinstance(single_feed, dict):
        fid = _clean_str(single_feed.get("id") or single_feed.get("token"))
        if fid:
            doc_feeds[fid] = single_feed

    # Collect DocMessage entries from docMessages and missedDocMessages.
    raw_messages = []
    for bucket_name in ("docMessages", "missedDocMessages"):
        bucket = payload.get(bucket_name)
        if isinstance(bucket, dict):
            for k, dm in bucket.items():
                if isinstance(dm, dict):
                    item = dict(dm)
                    if not item.get("id") and k:
                        item["id"] = str(k)
                    raw_messages.append(item)
        elif isinstance(bucket, list):
            for dm in bucket:
                if isinstance(dm, dict):
                    raw_messages.append(dm)

    events = []
    seen_keys = set()
    for dm in raw_messages:
        msg_id = _clean_str(dm.get("id"))
        feed_id = _clean_str(dm.get("docFeedId"))
        if not feed_id and len(doc_feeds) == 1:
            feed_id = next(iter(doc_feeds))
        if feed_id and feed_id in hidden_feed_ids:
            continue

        msg_type = _enum_int(dm.get("type"), _DOC_MSG_TYPE_ENUM)
        if msg_type in NON_MENTION_DOC_MSG_TYPES:
            continue

        sender_id = _clean_str(dm.get("fromId") or dm.get("from_id"))
        if owners and sender_id and sender_id in owners:
            continue

        extra = _parse_extra_json(dm.get("extra"))
        rt_uids, rt_text = _extract_richtext_mentions_and_text(dm.get("richText"))
        i18n_uids, i18n_text = _extract_i18n_info(dm.get("i18nInfo"))
        extra_uids = _extra_mention_ids(extra)

        all_mentioned = []
        for uid in rt_uids + i18n_uids + extra_uids:
            if uid and uid not in all_mentioned:
                all_mentioned.append(uid)

        is_at_me = dm.get("isAtMe") is True
        structured_match = bool(owners and any(uid in owners for uid in all_mentioned))

        # Strict mention admission: require server-verified isAtMe or a structured user ID match.
        # Plain text "@Name" without a structured signal never passes.
        if not is_at_me and not structured_match:
            continue

        df = doc_feeds.get(feed_id) or {}
        doc_url = _clean_str(df.get("url") or extra.get("url") or extra.get("doc_url") or extra.get("docUrl"))
        url_kind, url_token = _extract_doc_token_from_url(doc_url)
        doc_token = _clean_str(df.get("token") or extra.get("doc_token") or extra.get("docToken") or url_token or feed_id)
        if not doc_token:
            continue
        doc_type = (
            _clean_str(df.get("strType")).lower()
            or DOC_FEED_TYPE_NAMES.get(_enum_int(df.get("type")), "")
            or url_kind
            or "doc"
        )
        doc_title = _clean_str(df.get("title") or extra.get("doc_title") or extra.get("title")) or doc_token

        comment_id = _clean_str(extra.get("comment_id") or extra.get("commentId"))
        reply_id = _clean_str(extra.get("reply_id") or extra.get("replyId"))
        if comment_id or reply_id:
            dedup_key = make_dedup_key(doc_token, comment_id or "comment", reply_id or comment_id)
        elif msg_id:
            dedup_key = make_dedup_key(doc_token, "doc_msg", msg_id)
        else:
            continue
        if dedup_key in seen_keys:
            continue
        seen_keys.add(dedup_key)

        body_text = _clean_str(rt_text or dm.get("content") or i18n_text, MAX_TEXT_CHARS)
        quote_text = _clean_str(extra.get("quote") or extra.get("quote_text"), MAX_QUOTE_CHARS)
        at = _timestamp(
            dm.get("updateTime") or dm.get("createTime"),
            df.get("updateTime") or doc_card_timestamps.get(feed_id, 0),
        )
        event_type = {1: "mention", 2: "comment", 3: "reply"}.get(msg_type, "mention")
        matched_ids = [u for u in all_mentioned if not owners or u in owners]
        if not matched_ids and is_at_me and owners:
            matched_ids = sorted(owners)[:1]

        events.append({
            "dedup_key": dedup_key,
            "doc_token": doc_token,
            "doc_type": doc_type,
            "doc_title": doc_title,
            "doc_url": doc_url,
            "source": "doc_feed",
            "comment_id": comment_id,
            "reply_id": reply_id,
            "block_id": "",
            "doc_message_id": msg_id,
            "sender_id": sender_id,
            "sender_name": _clean_str(extra.get("sender_name") or extra.get("from_name")),
            "mentioned_ids": matched_ids,
            "quote": quote_text,
            "text": body_text,
            "at": at,
            "event_type": event_type,
            "is_solved": False,
        })

    events.sort(key=lambda e: (e["at"], e["dedup_key"]))
    return events


def _extract_comment_elements(content):
    """Extract (mentioned_user_ids, plain_text) from a Feishu comment reply content object."""
    if not isinstance(content, dict):
        return [], _clean_str(content, MAX_TEXT_CHARS)
    elements = content.get("elements")
    if not isinstance(elements, list):
        return [], _clean_str(content.get("text"), MAX_TEXT_CHARS)
    mentioned = []
    parts = []
    for el in elements:
        if not isinstance(el, dict):
            continue
        etype = _clean_str(el.get("type")).lower()
        person = el.get("person") if isinstance(el.get("person"), dict) else None
        mention_user = el.get("mention_user") if isinstance(el.get("mention_user"), dict) else None
        if etype == "person" or person is not None:
            p = person or {}
            uid = _clean_str(p.get("user_id") or p.get("open_id") or p.get("id"))
            if uid and uid not in mentioned:
                mentioned.append(uid)
            label = _clean_str(p.get("name") or p.get("display_name"))
            parts.append("@" + label if label else "@user")
            continue
        if mention_user is not None:
            uid = _clean_str(mention_user.get("user_id") or mention_user.get("open_id") or mention_user.get("id"))
            if uid and uid not in mentioned:
                mentioned.append(uid)
            label = _clean_str(mention_user.get("name"))
            parts.append("@" + label if label else "@user")
            continue
        text_run = el.get("text_run") if isinstance(el.get("text_run"), dict) else None
        if text_run is not None:
            txt = text_run.get("text")
            if isinstance(txt, str):
                parts.append(txt)
            continue
        docs_link = el.get("docs_link") if isinstance(el.get("docs_link"), dict) else None
        if docs_link is not None:
            url = _clean_str(docs_link.get("url"))
            if url:
                parts.append(url)
            continue
        txt = el.get("text")
        if isinstance(txt, str):
            parts.append(txt)
    return mentioned, _clean_str("".join(parts), MAX_TEXT_CHARS)


def extract_comment_mentions(doc_meta, comments_payload, owner_ids, *, since=0.0, include_solved=False):
    """Extract structured `@mention` events (`person.user_id`) from Feishu document comment/reply payloads.

    Supports OpenAPI / lark-cli drive comment list responses (`data.items`, `items`, `comments`, or list).
    Plain text `@name` without a structured `person.user_id` element is ignored.
    """
    owners = normalize_owner_ids(owner_ids)
    if not owners:
        return []
    meta = doc_meta if isinstance(doc_meta, dict) else {}
    doc_url = _clean_str(meta.get("url") or meta.get("doc_url"))
    url_kind, url_token = _extract_doc_token_from_url(doc_url)
    doc_token = _clean_str(meta.get("token") or meta.get("doc_token") or meta.get("file_token") or url_token)
    if not doc_token:
        return []
    doc_title = _clean_str(meta.get("title") or meta.get("doc_title")) or doc_token
    doc_type = _clean_str(meta.get("doc_type") or meta.get("file_type") or meta.get("kind") or url_kind).lower() or "docx"

    raw_items = None
    if isinstance(comments_payload, list):
        raw_items = comments_payload
    elif isinstance(comments_payload, dict):
        data = comments_payload.get("data") if isinstance(comments_payload.get("data"), dict) else comments_payload
        for key in ("items", "comments", "comment_list"):
            if isinstance(data.get(key), list):
                raw_items = data[key]
                break
    if not isinstance(raw_items, list):
        return []

    since_ts = float(since or 0.0)
    events = []
    seen_keys = set()
    for comment in raw_items:
        if not isinstance(comment, dict):
            continue
        is_solved = bool(comment.get("is_solved"))
        if is_solved and not include_solved:
            continue
        comment_id = _clean_str(comment.get("comment_id") or comment.get("id"))
        if not comment_id:
            continue
        quote = _clean_str(comment.get("quote"), MAX_QUOTE_CHARS)
        comment_at = _timestamp(comment.get("update_time"), comment.get("create_time"))

        reply_list = comment.get("reply_list")
        replies = None
        if isinstance(reply_list, dict) and isinstance(reply_list.get("replies"), list):
            replies = reply_list["replies"]
        elif isinstance(comment.get("replies"), list):
            replies = comment["replies"]
        elif isinstance(comment.get("content"), dict):
            replies = [comment]
        if not replies:
            continue

        for idx, reply in enumerate(replies):
            if not isinstance(reply, dict):
                continue
            raw_reply_id = _clean_str(reply.get("reply_id") or reply.get("id"))
            # Align root comments without an explicit reply_id with DOC=3 feed dedup (`token:comment:comment`).
            reply_id = raw_reply_id or (comment_id if idx == 0 else ("r%d" % idx))
            sender_id = _clean_str(reply.get("user_id") or reply.get("open_id") or comment.get("user_id"))
            if sender_id and sender_id in owners:
                continue
            mentioned, text = _extract_comment_elements(reply.get("content"))
            matched = [uid for uid in mentioned if uid in owners]
            if not matched:
                continue
            at = _timestamp(reply.get("update_time") or reply.get("create_time"), comment_at)
            if since_ts > 0 and at > 0 and at < since_ts:
                continue
            dedup_key = make_dedup_key(doc_token, comment_id, reply_id)
            if dedup_key in seen_keys:
                continue
            seen_keys.add(dedup_key)
            events.append({
                "dedup_key": dedup_key,
                "doc_token": doc_token,
                "doc_type": doc_type,
                "doc_title": doc_title,
                "doc_url": doc_url,
                "source": "doc_comment",
                "comment_id": comment_id,
                "reply_id": reply_id,
                "block_id": "",
                "doc_message_id": "",
                "sender_id": sender_id,
                "sender_name": _clean_str(reply.get("user_name") or reply.get("sender_name")),
                "mentioned_ids": matched,
                "quote": quote,
                "text": text,
                "at": at,
                "event_type": "reply" if idx > 0 else "comment",
                "is_solved": is_solved,
            })

    events.sort(key=lambda e: (e["at"], e["dedup_key"]))
    return events


def _extract_client_vars_block_mentions(text_obj, owners):
    """Extract structured user mentions from a Feishu client_vars block text object (supports numeric and ou_* IDs)."""
    if not isinstance(text_obj, dict):
        return [], ""
    pool = (text_obj.get("apool") or {}).get("numToAttrib")
    initial = text_obj.get("initialAttributedTexts")
    if not isinstance(pool, dict) or not isinstance(initial, dict):
        return [], ""
    contents = initial.get("text")
    if not isinstance(contents, dict):
        return [], ""

    mentioned = []
    for pair in pool.values():
        if not (isinstance(pair, list) and len(pair) >= 2 and str(pair[0]) == "inline-component"):
            continue
        try:
            comp = json.loads(str(pair[1]))
        except (ValueError, TypeError):
            continue
        if not isinstance(comp, dict) or str(comp.get("type") or "") != "user":
            continue
        data = comp.get("data") if isinstance(comp.get("data"), dict) else {}
        for key in ("uid", "open_id", "user_id"):
            uid = _clean_str(data.get(key))
            if uid and uid in owners and uid not in mentioned:
                mentioned.append(uid)

    if not mentioned:
        return [], ""
    plain = "".join(str(v or "") for _, v in sorted(contents.items(), key=lambda kv: str(kv[0]))).strip()
    return mentioned, _clean_str(plain, MAX_TEXT_CHARS)


def _extract_openapi_block_elements(block):
    """Extract (mentioned_user_ids, plain_text) from a Feishu OpenAPI docx block (body or table cell)."""
    if not isinstance(block, dict):
        return [], ""
    mentioned = []
    parts = []
    text_containers = (
        "text", "heading1", "heading2", "heading3", "heading4", "heading5",
        "heading6", "heading7", "heading8", "heading9", "bullet", "ordered",
        "todo", "quote", "callout", "page",
    )
    for key in text_containers:
        container = block.get(key)
        if not isinstance(container, dict):
            continue
        elements = container.get("elements")
        if not isinstance(elements, list):
            continue
        for el in elements:
            if not isinstance(el, dict):
                continue
            mu = el.get("mention_user")
            if isinstance(mu, dict):
                uid = _clean_str(mu.get("user_id") or mu.get("open_id") or mu.get("id"))
                if uid and uid not in mentioned:
                    mentioned.append(uid)
                parts.append("@user")
            tr = el.get("text_run")
            if isinstance(tr, dict) and isinstance(tr.get("content"), str):
                parts.append(tr["content"])
    return mentioned, _clean_str("".join(parts), MAX_TEXT_CHARS)


def extract_body_mentions(doc_payload, owner_ids, *, doc_meta=None, since=0.0):
    """Extract structured `@mention` events from docx body and table blocks.

    Supports both:
    - LarkX `read_document()` payloads (`{"blocks": {...}, "token": ...}`), including table cells.
    - Feishu OpenAPI docx blocks payloads (`{"items": [...]}` or `{"data": {"items": [...]}}`).
    """
    owners = normalize_owner_ids(owner_ids)
    if not owners or not isinstance(doc_payload, dict):
        return []

    meta = dict(doc_meta) if isinstance(doc_meta, dict) else {}
    doc_url = _clean_str(doc_payload.get("url") or meta.get("url") or meta.get("doc_url"))
    url_kind, url_token = _extract_doc_token_from_url(doc_url)
    doc_token = _clean_str(
        doc_payload.get("token") or meta.get("token") or meta.get("doc_token") or meta.get("file_token") or url_token
    )
    if not doc_token:
        return []
    doc_title = _clean_str(doc_payload.get("title") or meta.get("title") or meta.get("doc_title")) or doc_token
    doc_type = _clean_str(doc_payload.get("kind") or meta.get("doc_type") or url_kind).lower() or "docx"
    doc_at = _timestamp(
        doc_payload.get("update_at") or meta.get("update_at") or meta.get("update_time"),
        meta.get("create_time"),
    )
    since_ts = float(since or 0.0)
    if since_ts > 0 and doc_at > 0 and doc_at < since_ts:
        return []

    events = []
    seen_keys = set()

    # Format 1: LarkX client_vars block_map.
    blocks_map = doc_payload.get("blocks")
    if isinstance(blocks_map, dict):
        table_cell_children = set()
        for blk in blocks_map.values():
            if not isinstance(blk, dict):
                continue
            d = blk.get("data") if isinstance(blk.get("data"), dict) else {}
            if str(d.get("type") or "") == "table_cell":
                for cid in d.get("children") if isinstance(d.get("children"), list) else ():
                    table_cell_children.add(str(cid))

        for bid, blk in blocks_map.items():
            if not isinstance(blk, dict):
                continue
            d = blk.get("data") if isinstance(blk.get("data"), dict) else {}
            if d.get("hidden") is True:
                continue
            matched, text = _extract_client_vars_block_mentions(d.get("text"), owners)
            if not matched:
                continue
            block_id = _clean_str(blk.get("id") or bid)
            if not block_id:
                continue
            scope = "table" if block_id in table_cell_children else "body"
            dedup_key = make_dedup_key(doc_token, scope, block_id)
            if dedup_key in seen_keys:
                continue
            seen_keys.add(dedup_key)
            events.append({
                "dedup_key": dedup_key,
                "doc_token": doc_token,
                "doc_type": doc_type,
                "doc_title": doc_title,
                "doc_url": doc_url,
                "source": "doc_body",
                "comment_id": "",
                "reply_id": "",
                "block_id": block_id,
                "doc_message_id": "",
                "sender_id": _clean_str(meta.get("edit_user_id") or meta.get("owner_id")),
                "sender_name": _clean_str(meta.get("edit_user_name") or doc_payload.get("owner_name")),
                "mentioned_ids": matched,
                "quote": "",
                "text": text,
                "at": doc_at,
                "event_type": "body_mention",
                "is_solved": False,
            })

    # Format 2: Feishu OpenAPI docx blocks list (`items` / `data.items`).
    data_obj = doc_payload.get("data") if isinstance(doc_payload.get("data"), dict) else doc_payload
    items = data_obj.get("items") if isinstance(data_obj.get("items"), list) else None
    if isinstance(items, list):
        table_cell_ids = {
            _clean_str(b.get("block_id"))
            for b in items
            if isinstance(b, dict) and _int(b.get("block_type")) == 32
        }
        for blk in items:
            if not isinstance(blk, dict):
                continue
            block_id = _clean_str(blk.get("block_id"))
            if not block_id:
                continue
            mentioned, text = _extract_openapi_block_elements(blk)
            matched = [uid for uid in mentioned if uid in owners]
            if not matched:
                continue
            parent_id = _clean_str(blk.get("parent_id"))
            scope = "table" if parent_id in table_cell_ids else "body"
            dedup_key = make_dedup_key(doc_token, scope, block_id)
            if dedup_key in seen_keys:
                continue
            seen_keys.add(dedup_key)
            events.append({
                "dedup_key": dedup_key,
                "doc_token": doc_token,
                "doc_type": doc_type,
                "doc_title": doc_title,
                "doc_url": doc_url,
                "source": "doc_body",
                "comment_id": "",
                "reply_id": "",
                "block_id": block_id,
                "doc_message_id": "",
                "sender_id": _clean_str(meta.get("edit_user_id") or meta.get("owner_id")),
                "sender_name": _clean_str(meta.get("edit_user_name") or meta.get("owner_name")),
                "mentioned_ids": matched,
                "quote": "",
                "text": text,
                "at": doc_at,
                "event_type": "body_mention",
                "is_solved": False,
            })

    events.sort(key=lambda e: (e["at"], e["dedup_key"]))
    return events


class FileMentionState:
    """Atomic JSON file persistence for standalone zero-token doc mention scanning."""

    def __init__(self, path):
        self.path = str(path)
        self._watermark = 0.0
        self._seen = {}
        self._load()

    def _load(self):
        if not os.path.exists(self.path):
            return
        try:
            with open(self.path, encoding="utf-8") as f:
                data = json.load(f)
        except (OSError, ValueError):
            return
        if not isinstance(data, dict):
            return
        try:
            self._watermark = max(0.0, float(data.get("watermark") or 0.0))
        except (TypeError, ValueError):
            self._watermark = 0.0
        seen = data.get("seen")
        if isinstance(seen, dict):
            for k, v in seen.items():
                if isinstance(k, str) and k:
                    try:
                        self._seen[k] = float(v)
                    except (TypeError, ValueError):
                        self._seen[k] = 0.0

    def save(self):
        parent = os.path.dirname(os.path.abspath(self.path))
        os.makedirs(parent, exist_ok=True)
        payload = {"version": 1, "watermark": self._watermark, "seen": self._seen}
        fd, tmp_path = tempfile.mkstemp(prefix=".doc-mentions-", suffix=".tmp", dir=parent)
        try:
            os.chmod(tmp_path, 0o600)
            with os.fdopen(fd, "w", encoding="utf-8") as f:
                json.dump(payload, f, ensure_ascii=False, sort_keys=True)
            os.replace(tmp_path, self.path)
        except Exception:
            try:
                os.unlink(tmp_path)
            except OSError:
                pass
            raise

    def watermark(self):
        return self._watermark

    def set_watermark(self, value):
        self._watermark = max(self._watermark, float(value or 0.0))

    def has(self, dedup_key):
        return str(dedup_key) in self._seen

    def record(self, event, seen_at):
        key = str(event["dedup_key"])
        if key in self._seen:
            return False
        self._seen[key] = float(seen_at)
        return True

    def prune(self, before_at):
        cutoff = float(before_at)
        stale = [k for k, ts in self._seen.items() if ts > 0 and ts < cutoff]
        for k in stale:
            del self._seen[k]
        return len(stale)


class StoreMentionState:
    """Account-isolated adapter persisting doc mention dedup state and watermark in LarkX's SQLite Store."""

    def __init__(self, store, account_id):
        acct = _clean_str(account_id)
        if not acct:
            raise ValueError("account_id is required for StoreMentionState")
        self._store = store
        self._account_id = acct
        self._watermark_key = "%s:%s" % (META_DOC_MENTION_WATERMARK, acct)

    def watermark(self):
        raw = self._store.get_meta(self._watermark_key, "0")
        try:
            return max(0.0, float(raw or 0.0))
        except (TypeError, ValueError):
            return 0.0

    def set_watermark(self, value):
        cur = self.watermark()
        nxt = max(cur, float(value or 0.0))
        self._store.set_meta(self._watermark_key, "%.6f" % nxt)

    def has(self, dedup_key):
        return self._store.has_doc_mention(self._account_id, dedup_key)

    def record(self, event, seen_at):
        return self._store.add_doc_mention(self._account_id, event, seen_at)

    def prune(self, before_at):
        return self._store.prune_doc_mentions(before_at, account_id=self._account_id)

    def save(self):
        pass


class DocMentionScanner:
    """Zero-token incremental scanner combining DOC=3 feed events, comments/replies, and doc body/table mentions."""

    def __init__(
        self,
        state,
        owner_ids,
        *,
        overlap_seconds=DEFAULT_OVERLAP_SECONDS,
        lookback_seconds=DEFAULT_LOOKBACK_SECONDS,
        retention_days=DEFAULT_RETENTION_DAYS,
    ):
        self.state = state
        self.owner_ids = normalize_owner_ids(owner_ids)
        self.overlap_seconds = normalize_overlap_seconds(overlap_seconds)
        self.lookback_seconds = max(0, int(lookback_seconds or 0))
        self.retention_days = max(1, int(retention_days or DEFAULT_RETENTION_DAYS))

    def scan(
        self,
        *,
        docs=None,
        list_docs=None,
        list_comments=None,
        read_body=None,
        feed_payloads=None,
        feed_events=None,
        include_solved=False,
        now=None,
    ):
        """Run one bounded incremental scan with overlap window and persistent dedup.

        Watermark advances only when zero source errors occur, so transient failures never skip mentions.
        """
        ts_now = float(time.time() if now is None else now)
        prev_watermark = self.state.watermark()
        if prev_watermark > 0:
            scan_since = max(0.0, prev_watermark - self.overlap_seconds)
        else:
            scan_since = max(0.0, ts_now - self.lookback_seconds) if self.lookback_seconds > 0 else 0.0

        candidates = []
        errors = []
        checked_docs = 0

        for ev in feed_events or ():
            if isinstance(ev, dict) and ev.get("dedup_key"):
                candidates.append(ev)

        for payload in feed_payloads or ():
            try:
                errors.extend(validate_api_payload(payload, "feed"))
                candidates.extend(extract_doc_feed_mentions(payload, owner_ids=self.owner_ids))
            except Exception as exc:
                errors.append("feed:%s" % type(exc).__name__)

        doc_list = list(docs or ())
        if list_docs is not None:
            try:
                fetched_docs = list_docs(scan_since)
                if isinstance(fetched_docs, dict):
                    errors.extend(validate_api_payload(fetched_docs, "list_docs"))
                    fetched_docs = fetched_docs.get("hits") or fetched_docs.get("items") or []
                doc_list.extend(d for d in (fetched_docs or ()) if isinstance(d, dict))
            except Exception as exc:
                errors.append("list_docs:%s" % type(exc).__name__)

        seen_doc_tokens = set()
        for doc_meta in doc_list:
            token = _clean_str(doc_meta.get("token") or doc_meta.get("doc_token") or doc_meta.get("file_token"))
            if not token or token in seen_doc_tokens:
                continue
            seen_doc_tokens.add(token)
            checked_docs += 1
            if list_comments is not None:
                try:
                    comments_payload = list_comments(doc_meta)
                    if comments_payload is not None:
                        errors.extend(validate_api_payload(comments_payload, "comments:" + token))
                        candidates.extend(
                            extract_comment_mentions(
                                doc_meta,
                                comments_payload,
                                self.owner_ids,
                                since=scan_since,
                                include_solved=include_solved,
                            )
                        )
                except Exception as exc:
                    errors.append("comments:%s:%s" % (token, type(exc).__name__))
            if read_body is not None:
                try:
                    body_payload = read_body(doc_meta)
                    if body_payload is not None:
                        errors.extend(validate_api_payload(body_payload, "body:" + token))
                        candidates.extend(
                            extract_body_mentions(
                                body_payload,
                                self.owner_ids,
                                doc_meta=doc_meta,
                                since=scan_since,
                            )
                        )
                except Exception as exc:
                    errors.append("body:%s:%s" % (token, type(exc).__name__))

        candidates.sort(key=lambda e: (float(e.get("at") or 0.0), str(e.get("dedup_key") or "")))
        new_events = []
        skipped_duplicates = 0
        max_event_at = 0.0
        for ev in candidates:
            ev_at = float(ev.get("at") or 0.0)
            if scan_since > 0 and ev_at > 0 and ev_at < scan_since:
                continue
            if ev_at > max_event_at:
                max_event_at = ev_at
            key = str(ev.get("dedup_key") or "")
            if not key:
                continue
            if self.state.record(ev, ts_now):
                new_events.append(ev)
            else:
                skipped_duplicates += 1

        if not errors:
            self.state.set_watermark(max(ts_now, max_event_at))
        self.state.prune(ts_now - self.retention_days * 86400)
        self.state.save()

        return {
            "changed": bool(new_events),
            "new_events": new_events,
            "skipped_duplicates": skipped_duplicates,
            "checked_docs": checked_docs,
            "scan_since": scan_since,
            "watermark": self.state.watermark(),
            "errors": errors,
        }


def format_doc_mention_inbox_thing(event, *, rules=""):
    """Format one DocMentionEvent as a read-only Persona inbox.collect item (kind='mention')."""
    doc_token = _clean_str(event.get("doc_token")) or "doc"
    doc_title = _clean_str(event.get("doc_title")) or doc_token
    doc_url = _clean_str(event.get("doc_url"))
    comment_id = _clean_str(event.get("comment_id"))
    reply_id = _clean_str(event.get("reply_id"))
    block_id = _clean_str(event.get("block_id"))
    doc_message_id = _clean_str(event.get("doc_message_id"))
    anchor = comment_id or block_id or doc_message_id or "mention"
    thread = "doc:%s:%s" % (doc_token, anchor)
    last_id = reply_id or doc_message_id or block_id or comment_id or event.get("dedup_key") or anchor

    sender_id = _clean_str(event.get("sender_id"))
    sender_name = _clean_str(event.get("sender_name")) or sender_id or "飞书用户"
    text = _clean_str(event.get("text"), MAX_TEXT_CHARS)
    quote = _clean_str(event.get("quote"), MAX_QUOTE_CHARS)
    preview = (text or ("在云文档「%s」中 @ 了你" % doc_title))[:MAX_PREVIEW_CHARS]

    ctx_lines = ["云文档：%s" % doc_title]
    if doc_url:
        ctx_lines.append("链接：%s" % doc_url)
    if quote:
        ctx_lines.append("引用片段：%s" % quote)
    if text:
        ctx_lines.append("%s：%s" % (sender_name, text))
    else:
        ctx_lines.append("%s 在文档中 @ 了你" % sender_name)

    tags = [{"key": "doc", "value": doc_token, "name": doc_title}]
    if comment_id:
        tags.append({"key": "comment", "value": comment_id, "name": comment_id})
    if sender_id:
        tags.append({"key": "sender", "value": sender_id, "name": sender_name})

    comment_url = doc_url
    if doc_url and comment_id and "comment_id=" not in doc_url:
        sep = "&" if "?" in doc_url else "?"
        comment_url = "%s%scomment_id=%s" % (doc_url, sep, comment_id)

    extra = {
        "rule_tier": "action",
        "source": _clean_str(event.get("source")) or "doc_feed",
        "doc_token": doc_token,
        "doc_type": _clean_str(event.get("doc_type")) or "doc",
        "dedup_key": _clean_str(event.get("dedup_key")),
    }
    if doc_url:
        extra["doc_url"] = doc_url
    if comment_id:
        extra["comment_id"] = comment_id
    if reply_id:
        extra["reply_id"] = reply_id
    if block_id:
        extra["block_id"] = block_id

    thing = {
        "thread": thread,
        "kind": "mention",
        "title": "云文档：%s" % doc_title,
        "sender": sender_name,
        "label": "云文档中 @ 了你",
        "preview": preview,
        "context": "\n".join(ctx_lines),
        "at": _rfc3339(event.get("at")),
        "last": str(last_id),
        "can_reply": False,
        "tier": "action",
        "why": "规则：云文档评论提到了你",
        "tags": tags,
        "extra": extra,
    }
    if comment_url:
        thing["url"] = comment_url
    if text:
        thing["last_text"] = text
    if rules:
        thing["rules"] = rules
    return thing


def main(argv=None):
    """Standalone zero-token diff-gate CLI for scanning Feishu doc mentions from JSON payloads.

    Exits 0 silently (empty stdout) when no new mentions are found unless `--always-print` is passed.
    """
    parser = argparse.ArgumentParser(description="Zero-token Feishu cloud document @mention diff gate")
    parser.add_argument("--state-file", required=True, help="Path to persistent JSON dedup/watermark state file")
    parser.add_argument("--owner-id", action="append", default=[], help="Owner user_id or open_id (repeatable)")
    parser.add_argument("--input-json", required=True, help="Path to JSON snapshot containing feed_payloads/docs/comments/bodies")
    parser.add_argument("--overlap-seconds", type=int, default=DEFAULT_OVERLAP_SECONDS)
    parser.add_argument("--lookback-seconds", type=int, default=DEFAULT_LOOKBACK_SECONDS)
    parser.add_argument("--now", type=float, default=None, help="Optional epoch timestamp override for deterministic runs")
    parser.add_argument("--always-print", action="store_true", help="Print JSON summary even when no new mentions exist")
    args = parser.parse_args(argv)

    with open(args.input_json, encoding="utf-8") as f:
        bundle = json.load(f)
    if not isinstance(bundle, dict):
        raise SystemExit("input JSON must be an object")

    state = FileMentionState(args.state_file)
    scanner = DocMentionScanner(
        state,
        args.owner_id,
        overlap_seconds=args.overlap_seconds,
        lookback_seconds=args.lookback_seconds,
    )
    comments_by_token = bundle.get("comments_by_token") if isinstance(bundle.get("comments_by_token"), dict) else {}
    bodies_by_token = bundle.get("bodies_by_token") if isinstance(bundle.get("bodies_by_token"), dict) else {}
    docs_list = bundle.get("docs") if isinstance(bundle.get("docs"), list) else []
    feed_payloads = bundle.get("feed_payloads") if isinstance(bundle.get("feed_payloads"), list) else []

    result = scanner.scan(
        docs=docs_list,
        list_comments=lambda d: comments_by_token.get(d.get("token") or d.get("doc_token") or ""),
        read_body=lambda d: bodies_by_token.get(d.get("token") or d.get("doc_token") or ""),
        feed_payloads=feed_payloads,
        now=args.now,
    )
    if result["errors"]:
        sys.stdout.write(json.dumps(result, ensure_ascii=False) + "\n")
        sys.stderr.write("doc_mentions scan errors: %s\n" % ", ".join(result["errors"]))
        return 1
    if result["changed"] or args.always_print:
        sys.stdout.write(json.dumps(result, ensure_ascii=False) + "\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
