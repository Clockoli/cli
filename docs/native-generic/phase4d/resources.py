"""Separate read-only sensitivity correction for a sealed historical replay.

No live cursor, write-back or per-message division. The normal durable ledger
still requires closure. Treat these provisional extras as invalid on any edit.
"""
import hashlib
import sqlite3


def exclusive_slice(db, start, end, before):
    # Exact millisecond projection of both boundaries. Refuse collisions.
    owners = db.execute("""
        SELECT session_id FROM messages WHERE role='user'
        AND CAST(timestamp*1000 AS INTEGER)=? LIMIT 2
    """, (start,)).fetchall()
    if len(owners) != 1 or end <= start or end >= before:
        return
    sid = owners[0][0]
    row = db.execute("""
        SELECT api_call_count,input_tokens,cache_read_tokens,cache_write_tokens,
               output_tokens,reasoning_tokens
        FROM sessions WHERE id=? AND ended_at IS NULL AND end_reason IS NULL
        AND created_source='tui' AND parent_session_id IS NULL AND rewind_count=0
        AND started_at*1000 < ?+1 AND api_call_count>0
        AND NOT EXISTS (SELECT 1 FROM sessions c WHERE c.parent_session_id=?)
    """, (sid, start, sid)).fetchone()
    if row is None or any(v is None or v < 0 for v in row):
        return
    events = db.execute("""
        SELECT role,finish_reason,timestamp,compacted,_compressed_summary,display_kind
        FROM messages WHERE session_id=? ORDER BY timestamp,id
    """, (sid,)).fetchall()
    if not events or events[0][0] != 'user' or events[-1][:2] != ('assistant', 'stop'):
        return
    if any(e[3] or e[4] or e[5] for e in events):
        return
    if any(e[0] not in ('assistant','tool') for e in events[1:]):
        return
    if int(events[-1][2]*1000) != end:
        return
    replies = [e for e in events if e[0]=='assistant']
    if len(replies) != row[0] or any(e[1]!='tool_calls' for e in replies[:-1]):
        return
    bills = db.execute("""
        SELECT model,api_call_count,input_tokens,cache_read_tokens,cache_write_tokens,
               output_tokens,reasoning_tokens,first_seen,last_seen
        FROM session_model_usage WHERE session_id=? AND task=''
    """, (sid,)).fetchall()
    if not bills or any(not b[0] or any(x is None or x<0 for x in b[1:]) or
                        b[7]<events[0][2] or b[8]<b[7] or b[8]*1000>=before or
                        abs(b[8]-events[-1][2])>1 for b in bills):
        return
    if tuple(sum(b[i] for b in bills) for i in range(1,7)) != row:
        return
    return dict(session=sid, models=bills, tokens=sum(row[1:5]))


def provisional(snapshot, digest, samples, before):
    # Only for a small sealed projection. Never scan or copy a live database.
    if snapshot.is_symlink() or not snapshot.is_file() or snapshot.stat().st_size>512<<20:
        raise ValueError('require bounded sealed projection')
    if hashlib.sha256(snapshot.read_bytes()).hexdigest()!=digest:
        raise ValueError('snapshot changed')
    rows=[r for r in samples if r['Agent']=='hermes']
    seen=set()
    db=sqlite3.connect(snapshot.resolve().as_uri()+'?mode=ro&immutable=1',uri=True)
    try:
        for r in rows:
            if (r['Basis']!='derived-parent' or len(r['Tasks'])!=1 or
                any(x['total_tokens'] is not None for x in rows if
                    x['Request']==r['Request'] or x['At']==r['At'])):
                continue
            v=exclusive_slice(db,r['At'],r['End'],before)
            if v is None or v['session'] in seen:
                continue
            seen.add(v['session'])
            yield dict(v,task=r['Tasks'][0],seal=digest)
    finally:
        db.close()
