"""Score frozen projections. All task sets come from active.py, never from labels."""
import argparse
import csv
import gzip
import os
import sys
from collections import defaultdict, Counter
from pathlib import Path

from active import (Replay, project, read, require, sha, catalogue, availability, re, json)
from wire import Codec, item, save_plan, dump

sys.path.insert(0, str(Path(__file__).resolve().parents[1]/"phase4d"))
from evaluate import truth, link, usage


def table(out, name, rows):
    with (out/(name+".csv")).open("w", newline="") as f:
        writer = csv.DictWriter(f, fieldnames=list(rows[0]), lineterminator="\n")
        writer.writeheader()
        writer.writerows(rows)


def choose(rows):
    return max(rows, key=lambda e:(bool(e["exact"]), bool(e["grant"]),
                                   len(e["text"]), -e["ts"], e["key"]))


def pilot(keys, q, reps, split, size=30):
    # Predefined strata. No selection based on strategy correctness.
    def hashed(k):
        return sha(("active-comparison-1/"+k).encode())
    ranked = sorted(keys, key=hashed)
    chosen = []
    def take(population, count):
        chosen.extend([k for k in population if k not in chosen][:count])
    take([k for k in ranked if q[k]["status"]=="negative"],5)
    positives = [k for k in ranked if q[k]["status"]=="confirmed"]
    for agent, n in (("claude",1),("codex",5),("hermes",4)):
        take([k for k in positives if q[k]["agent"]==agent], n)
    take(sorted(positives,key=lambda k:-q[k]["ms"]),3)
    take(sorted(positives,key=lambda k:-q[k]["total"]),2)
    take([k for k in positives if len(reps[k]["text"])<100],3)
    for group in ("original","fresh"):
        take([k for k in positives if split[k]==group],2)
    take(positives,size-len(chosen))
    require(len(chosen)==size)
    return chosen


def measures(codec, items, arm):
    return codec.measure(list(codec.batches(items,arm)))


def evaluate(g, h, root, out, events, replay, mapping=None):
    q,m = truth(g)
    for filename in ("split.json","prior.json"):
        require(sha((h/filename).read_bytes())==read(h/"sealed.json")[filename])
    split = read(h/"split.json")["split"]
    controls = {k for k in q if q[k]["status"]=="negative"}
    pos = {k for k in q if q[k]["status"]=="confirmed"}
    personal = {k for k in q if q[k]["status"]=="personal"}
    index = {r["key"]:r for r in events}
    if mapping is None:
        mapped = link(g,root,q,root/"active.jsonl")
        mapping = [{k:r[k] for k in ("Run","Alias","k")} for r in mapped]
        # Retain the local projection for independent offline replay after
        # securely disposing of the temporary native copies.
        with gzip.open(out/"projection.json.gz","xt") as dest:
            json.dump([events,replay.records,mapping],dest,default=sorted)
    require(len(index)==len(mapping) and set(index)=={(v["Run"],v["Alias"]) for v in mapping})
    families, reverse = defaultdict(list), {}
    for row in mapping:
        key = row["Run"],row["Alias"]
        e = index[key]
        reverse[key] = row["k"]
        if row["k"]:
            families[row["k"]].append(e)
        else:
            require(not e["grant"] and not e["exact"])
    reps = {k:choose(rr) for k,rr in families.items()}
    require(pos.issubset(reps) and set(reps).issubset(q))
    require(not any(r["grant"] or r["exact"] for k in personal for r in families.get(k,[])))
    require(len(pos)==297 and len(personal)==1769 and len(controls)==28)
    # Identity joins collapse compression copies and coalesced native turns.
    # No variant sees multiple labels or a task selected by the scorer.
    codec = Codec(Path(__file__).resolve().parents[3],g)
    def ms(keys):
        return sum(q[k]["ms"] for k in keys)
    def pct(a,b):
        return round(100*a/b,3) if b else None
    def metrics(group,hits):
        return dict(ms=ms(hits),tokens=usage(q,m,hits),
                    time_pct=pct(ms(hits),ms(group)),token_pct=pct(usage(q,m,hits),usage(q,m,group)))
    require(ms(pos)==460389067 and usage(q,m,pos)==3483670025)
    bases = {k for k in pos if any(q[k]["expected"] in e["base"] for e in families[k])}
    require(len(bases)==109)
    work = {k for k,r in reps.items() if r["grant"] or r["exact"]}
    groups = dict(all=set(q))
    for name in ("codex","hermes","claude"):
        groups[name] = {k for k,r in q.items() if r["agent"]==name}
    for name in ("development","original","fresh"):
        groups[name] = {k for k in q if split[k]==name}
    comparisons, catalogs, gaps, delays = [],[],[],[]
    details, attribution = {}, {}
    historical_reps = reps
    for mode in ("online","historical"):
        online = mode=="online"
        # A physical copy arriving later must not change an earlier choice.
        # Coalesced events are considered when their own evidence exists.
        reps = {k:min(rr,key=lambda e:(not (e["grant"] or e["exact"]),e["tick"],
                                        e["ts"],e["key"])) for k,rr in families.items()} if online else historical_reps
        snapshots, raw, ranks, authorized, bypass = {}, {}, {}, set(), set()
        for k in sorted(pos|work|controls):
            r = reps[k]
            snap = replay.snapshot(r,r["tick"] if online else None)
            windows,offers,exact,recent,titles = snap
            # Keep the exact Phase 4D union for the offline comparator.
            if not online:
                offers["A"] = sorted({t for e in families[k] for t in e["base"]})
            if exact:
                bypass.add(k)
            if exact or r["grant"]:
                authorized.add(k)
            snapshots[k] = snap
            ranks[k] = windows
            raw[k] = offers
        for arm in "ABCDEFGHIJ":
            pool = [len(ranks[k][arm]) for k in pos]
            hits = {k for k in pos if q[k]["expected"] in ranks[k][arm]}
            top = {"top%d"%i:sum(q[k]["expected"] in ranks[k][arm][:i] for k in pos)
                   for i in (1,3,5,10)}
            if not online:
                # The archived ranking counted the best rank across physical
                # observations of a single request. Keep canonical ranks too.
                for n in (1,3,5,10):
                    top["archived%d"%n] = sum(any(q[k]["expected"] in
                        [t for t in r["order"] if t in allowed][:n] for r in families[k])
                        for k,allowed in ((k,set(ranks[k][arm])) for k in pos))
            else:
                top.update({"archived%d"%n:"" for n in (1,3,5,10)})
            catalogs.append(dict(mode=mode,window=arm,mean=round(sum(pool)/len(pool),3),
                                 maximum=max(pool),available=len(hits),**top,**metrics(pos,hits)))
        drafts = {}
        for arm in "ABCDEFGH":
            items = {}
            for k in sorted(authorized):
                draft = item(k,reps[k],arm,snapshots[k],index,online)
                if draft:
                    require(k not in personal and all(reverse[p] not in personal for p in reps[k]["past"]))
                    items[k] = draft
            drafts[arm] = items
            # Historical A is an archived diagnostic. Never put an old
            # out-of-scope task into a new wire to reproduce its numerator.
            hit = {k for k in pos if q[k]["expected"] in raw[k][arm]}
            actual = {k for k in pos if k in bypass and k in hit or
                      k in items and q[k]["expected"] in items[k]["ids"]}
            for label, keys in groups.items():
                cohort,auth = keys & pos,keys & pos & authorized
                sizes = [len(ranks[k]["J" if arm=="A" else "G"]) for k in cohort]
                selected = keys & items.keys()
                estimates = measures(codec,[items[k] for k in sorted(selected)],arm)
                comparisons.append(dict(mode=mode,arm=arm,group=label,
                    catalog=round(sum(sizes)/len(sizes),2),confirmed=len(cohort),authorized=len(auth),
                    offered=len(hit&cohort),safe=len(actual&cohort),recall_pct=pct(len(hit&cohort),len(cohort)),
                    auth_pct=pct(len(actual&auth),len(auth)),**metrics(cohort,hit&cohort),
                    exact=len(bypass&cohort),negative=len(selected&controls),personal=len(selected&personal),
                    no_candidate=len(auth-(selected|bypass)),**estimates))
            if arm=="G":
                details[mode] = dict(basis=dict(Counter(reps[k]["basis"] for k in pos)),
                    authorized=sorted(authorized),hits=sorted(actual),controls=dict(Counter(
                        q[k]["status"] for k in items)),bypass=sorted(bypass))
                attribution[mode] = dict(auth_time=pct(ms(actual),ms(authorized&pos)),
                    auth_tokens=pct(usage(q,m,actual),usage(q,m,authorized&pos)),
                    reasons=dict(Counter(reps[k]["reason"] or "not yet visible" for k in pos-actual)))
                for k in sorted(pos-actual):
                    r = reps[k]
                    gaps.append(dict(mode=mode,request=k,agent=r["agent"],ms=q[k]["ms"],tokens=q[k]["total"],
                                     reason=r["reason"] or "not yet visible",revision_count=len(families[k])))
        if online:
            # Repeat only unassigned opportunities, with a stable identity
            # union. No prior predicted tasks or future user text can enter.
            seen = set()
            current = {k for k in pos if q[k]["expected"] in raw[k]["G"]}
            unresolved = set(pos)
            for name in replay.delay(next(iter(reps.values()))):
                eligible, hits = 0,set(current)
                for k in sorted(pos-current):
                    r = reps[k]
                    due = replay.delay(r)[name]
                    if due<=replay.hi:
                        eligible += 1
                    ids = replay.snapshot(r,due)[1]["G"] if name!="now" else raw[k]["G"]
                    if q[k]["expected"] in ids:
                        hits.add(k)
                seen.update(hits)
                delays.append(dict(after=name,at_risk=len(pos-current),full_horizon=eligible,independent=len(hits),
                                   added=len(seen&unresolved),total=len(seen),**metrics(pos,seen)))
                unresolved = pos-seen
        else:
            attribution["diagnostic"] = dict(baseline=len(bases), preserved=len(bases&actual),
                additional=len(actual-bases), historical_only=len(actual-set(details["online"]["hits"])),
                unique_semantic=len(items), physical=sum(bool(e["grant"]) for e in events))
            prepare(codec, g, out, drafts, bypass, snapshots, work, pos, controls, q, reps, split, index)
    table(out,"comparison",comparisons)
    table(out,"windows",catalogs)
    table(out,"exclusions",gaps)
    table(out,"delays",delays)
    (out/"details.json").write_bytes(dump(details))
    (out/"summary.json").write_bytes(dump(attribution))
    local_propagation(out,h,g,reps,index,reverse,q,replay)


def prepare(codec,g,out,drafts,bypass,snapshots,work,pos,controls,q,reps,split,index):
    eligible = work & (pos|controls)
    plans = [("A",pilot(eligible,q,reps,split), "ACG"),
             ("B",sorted(eligible),"G"),("C",sorted(work),"G")]
    summary, by_arm, efficiency = [],[],[]
    for name, keys, arms in plans:
        population = dict(keys=keys, arms=arms,
                          bypass={k:snapshots[k][2] for k in keys if k in bypass},
                          offers={a:{k:drafts[a][k]["ids"] if k in drafts[a] else [] for k in keys}
                                  for a in arms})
        batches = []
        for a in arms:
            selected = [drafts[a][k] for k in keys if k in drafts[a]]
            batch = list(codec.batches(selected,a))
            batches.extend(batch)
            by_arm.append(dict(plan=name,arm=a,**codec.measure(batch),
                               positive=sum(k in pos for k in keys),
                               controls=sum(k in controls for k in keys),
                               submitted_controls=sum(r["key"] in controls for r in selected),
                               no_candidates=len(keys)-len(selected)-len(population["bypass"]),
                               exact=len(population["bypass"]),offered=sum(
                                 k in pos and q[k]["expected"] in (population["bypass"].get(k)
                                 or population["offers"][a][k]) for k in keys)))
        plan = save_plan(out,name,codec,read(g/"plans/A/manifest.json"),batches,population)
        summary.append(plan)
    # Pack the entire population, never duplicate cases to fill the last batch.
    for form in ("repeated","legacy","shared","aliases","refs","context","grouped"):
        for cap in (10,25,50,75,100,128):
            wires = list(codec.batches(drafts["G"].values(),"G",cap,form))
            efficiency.append(dict(form=form,cap=cap,max_real=max(len(b["cases"]) for _,b in wires),
                                   **codec.measure(wires)))
    table(out,"efficiency",efficiency)
    table(out,"arms",by_arm)
    (out/"plans.json").write_bytes(dump(summary))


def propagated(event, peers, anchors, now):
    if not event["follow"] or event["switch"] or not event["grant"]:
        return
    for depth,key in enumerate(reversed(event["past"]),1):
        p = peers[key]
        if (depth>8 or event["ts"]-p["ts"]>86400 or p["ts"]>=event["ts"] or
            event["session"]!=p["session"] or not p["text"] or event["grant"]!=p["grant"]):
            return
        if key in anchors:
            task,valid,confidence = anchors[key]
            if valid<=now and task in event["grant"] and confidence=="high":
                return key,task,depth
            return
        if p["switch"] or not p["follow"]:
            return


def local_propagation(out,h,g,reps,index,reverse,q,replay):
    # Prior approvals are consulted only in this separate sensitivity study.
    prior,tasks = read(h/"prior.json"),read(g/"tasks.json")
    anchors, trials = {},[]
    for k,(t,valid) in prior.items():
        if k in reps and reps[k]["grant"]:
            task = "T"+sha(tasks[t]["url"].encode())[:32]
            if task in reps[k]["grant"]:
                anchors[reps[k]["key"]] = task,valid,"high"
    retro = []
    for k,e in reps.items():
        if k in prior:
            continue
        delayed = propagated(e,index,anchors,replay.hi)
        if delayed:
            key,t,depth = delayed
            retro.append(dict(request=k,anchor=reverse[key],depth=depth,status=q[k]["status"],
                              agrees=t==q[k]["expected"]))
        proposal = propagated(e,index,anchors,e["tick"])
        if proposal:
            key,t,depth = proposal
            trials.append(dict(request=k,anchor=reverse[key],depth=depth,status=q[k]["status"],
                               agrees=t==q[k]["expected"]))
    (out/"propagation.json").write_bytes(dump(dict(anchors=len(anchors), trials=trials, retrospective=retro)))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--experimental-active-v5",action="store_true",required=True)
    for key in ("gold","study","frozen","root","out","deny"):
        ap.add_argument("--"+key,type=Path,required=True)
    ap.add_argument("--prepare",action="store_true")
    ap.add_argument("--projection-sha256")
    a = ap.parse_args()
    os.umask(0o077)
    for d in (a.root,a.out,a.frozen):
        require(d.is_absolute() and d.resolve()==d and d.stat().st_mode&0o077==0)
    blocked = read(a.deny)
    require(blocked and all(blocked))
    deny = re.compile("|".join(map(re.escape,blocked)), re.I)
    window = read(a.gold/"window.json")
    if a.projection_sha256:
        source = a.root/"projection.json.gz"
        require(not a.prepare and sha(source.read_bytes())==a.projection_sha256)
        events,records,mapping = json.loads(gzip.decompress(source.read_bytes()))
        for e in events:
            e["key"],e["session"] = tuple(e["key"]),tuple(e["session"])
            e["past"] = list(map(tuple,e["past"]))
            e["refs"],e["grant"] = set(e["refs"]),set(e["grant"])
            require(not deny.search(e["text"]))
        data = {k:list(map(tuple,v)) for k,v in records.items()}
        evaluate(a.gold,a.study,a.root,a.out,events,Replay(data,window),mapping)
        return
    catalog = catalogue(a.frozen/"bridge",window,deny)
    if a.prepare:
        availability(catalog,a.root)
        return
    events = project(a.root,a.frozen,catalog,deny)
    evaluate(a.gold,a.study,a.root,a.out,events,Replay(catalog,window))


if __name__=="__main__":
    main()
