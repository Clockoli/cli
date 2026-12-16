"""Post-freeze strategy comparison. Every call scores one declared population."""
from collections import defaultdict


def strategies(traces, historical):
    """Build blind diagnostics before consulting correctness labels.
    Use first within-turn event with candidates, union all production links.
    """
    predictions = {x: defaultdict(set) for x in "ABCDEF"}
    for q, events in traces.items():
        events = sorted(events, key=lambda row: row.get("at", 0))
        for row in events:
            predictions["A"][q].update(row["explicit"])
            if row["first"] and not predictions["B"][q]:
                predictions["B"][q].add(row["first"][0])
        choices = {t for row in events for t in row["offered"]}
        if len(choices) == 1:
            predictions["C"][q].update(choices)
        strong = {t for row in events for t in row["strong"]} & choices
        if len(strong) == 1:
            predictions["D"][q].update(strong)
        previous = {t for row in events for t, v in row["offered"].items()
                    if v["evidence"] == "verified_continuation"}
        predictions["E"][q].update(predictions["A"][q])
        if not predictions["E"][q] and len(previous) == 1:
            predictions["E"][q].update(previous)
        predictions["F"][q].update(historical.get(q, [[]])[0])
    return predictions


def oracle(gold, traces):
    # A ceiling on offered pairs only, never an input to the other strategies.
    return {q: {v["task"]} if any(v["task"] in r["offered"] for r in traces[q])
            else set() for q, v in gold.items() if v["status"] == "confirmed"}


def amount(pool):
    # uncached input, cache read, cache write, output; reasoning is inclusive
    return sum(sum(u[3:7]) for u in pool["usage"])


def metrics(gold, pools, prediction, keys):
    keys = set(keys)
    pos = {q for q in keys if gold[q]["status"] == "confirmed"}
    neg = {q for q in keys if gold[q]["status"] in ("personal", "negative")}
    hit = {q for q in pos if gold[q]["task"] in prediction.get(q, set())}
    bad = {q: prediction.get(q, set()) - {gold[q]["task"]} for q in pos}
    bad.update({q: prediction.get(q, set()) for q in neg})
    wrong = {q for q, choices in bad.items() if choices}
    def usage(ids):
        return sum(gold[q]["total"] for q in ids) + sum(
            amount(p) for p in pools if set(p["ids"]) <= ids)
    def total(ids, name):
        return sum(gold[q][name] for q in ids)
    def counts(ids, name):
        return len({gold[q][name] for q in ids})
    return dict(confirmed=len(pos), correct=len(hit), missed=len(pos-hit),
                wrong=sum(map(len, bad.values())), wrong_requests=len(wrong),
                no_selection=sum(not prediction.get(q) for q in pos),
                outside_score=sum(len(prediction.get(q, [])) for q in keys-pos-neg),
                sessions=counts(pos, "sid"), session_hits=counts(hit, "sid"),
                tasks=counts(pos, "task"), task_hits=counts(hit, "task"),
                ms=total(pos, "ms"), ms_correct=total(hit, "ms"),
                ms_wrong=total(wrong, "ms"), tokens=usage(pos),
                tokens_correct=usage(hit), tokens_wrong=usage(wrong))


def retrieval(gold, traces, keys):
    pos = [q for q in keys if gold[q]["status"] == "confirmed"]
    def count(fn):
        return sum(any(fn(k, r) for r in traces[k]) for k in pos)
    return dict(indexed=count(lambda k, r: r["indexed"]),
                extracted=count(lambda k, r: "alias" in r),
                offered=count(lambda k, r: gold[k]["task"] in r["offered"]),
                pending=count(lambda k, r: r["pending"]),
                **{"at" + str(n): count(lambda k, r: (r["rank"] or 10**9) <= n)
                   for n in (1, 3, 5, 10)})
