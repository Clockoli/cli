"""Local post-approval scoring. Does not invoke or write to a provider."""
from pathlib import Path
from collections import defaultdict
import sys
import json
from active import db, read, checked, require
from benchmark import truth, usage


def measure(q,m,keys,selected,offers):
    positive = {k for k in keys if q[k]["status"]=="confirmed"}
    negative = {k for k in keys if q[k]["status"]=="negative"}
    correct = {k for k in positive if set(selected.get(k,[]))=={q[k]["expected"]}}
    predicted = {k for k in positive|negative if selected.get(k)}
    ms = lambda pop: sum(q[k]["ms"] for k in pop)
    def ratio(n,d):
        return n/d if d else None
    return dict(confirmed=len(positive),negative=len(negative),correct=len(correct),
                wrong=len(predicted-correct),false_positive=len(predicted&negative),
                unscored=len(set(keys)-positive-negative),
                abstentions=sum(k in selected and not selected[k] for k in keys),
                no_options=sum(not offers[k] for k in keys),
                missing_truth=sum(q[k]["expected"] not in offers[k] for k in positive),
                recall=ratio(len(correct),len(positive)),precision=ratio(len(correct),len(predicted)),
                execution=ratio(ms(correct),ms(positive)),tokens=ratio(usage(q,m,correct),usage(q,m,positive)))


def score(g,root,digest):
    q,m = truth(g)
    checked(root/"manifest.json",digest)
    manifest = read(root/"manifest.json")
    checked(root/"map.json",manifest["IndexSHA256"])
    mapping = read(root/"map.json")
    pop = mapping["population"]
    conn = db(root/"results/evaluation.sqlite")
    calls = list(conn.execute("select ordinal,wire,result from calls order by ordinal"))
    conn.close()
    require(len(calls)==len(mapping["batches"])==len(manifest["Wires"]))
    raw,accounting = defaultdict(dict),[]
    for i,(ordinal,wire,blob) in enumerate(calls):
        require(i==ordinal and wire==manifest["Wires"][i] and blob)
        checked(root/("%03d.wire"%i),wire)
        info,result = mapping["batches"][i],json.loads(blob)
        accounting.append(dict(arm=info["arm"],shared=info.get("reuse",[]),
                               input=result["InputTokens"],cached=result["CachedInputTokens"],
                               output=result["OutputTokens"],ms=result["Latency"]/1e6,cost=None))
        require(len(result["Results"])==len(info["cases"]))
        for d in result["Results"]:
            k = info["cases"][d["case_id"]]
            chosen = [info["tasks"][v] for v in d["selected_task_ids"]]
            for arm in [info["arm"]]+info.get("reuse",[]):
                require(k not in raw[arm] and set(chosen)<=set(pop["offers"][arm][k]))
                raw[arm][k] = chosen
    scores = {}
    for arm in pop["arms"]:
        offers = pop["offers"][arm]
        require({k for k in offers if offers[k]}==set(raw[arm]))
        # The pinned port translator honors validated selections plus direct
        # edges, in the absence of overrides. No hypothetical database write.
        accepted = {**raw[arm],**pop["bypass"]}
        scores[arm] = dict(raw=measure(q,m,set(pop["keys"])-pop["bypass"].keys(),raw[arm],offers),
                           policy=measure(q,m,pop["keys"],accepted,{**offers,**pop["bypass"]}))
    return dict(calls=accounting,arms=scores)


if __name__=="__main__":
    print(json.dumps(score(Path(sys.argv[1]),Path(sys.argv[2]),sys.argv[3]),indent=2))
