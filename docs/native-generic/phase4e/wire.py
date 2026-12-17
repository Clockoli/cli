"""Plan preparation and byte accounting only. No provider calls."""
from collections import defaultdict
import json
import math
import re
from active import require, sha, read

CAP = 96 * 1024


def dump(x):
    return json.dumps(x, ensure_ascii=False, separators=(",", ":")).encode()


def context(e, index):
    # Strictly preceding, approved, same project. No future evidence.
    past = [index[k] for k in e["past"]]
    past = [r for r in past if r["ts"] < e["ts"] and r["grant"] == e["grant"]
            and r["text"] and r["session"] == e["session"]]
    return past if not e["switch"] else []


def excerpt(s):
    return s.encode()[:650].decode(errors="ignore")


def item(key, e, arm, snapshot, index, online=False):
    _, offers, exact, recent, titles = snapshot
    ids = [k for k in offers[arm] if k in e["grant"] and titles[k]]
    if exact or not ids or not e["text"]:
        return None
    past = context(e, index)
    return dict(key=key, event=e["key"], session=e["session"], text=e["text"], ts=e["ts"],
                ids=ids, titles=tuple(sorted((k, titles[k]) for k in ids)),
                scope=tuple(sorted(e["grant"])), tick=e["tick"] if online else 0,
                previous=past[-1]["key"] if past else None,
                initial=excerpt(past[0]["text"]) if len(past)>1 else "",
                context=excerpt(past[-1]["text"]) if past else "",
                switch=e["switch"], refs=[k for k in ids if k in e["refs"]],
                recent=[k for k in ids if k in recent])


class Codec:
    def __init__(self, repo, gold):
        source = (repo/"internal/attributionprovider/active.go").read_text()
        self.prefix = json.loads(re.search(r'const ActivePreamble = (".*")', source)[1]).encode()
        data = (gold/"plans/A/000.wire").read_bytes()
        self.old, _, body = data.partition(b"SUPPLIED JSON DATA:\n")
        self.old += b"SUPPLIED JSON DATA:\n"
        self.instruction = json.loads(body)["instruction"]
        self.cal = read(gold/"projected.json")["calibration"]

    def estimate(self, nbytes, calls, n):
        c = self.cal
        fixed = math.ceil(c["fixed"] * calls)
        inp = fixed + math.ceil(c["slope"] * nbytes)
        out = math.ceil(n * c["out_per_case"])
        return dict(bytes=nbytes, decisions=n, calls=calls, fixed=fixed, input=inp,
                    output=out, total=inp+out)

    def encode(self, group, arm, form=None):
        # Equal grants AND equal actual dictionary. Remap everything per call.
        require(0 < len(group) <= 128)
        require(len({(r["scope"],r["titles"],r["tick"]) for r in group}) == 1)
        require(len({r["key"] for r in group}) == len(group))
        titles = group[0]["titles"]
        require(all(k in group[0]["scope"] for k, _ in titles))
        long = form in ("shared","repeated")
        tasks = {k: ("T"+sha(str(i).encode())[:32] if long else "T%d"%i)
                 for i,(k,_) in enumerate(titles,1)}
        catalog = [dict(id=tasks[k],title=t) for k,t in titles]
        ids = list(tasks.values())
        sessions, history, mapping, cases = {}, {}, {}, []
        words = extra = 0
        old = arm == "A" or form in ("repeated","legacy")
        for i,r in enumerate(group,1):
            require(set(r["ids"]) == set(tasks))
            q = "Q%d"%i
            s = sessions.setdefault(r["session"], "S%d"%(len(sessions)+1))
            mapping[q] = r["key"]
            text = r["text"]
            words += len(dump(text))
            if old:
                act = {"direct_user_segments":[text]}
                if r["context"]:
                    act["preceding_user_context"] = r["context"]
                    extra += len(dump(r["context"]))
                c = dict(case_id=q,activity=act,task_options=[tasks[k] for k in r["ids"]])
                if form == "repeated":
                    c["catalog"] = catalog
            else:
                c = dict(id=q,session=s,text=text,allowed=ids)
                before = len(dump(c))
                if arm != "F" and form not in ("shared","aliases"):
                    if r["previous"] in history:
                        previous, peer = history[r["previous"]]
                        require(peer == s)
                        c["previous"] = previous
                    elif r["context"]:
                        c["context"] = r["context"]
                    if form != "refs":
                        for key in ("initial","switch","refs","recent"):
                            if r[key]:
                                c[key] = [tasks[k] for k in r[key]] if key in ("refs","recent") else r[key]
                extra += len(dump(c)) - before
            history[r["event"]] = (q,s)
            cases.append(c)
        if old:
            obj = dict(version=4, cases=cases, instruction=self.instruction,
                       task_catalog=[] if form=="repeated" else catalog, task_relationships=[])
            raw = self.old + dump(obj)
        else:
            obj = dict(v=5,repo="R1",tasks=catalog,requests=cases)
            if form == "grouped":
                grouped = defaultdict(list)
                for c in obj.pop("requests"):
                    grouped[c.pop("session")].append(c)
                obj["sessions"] = grouped
            raw = self.prefix + dump(obj)
        info = dict(arm=arm, cases=mapping, tasks={v:k for k,v in tasks.items()},
                    protocol=4 if old else 5, words=words, context=extra,
                    dictionary=len(dump(catalog))*(len(cases) if form=="repeated" else 1))
        return raw, info

    def batches(self, items, arm, cap=128, form=None):
        groups = defaultdict(list)
        for r in sorted(items,key=lambda row:(row["ts"],row["event"])):
            groups[r["tick"],r["scope"],r["titles"]].append(r)
        for g in groups.values():
            while g:
                n = min(cap,len(g))
                raw, info = self.encode(g[:n],arm,form)
                while len(raw)>CAP and n>1:
                    n -= 1
                    raw, info = self.encode(g[:n],arm,form)
                require(len(raw)<=CAP)
                yield raw,info
                g = g[n:]

    def measure(self, batches):
        result = self.estimate(sum(len(x) for x,_ in batches),len(batches),
                               sum(len(d["cases"]) for _,d in batches))
        for key in ("dictionary","words","context"):
            result[key] = sum(d[key] for _,d in batches)
        result["structure"] = result["bytes"]-sum(result[k] for k in ("dictionary","words","context"))
        return result


def save_plan(out, name, codec, provider, batches, population):
    root = out / "plans" / name
    root.mkdir(mode=0o700, parents=True, exist_ok=False)
    unique = {}
    for raw,info in batches:
        if raw in unique:
            twin = unique[raw]
            require(twin["cases"]==info["cases"] and twin["tasks"]==info["tasks"])
            twin.setdefault("reuse",[]).append(info["arm"])
        else:
            unique[raw] = info
    batches = list(unique.items())
    index = dump(dict(population=population, batches=[b for _,b in batches]))
    (root/"map.json").write_bytes(index)
    estimates = codec.measure(batches)
    tasks = {task for _,d in batches for task in d["tasks"].values()}
    ceiling = math.ceil(estimates["total"]*1.25/1000)*1000
    manifest = {k:provider[k] for k in ("Model","Executable","BinarySHA256")}
    manifest.update(Name="4E-"+name, IndexSHA256=sha(index), Ceiling=ceiling,
                    Wires=[sha(raw) for raw,_ in batches], Protocols=[d["protocol"] for _,d in batches])
    require(len(set(manifest["Wires"]))==len(batches))
    for i,(raw,_) in enumerate(batches):
        (root/("%03d.wire"%i)).write_bytes(raw)
    data = json.dumps(manifest,indent=2).encode()
    (root/"manifest.json").write_bytes(data)
    return dict(plan=name, population=len(population["keys"]), tasks=len(tasks), ceiling=ceiling,
                digest=sha(data), **estimates)
