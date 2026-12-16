"""Read only frozen output and sealed reference. Never return labels to Go."""
from pathlib import Path
from collections import Counter, defaultdict
from datetime import datetime
import hashlib
import json
import sqlite3

def read(path):
    return json.loads(path.read_bytes())

def truth(g):
    for seal in ('independent.sha.json','reviewed.sha.json'):
        for name,digest in read(g/seal).items():
            assert hashlib.sha256((g/name).read_bytes()).hexdigest()==digest
    q,m=read(g/'gold.json'),read(g/'pools.json')
    repairs=read(g/'errata.json')
    for k,owner in repairs.items():
        r=q.pop(k)
        q[owner]['total']+=r['total']
        for field in ['tokens','spans']:
            q[owner][field]+=r[field]
    for pool in m:
        pool['ids']=set(repairs.get(k,k) for k in pool['ids'])
        pool['amount']=sum(sum(t[3:7]) for t in pool['usage'])
    ms=read(g/'comparable-ms.json')
    tasks={k:'T'+hashlib.sha256(v['url'].encode()).hexdigest()[:32] for k,v in read(g/'tasks.json').items()}
    for k,r in q.items():
        r['ms']=ms[k]
        r['expected']=tasks.get(r['task'])
    return q,m

def link(g,root,q,study):
    lineage=read(g/'lineage.json')
    anchors=defaultdict(list)
    for k,v in q.items():
        for ts in [v['timestamp']]+[x[0] for x in v['follow']]:
            anchors[v['agent'],lineage.get(v['sid'],v['sid'])].append((ts,k))
    index={}
    for p in root.glob('run????.json'):
        inv=read(p)
        dbp=p.with_suffix('')/'port/activity.sqlite'
        if not (dbp.parent/'batch/preflight-trace-v4.json').exists():
            continue
        db=sqlite3.connect(dbp.as_uri()+'?mode=ro&immutable=1',uri=True)
        for alias,agent,source,ts,status,repo,title,logical in db.execute('select activity_alias,agent,source_id,utc,native_status,repository,title,logical_alias from activities'):
            sid=inv[source]['native_session_id']
            t=datetime.fromisoformat(ts.replace('Z','+00:00')).timestamp()
            keys={k for x,k in anchors[agent,lineage.get(sid,sid)] if abs(t-x)<=.030}
            key=next(iter(keys)) if len(keys)==1 else None
            index[p.stem,alias]=dict(k=key,ts=t,sid=sid,status=status,repo=repo,title=bool(title),logical=logical,agent=agent)
        db.close()
    rows=[]
    for line in study.open():
        row=json.loads(line)
        row.update(index[row['Run'],row['Alias']])
        for name in ('Exact','Initial','Eligible','Strong','Text'):
            row[name]=row[name] or []
        row['size']=len(' '.join(row['Text']).encode())
        rows.append(row)
    return rows

def uniq(a):
    return list(dict.fromkeys(a))

def options(r,mode):
    base=r['Initial']
    raw=r['Ranks'].get('full',[])
    exact=r['Exact']
    ext=[]
    if mode.startswith("chron"):
        raw=r['Ranks'].get('chron',[])
        det=r.get('OnlineExact') or []
        extra=[x['Task'] for x in r['Expansions'].get(mode) or []]
        if mode.startswith('chronB'):
            n=4 if mode=='chronBauto' else int(mode[6:])
            extra=(r.get('OnlineEligible') or [])[:n]
        if mode=="chronA":
            extra=[x for x in raw[:4] if x in (r.get('OnlineEligible') or [])]
        if mode=="chronWarm":
            extra=r.get('warm',[])+[x['Task'] for x in r['Expansions'].get('chronF') or []]
        return uniq(det+extra+raw)[:10],det or uniq(extra)[:4]
    if mode=='A':
        return raw,base
    if mode.startswith('B'):
        n=(1 if len(r['Strong'])==1 else 4) if mode=='Bauto' else int(mode[1:])
        extra=[] if exact else r['Eligible'][:n]
        return (uniq(extra+raw)[:10],uniq(base+extra))
    if mode.startswith('cat-'):
        kind=mode[4:]
        ranks=r['Ranks'].get(kind,[])
        accepted=set(base+r['Eligible'])
        choices=[x for x in ranks if x in accepted]
        if kind=='hybrid':
            ranks=uniq(r['Ranks'].get('plus',[])+raw)[:10]
            choices=uniq([x for x in ranks if x in accepted]+base+r['Eligible'])
        return ranks,uniq(exact+choices[:4])
    for key in (['F','back'] if mode=='both' else [mode]):
        ext+=r['Expansions'].get(key) or []
    extra=[x['Task'] for x in ext]
    choices=uniq(base+extra)[:4]
    return uniq(exact+extra+raw)[:10],choices

def usage(q,m,keys):
    return sum(q[k]['total'] for k in keys)+sum(p['amount'] for p in m if p['ids']<=keys)

def score(q,m,rows,keys,mode):
    pos={k for k in keys if q[k]['status']=='confirmed'}
    hit=set()
    explicit=set()
    wrong=set()
    rank=defaultdict(lambda:100)
    bad=defaultdict(set)
    drafts=Counter()
    extra=Counter()
    sizes=[]
    covered=set()
    semantic=set()
    offered=set()
    for r in rows:
        k=r['k']
        if k not in keys:continue
        status=q[k]['status']
        target=q[k]['expected']
        ranks,opts=options(r,mode)
        if target in ranks:rank[k]=min(rank[k],1+ranks.index(target))
        if target in opts:hit.add(k)
        det=(r.get('OnlineExact') or []) if mode.startswith('chron') else r['Exact']
        if target in det:explicit.add(k)
        if k in pos or status in ['negative','personal']:
            wrong.update((k,x) for x in det if x!=target)
        sem=set(opts)-set(det)
        if sem:
            drafts[status]+=1
            if status in ('negative','personal'):bad[status].add(k)
            sizes.append(225+sum(132 for t in sem)+min(1600,r['size'])+min(240, sum(240 for x in (r['Expansions'].get(mode) or []) if x['From'])))
            covered.add(k)
            if target in sem:semantic.add(k)
        if k in pos:
            offered.update((k,x) for x in opts)
            extra[k]+=int(bool(set(opts)-{target}))
    hit&=pos
    explicit&=pos
    calls=total=count=0
    for size in sizes:
        if not count or count>=20 or total+size>26000:
            calls+=1
            total=count=0
        total+=size
        count+=1
    ms=lambda ids:sum(q[k]['ms'] for k in ids)
    tokens=lambda ids:usage(q,m,ids)
    return dict(n=len(pos),**{'top'+str(n):sum(rank[k]<=n for k in pos) for n in (1,3,5,10)},
      offers=len(hit),semantic=len(semantic&pos),recall=round(100*len(hit)/max(len(pos),1),2),det=len(explicit),wrong=len(wrong),
      without_offer=len(pos-hit),unresolved=len(pos-explicit),negative=len(bad['negative']),personal=len(bad['personal']),
      extra_pairs=len(offered)-len(hit),extra_requests=sum(bool(n) for n in extra.values()),tasks=len({q[k]['task'] for k in hit}),
      ms=ms(hit),all_ms=ms(pos),time_pct=round(100*ms(hit)/max(ms(pos),1),2),
      tokens=tokens(hit),all_tokens=tokens(pos),token_pct=round(100*tokens(hit)/max(tokens(pos),1),2),
      cases=sum(drafts.values()),groups=len(covered),calls=calls,wire_est=sum(sizes)+calls*810,
      input=round(14003.326*calls+0.206821*(sum(sizes)+calls*810)),output=round(49.59*len(sizes)))


def warm(rows,prior,tasks):
    """Use independent archived single links only after the backup existed."""
    lookup={(r['Run'],r['Alias']):r for r in rows}
    faults=defaultdict(set)
    for r in rows:
        r['warm']=[]
        for key in r.get('Previous') or []:
            p=lookup[r['Run'],key]
            compatible=set(p.get('Scope') or []) & set(r.get('Scope') or [])
            for t in compatible:
                faults[r['Run'],key,t].add((r['Run'],r['Alias']))
            if p['k'] in prior:
                task,available=prior[p['k']]
                if available<=r['ts']:
                    t='T'+hashlib.sha256(tasks[task]['url'].encode()).hexdigest()[:32]
                    if t in compatible and not r['warm']:
                        r['warm']=[t]
    return faults

def compare(q,m,rows,split):
    groups={'all':set(q)}
    for x in ('development','original','fresh'):
        groups[x]={k for k in q if split[k]==x and q[k]['status']=='confirmed'}
    groups['controls']={k for k in q if q[k]['status']!='confirmed'}
    for agent in ('hermes','codex','claude'):
        groups[agent]={k for k in q if q[k]['agent']==agent}
    modes='A B1 B3 B5 B10 Bauto C1 C3 C8 D E F0 F back both cat-full cat-active cat-neighbor cat-repo cat-recent cat-explicit cat-plus cat-hybrid chronA chronB1 chronB3 chronB5 chronB10 chronBauto chronC1 chronC3 chronC8 chronD chronE chronF chronWarm'.split()
    return {g:{x:score(q,m,rows,keys,x) for x in modes} for g,keys in groups.items()}

def taxonomy(q,m,rows,native,lineage,causes):
    """Overlapping diagnostic tags applied only after predictions."""
    import re
    tagged=defaultdict(set)
    cases=defaultdict(list)
    for r in rows:
        cases[r['k']].append(r)
    def hit(k,mode):
        return any(q[k]['expected'] in options(r,mode)[1] for r in cases[k])
    def language(k):
        s=native[k]['body']
        a=len(re.findall('[а-яё]',s.lower()))
        b=len(re.findall('[a-z]',s.lower()))
        return 'cyrillic' if a>b else 'latin' if b>a else ''
    def group(k):
        s=q[k]['sid']
        return lineage.get(s,s)
    def prev(k,j):
        return q[j]['timestamp']<q[k]['timestamp'] and q[j]['task']==q[k]['task'] and hit(j,'A')
    same=set()
    before=set()
    after=set()
    restored=set()
    for k in native:
        if causes[k]!='lexical':continue
        v=q[k]
        s=native[k]['body'].lower().strip()
        peers=[j for j in native if group(j)==group(k) and j!=k]
        earlier=sorted((j for j in peers if q[j]['timestamp']<v['timestamp']),key=lambda j:q[j]['timestamp'])
        physical=[j for j in peers if q[j]['sid']==v['sid']]
        if any(hit(j,'A') and q[j]['task']==v['task'] for j in physical):same.add(k)
        if any(prev(k,j) for j in physical):before.add(k)
        if any(prev(k,j) and j not in physical for j in earlier):restored.add(k)
        if any(hit(j,'A') and q[j]['task']==v['task'] and q[j]['timestamp']>v['timestamp'] for j in peers):after.add(k)
        def tag(name,condition):
            if condition:tagged[name].add(k)
        tag('all',True)
        tag('short confirmation',re.fullmatch(r'(?:yes|no|ok(?:ay)?|sure|да|ага|нет|ок|понял|верно|давай|делай|согласен|хорошо|именно|отлично)[\s.!?,]*',s))
        tag('short continuation',len(s)<160 and re.search(r'продолж|дальше|теперь|давай|делай|запус|ещ[её]|continue|proceed|resume|next|keep going|again|go ahead',s))
        tag('earlier implementation',re.search('implementation|implemented|previous|existing|current|preserve|реализац|текущ|предыдущ|сохрани|сделал|прошл',s))
        tag('alternative',re.search('alternative|option|instead|вариант|вместо|альтернатив|откат|revert',s))
        tag('debugging',re.search('ошиб|слом|проблем|не работ|почему|debug|wrong|failure|error|discrepancy|defect|bug',s))
        tag('testing',re.search('тест|проверь|провер|запус|валидац|test|validat|verify|regression|replay|benchmark',s))
        tag('review or correction',re.search('review|correct|fix|audit|исправ|ревью|поправ|доработ|поменя',s))
        tag('commit or publish',re.search(r'коммит|пуш|опубли|релиз|(?<!no )\b(commit|push|publish|release)\b',s))
        tag('script switch',earlier and language(k) and language(earlier[-1]) and language(k)!=language(earlier[-1]))
        tag('implicit subject',not any(r['Ranks'].get('explicit') for r in cases[k]) and re.search(r'\b(this|these|that|it|they|там|так|эту|это|его|тогда|тут|эти|ним|нее|него|она|он|мы)\b',s))
        tag('missing native title',not native[k]['has_title'])
        tag('no repository value',not any(r['repo'] for r in cases[k]))
        tag('no repository hint for target',not any(v['expected'] in r['Ranks'].get('repo',[]) for r in cases[k]))
        tag('mixed task session',any(q[j]['task']!=v['task'] for j in physical))
        tag('long lineage',max(q[j]['timestamp'] for j in peers+[k])-min(q[j]['timestamp'] for j in peers+[k])>86400)
        tag('post compaction',native[k]['tc']>0 or any(q[j]['sid']!=v['sid'] for j in earlier))
        tag('physical resume',any(q[j]['sid']!=v['sid'] for j in earlier))
        tag('prior offer lost at resume',k in restored and k not in before)
        tag('parent with children',bool(v['workers']))
        tag('attachment envelope',s.startswith('# files pasted'))
        tag('first or isolated without support',not earlier and k not in after)
        tag('no other baseline support',k not in same|restored|after)
        tag('context recovered',hit(k,'both'))
        tag('remaining missing',not hit(k,'both'))
    def summary(ids):
        return dict(requests=len(ids),sessions=len({q[k]['sid'] for k in ids}),tasks=len({q[k]['task'] for k in ids}),ms=sum(q[k]['ms'] for k in ids),
          tokens=usage(q,m,ids),same=len(ids&same),earlier_same=len(ids&before),predecessor=len(ids&restored),later=len(ids&after),
          semantic=sum(hit(k,'both') for k in ids),missing=sum(not hit(k,'both') for k in ids))
    return {k:summary(v) for k,v in tagged.items()}
