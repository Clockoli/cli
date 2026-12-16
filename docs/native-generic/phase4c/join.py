"""Offline join. Run only on private output after both replays have ended."""
import datetime as dt
import hashlib
import json
import sqlite3
from collections import defaultdict
from pathlib import Path


def load(path):
    return json.loads(path.read_bytes())


def task_key(url):
    return "T" + hashlib.sha256(url.encode()).hexdigest()[:32]


def read_only(path):
    return sqlite3.connect(path.absolute().as_uri() + "?mode=ro&immutable=1", uri=True)


def join(root, gold, tasks, lineage, inputs):
    """Gold maps private IDs to agent, sid, timestamp, follow, status and task.
    lineage only collapses verified compression copies. A collision is not a match.
    """
    names = {task_key(r["url"]): k for k, r in tasks.items()}
    anchors = defaultdict(list)
    for key, r in gold.items():
        for ts in [r["timestamp"]] + [x[0] for x in r["follow"]]:
            anchors[r["agent"], lineage.get(r["sid"], r["sid"])].append((ts, key))
    found = defaultdict(list)
    sources, failed, batches, unknown = set(), {}, [], []
    for src in sorted(root.glob("run????.json")):
        inventory = load(src)
        ids = {v["native_session_id"] for v in inventory.values()}
        sources.update(ids)
        folder = src.with_suffix("")
        err = root / (src.stem + "-error.json")
        if err.exists():
            for sid in ids:
                failed[sid] = load(err)
        batch = folder / "port" / "batch"
        trace = batch / "preflight-trace-v4.json"
        if not trace.exists():
            continue
        why = load(folder / "admission.json")
        pre = load(trace)
        draft = load(batch / "provider-input-draft-v4.json")
        pending = {x["case_id"]: x for x in draft["cases"]}
        if pending:
            batches.append((src.stem, batch, draft))
        ranks = defaultdict(list)
        for tid, task in load(batch / "retrieval-frozen-v2.json")["tasks"].items():
            kept = set(task["offers"]["200"])
            for h in task["ranked_all"]:
                alias = h["activity_alias"]
                if alias in kept:
                    ranks[alias].append((-h["score"], h["rank"], tid,
                                         h["repository_hint"], h["term_overlap"],
                                         h["explicit_reference"], h["branch_hint"]))
        db = read_only(folder / "port" / "activity.sqlite")
        indexed = {r[0] for r in db.execute("SELECT activity_alias FROM activity_fts")}
        for alias, agent, source, ts, status, prior, repo in db.execute(
                "SELECT activity_alias,agent,source_id,utc,native_status,"
                "prior_events_json,repository FROM activities"):
            sid = inventory[source]["native_session_id"]
            stamp = dt.datetime.fromisoformat(ts.replace("Z", "+00:00")).timestamp()
            # A user event and its paired native item can differ by milliseconds.
            near = {k for t, k in anchors[agent, lineage.get(sid, sid)] if abs(stamp-t) <= .030}
            key = next(iter(near)) if len(near) == 1 else None
            target = gold[key]["task"] if key else ""
            truth = task_key(tasks[target]["url"]) if target else None
            ordered = sorted(ranks[alias])
            raw = [names.get(h[2], h[2]) for h in ordered]
            by_task = pre["offers"].get(alias, {})
            choices = {names.get(k, k): v for k, v in by_task.items()}
            explicit = [k for k, v in choices.items() if v["status"] == "deterministic"]
            strong = [names.get(h[2], h[2]) for h in ordered if h[3] and h[4] >= 3]
            reason = why.get(alias, {}).get(truth, "lexical")
            if target and target not in raw:
                reason = "retrieval"
            if reason == "base_eligible":
                reason = "cap" if len(choices) >= 4 else "offer_filter"
            if target in choices:
                reason = "explicit" if target in explicit else "semantic"
            elif explicit and target:
                reason = "conflict"
            if err.exists():
                reason = "preparation"
            row = dict(run=src.stem, alias=alias, agent=agent, session=sid,
                       at=stamp, status=status, prior=len(json.loads(prior)), repo=bool(repo),
                       indexed=alias in indexed, rank=raw.index(target)+1 if target in raw else None,
                       first=raw[:10], strong=strong, offered=choices, explicit=explicit,
                       pending=alias in pending, reason=reason)
            if key:
                found[key].append(row)
            else:
                unknown.append(row)
        db.close()
    for k, v in gold.items():
        if not found[k]:
            detail = failed.get(v["sid"])
            stage = "session" if v["sid"] not in sources else "segmentation"
            if not (inputs / v["src"]).exists():
                stage = "source"
            found[k].append(dict(reason=stage, detail=detail, first=[], strong=[], offered={},
                                 explicit=[], pending=False, indexed=False, rank=None))
    return found, unknown, batches, sources, failed
