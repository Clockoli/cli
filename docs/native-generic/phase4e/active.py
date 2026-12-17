"""Offline, private, no label or provider interface. Frozen v4 inputs only."""
import hashlib
import json
import math
import re
import sqlite3
from bisect import bisect_right
from collections import defaultdict
from datetime import datetime, timedelta, timezone
from zoneinfo import ZoneInfo


def read(p):
    return json.loads(p.read_bytes())


def sha(b):
    return hashlib.sha256(b).hexdigest()


def require(value):
    if not value:
        raise ValueError("source or authorization invariant violated")


def stamp(s):
    return datetime.fromisoformat(s.replace("Z", "+00:00")).timestamp()


def checked(p, digest):
    require(p.is_file() and not p.is_symlink() and sha(p.read_bytes()) == digest)


def db(p):
    return sqlite3.connect(p.as_uri() + "?mode=ro&immutable=1", uri=True)


def clean(text, deny, limit):
    # Defense in depth after the native gate. Never project raw context.
    text = re.sub(r"(?i)(?:\b[a-z]+://\S+|(?:^|(?<=[\s`'\"(]))(?:~?/|[a-z]:\\|\\\\)\S+|"
                  r"[\w.+-]+@[\w.-]+|@[\w-]+|[0-9a-f]{8}-[0-9a-f-]{27}|[0-9a-f]{12,}|"
                  r"(?:session|process|thread|run|call|turn|proc|user|actor|login)[_:= -]+[\w.-]{5,})",
                  "[hidden]", text)
    text = re.sub(r"(?i)(?:[a-z][\w+.-]*://\S*|(?:[\w.-]+/){2,}[\w./-]*|[a-z0-9+/._=-]{50,}|"
                  r"(?:bearer|api[_-]?key|secret|access[_-]?token)\s*[:= ]\s*[^\s]{6,}|"
                  r"\b(?:\d{1,3}\.){3}\d{1,3}\b)", "[hidden]", text)
    text = deny.sub("[private]", text)
    text = " ".join(text.split())
    return text.encode()[:limit].decode(errors="ignore")


def catalogue(bridge, window, deny):
    manifest = bridge / (window["nonce"] + ".manifest.json")
    checked(manifest, window["manifest"])
    m = read(manifest)
    require(m["repository"] == window["repo"])
    root = bridge / window["nonce"]
    records, actors, seen = defaultdict(list), set(), set()
    for name, digest in m["files"].items():
        f = root / name
        require(f.resolve().is_relative_to(root) and f.resolve() == f)
        checked(f, digest)
        if not name.startswith("times/") or f.suffix != ".jsonl":
            continue
        for line in f.read_bytes().splitlines():
            r = json.loads(line)
            a, t = r["activity"], r["work_item"]
            if a["state"] != "completed":
                continue
            require(r["id"] not in seen)
            seen.add(r["id"])
            actors.add((r["actor"]["kind"], r["actor"]["id"]))
            start, end = stamp(a["started_at"]), stamp(a["ended_at"])
            require(start < end)
            known = max(end, stamp(r["created_at"]), stamp(r["updated_at"]))
            key = "T" + sha(t["url"].encode())[:32]
            records[key].append((known, start, end, clean(t["title"], deny, 500)))
    require(len(actors) == 1 and records)
    return {k: sorted(v) for k, v in records.items()}


def native_index(root, native, catalog):
    terminals = defaultdict(list)
    hermes = db(native / "hermes/state.db")
    for sid, ts in hermes.execute("select session_id,timestamp from messages where "
                                  "role='user' or (role='assistant' and finish_reason='stop') order by timestamp"):
        terminals[sid].append(ts)
    hermes.close()
    index = {}
    for f in sorted(root.glob("run????/port/batch/preflight-trace-v4.json")):
        port, run = f.parents[1], f.parents[2]
        retrieval = f.with_name("retrieval-frozen-v2.json")
        trace, raw = read(f), read(retrieval)
        checked(port / "activity.sqlite", trace["activity_index_sha256"])
        checked(retrieval, trace["retrieval_sha256"])
        checked(run / "manifest.json", raw["task_manifest_sha256"])
        require(set(raw["tasks"]) == set(catalog))
        require(all(t=="T"+sha(v["canonical_url"].encode())[:32] for t,v in raw["tasks"].items()))
        require(all(t["kind"] in ("direct_implementation", "direct_review_or_investigation")
                    for t in trace["deterministic"]))
        inv = read(run.with_suffix(".json"))
        con = db(port / "activity.sqlite")
        for alias, src, utc, finish, agent, logical in con.execute(
                "select activity_alias,source_id,utc,native_end,agent,logical_alias from activities"):
            sid = inv[src]["native_session_id"]
            require(inv[src]["agent"] == agent and agent in ("codex", "hermes", "claude", "opencode"))
            ts = stamp(utc)
            when = max(ts, stamp(finish)) if finish else ts
            basis = "native" if finish else "event"
            if agent == "hermes" and not finish:
                timeline = terminals[sid]
                j = bisect_right(timeline, ts + .001)
                if j < len(timeline):
                    when, basis = timeline[j], "next boundary"
            index[run.name, alias] = (agent, logical, ts, when, basis)
        con.close()
    return index


def project(root, native, catalog, deny):
    idx = native_index(root, native, catalog)
    events, segment = [], {}
    for line in (root / "active.jsonl").open():
        e = json.loads(line)
        k = (e["Run"], e["Alias"])
        a = e["Active"]
        agent, logical, ts, when, basis = idx[k]
        grant = set(a["Allowed"] or [])
        reason = a["Reason"]
        if deny.search(a["Text"]):
            grant, reason = set(), "local exclusion"
        text = clean(a["Text"], deny, 16384) if grant else ""
        if grant and not text:
            grant, reason = set(), "redaction"
        session = (k[0], agent, logical)
        past = segment.get(session, [])
        if not grant or a["Boundary"] or (past and past[-1]["grant"] != grant):
            past = []
        past = [p for p in past[-12:] if ts - 86400 <= p["ts"] < ts]
        refs = set(a["References"] or [])
        r = dict(key=k, session=session, ts=ts, when=when, basis=basis, agent=agent,
                 tick=180 * math.ceil(math.ceil(when / 60) / 3), grant=grant,
                 reason=reason, text=text, refs=refs, order=a["Order"] or [],
                 switch=a["Switch"], follow=a["Follow"], exact=e["Exact"] or [],literal=e["OnlineExact"] or [],
                 base=e["Initial"] or [], early=e["OnlineExact"] or
                 [v["Task"] for v in (e["Expansions"]["chronF"] or [])][:4],
                 past=[p["key"] for p in past])
        require(not grant or set(r["order"]) == set(catalog))
        segment[session] = past + [r] if grant else []
        events.append(r)
    return events


def terms(s):
    return set(re.findall(r"\w{3,}", s.lower()))


def start_day(ts, zone):
    return datetime.fromtimestamp(ts, zone).replace(hour=0, minute=0, second=0, microsecond=0)


class Replay:
    def __init__(self, catalog, window):
        self.records = catalog
        name = window["timezone"]
        self.zone = timezone.utc if name == "UTC" else ZoneInfo(name)
        self.lo, self.hi = window["lo"], window["hi"]
        self.active = {k for k, records in catalog.items() if any(
            a < self.hi and b > self.lo for _, a, b, _ in records)}
        self.latest = {k: records[-1][-1] for k, records in catalog.items()}

    def delay(self, r):
        t = r["tick"]
        midnight = (start_day(t, self.zone) + timedelta(days=1)).timestamp()
        return dict(now=t, m15=t+900, h1=t+3600, h3=t+10800, day=midnight,
                    h24=t+86400, d7=t+604800)

    def snapshot(self, r, at=None):
        historic = at is None
        tick = r["tick"] if historic else min(at, self.hi)
        known, latest, intervals = {}, {}, {}
        for k, records in self.records.items():
            n = len(records) if historic else bisect_right(records, (tick, math.inf))
            if not n:
                continue
            known[k] = records[n-1][3]
            intervals[k] = records[:n]
            latest[k] = max(x[2] for x in intervals[k])
        if historic:
            order = r["order"]
        else:
            # Neither corpus-wide statistics nor mutable task/session titles.
            words = terms(r["text"])
            def score(k):
                return (12 * (k in r["refs"]) + (k in r["grant"]) +
                        2 * len(words & terms(known[k])) + 2/(1+(tick-latest[k])/86400))
            order = sorted(known, key=lambda k: (-score(k), k))
        day = start_day(tick, self.zone).timestamp()
        def pool(low):
            return [k for k in order if any(a < tick and b > low for _, a, b, _ in intervals[k])]
        windows = {"A": pool(day)}
        for key, days in zip("BCDEF", (1, 3, 7, 14, 30)):
            windows[key] = pool(tick - days * 86400)
        active = [k for k in order if k in self.active] if historic else pool(self.lo)
        explicit = [k for k in order if k in r["refs"]]
        older = [k for k in order if k not in active and k in r["grant"]]
        windows.update(G=active, H=list(dict.fromkeys(active + explicit)),
                       I=active+older[:3], J=order)
        recent = set(windows["D"])
        allowed = [k for k in active if k in r["grant"] and known[k]]
        exact = [k for k in r["exact"] if k in known]
        base = [k for k in (r["base"] if historic else r["early"]) if k in known]
        opts = {"A":base}
        for arm, width in zip("BCDEFG", (1, 3, 5, 10, None, None)):
            opts[arm] = allowed[:width]
        # Rank ambiguity triggers expansion, never an assignment.
        words = terms(r["text"])
        def overlap(k):
            return len(terms(known[k]) & words)
        credible = [k for k in older if k in r["refs"] or overlap(k) >= 2]
        narrow = len(allowed) > 3 and overlap(allowed[0]) > max(map(overlap, allowed[3:]))
        adaptive = allowed[:3] if narrow else allowed
        opts["H"] = list(dict.fromkeys([k for k in explicit if k in r["grant"]] +
                                        adaptive + credible[:3]))
        # Current-text direct references only, gated by record visibility.
        # Unchanged exact production edges bypass semantic experiments.
        if exact:
            opts = {key: exact for key in opts}
        return windows, opts, exact, recent, known


def availability(catalog, root):
    revisions = {k: dict(Title=v[0][-1], Starts=[
        datetime.fromtimestamp(entry[0], timezone.utc).isoformat() for entry in v])
        for k, v in catalog.items()}
    with (root/"availability.json").open("x") as f:
        json.dump(revisions, f)
