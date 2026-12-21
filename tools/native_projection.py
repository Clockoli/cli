"""Local semantic input projection. Native resource events stay immutable."""
from collections import defaultdict
from difflib import SequenceMatcher
import hashlib
import json
import re
from itertools import groupby


def fingerprint(row):
    # An empty assistant body alone carries no identity.
    payload = row['content'] or ''
    if row['role'] == 'tool' and row['tool_call_id']:
        payload = row['tool_call_id']
    elif row['role'] == 'assistant' and row['tool_calls']:
        payload = row['tool_calls']
        try:
            ids = [x.get('call_id') or x.get('id') for x in json.loads(payload)]
            if ids and all(ids):
                payload = json.dumps(ids)
        except (ValueError, AttributeError, TypeError):
            pass
    return row['role'], hashlib.sha256(payload.encode()).digest() if payload else row['id']


def dispatched(blob, call):
    try:
        return any(call in (x.get('call_id'), x.get('id')) for x in json.loads(blob))
    except (ValueError, TypeError, AttributeError):
        return False


def carried(parent, child, born):
    """Match only ordered history at a verified compression handoff."""
    copies = {}
    stable = {(m['message_uid'], m['timestamp'], fingerprint(m)): m['id']
              for m in parent if m['message_uid']}
    for m in child:
        key = m['message_uid'], m['timestamp'], fingerprint(m)
        if m['timestamp'] < born and key in stable:
            copies[m['id']] = stable[key]
    # Legacy handoffs wrote the prefix in one burst with fresh UIDs.
    prefix = []
    for m in child:
        if m['timestamp'] < born:
            continue
        if prefix and m['timestamp'] - prefix[-1]['timestamp'] >= 0.25:
            break
        prefix.append(m)
    a, b = (list(map(fingerprint, seq)) for seq in (parent, prefix))
    for i, j, n in SequenceMatcher(None, a, b, autojunk=False).get_matching_blocks():
        anchored = any(
            m['role'] == 'tool' and m['tool_call_id'] or
            m['role'] == 'assistant' and (m['tool_calls'] or m['content'])
            for m in prefix[j:j+n])
        if not anchored:
            continue
        for k in range(n):
            if prefix[j+k]['role'] == 'user':
                copies[prefix[j+k]['id']] = parent[i+k]['id']
    # A pending turn may rotate before its first response. Require the
    # unfinished tail, direct handoff and a bulk write of its result.
    if (parent and len(prefix) >= 3 and parent[-1]['role'] == 'user'
            and a[-1] == b[0] and parent[-1]['timestamp'] <= born
            and prefix[1]['role'] == 'assistant' and prefix[1]['tool_calls']
            and prefix[2]['role'] == 'tool' and prefix[2]['tool_call_id']
            and dispatched(prefix[1]['tool_calls'], prefix[2]['tool_call_id'])
            and prefix[2]['timestamp'] - prefix[0]['timestamp'] < 0.1):
        copies[prefix[0]['id']] = parent[-1]['id']
    return copies


def hermes_lineage(db):
    sessions = {r['id']: r for r in db.execute('select * from sessions')}
    series = defaultdict(list)
    for r in db.execute('''select id,session_id,role,message_uid,timestamp,content,
                           tool_call_id,tool_calls from messages order by id'''):
        series[r['session_id']].append(r)
    edges = {}
    for sid, child in sessions.items():
        pid = child['parent_session_id']
        if pid not in sessions or child['source'] == 'subagent':
            continue
        parent = sessions[pid]
        if (parent['end_reason'] == 'compression' and child['source'] == parent['source']
                and parent['started_at'] <= child['started_at']
                and parent['ended_at'] is not None
                and parent['ended_at'] <= child['started_at'] + 1
                and not parent['rewind_count'] and not child['rewind_count']):
            edges.update(carried(series[pid], series[sid], child['started_at']))
    return edges, series


PROCESS = re.compile(
    r'^\[IMPORTANT: Background process proc_[\w-]+ (?:completed|exited|terminated|matched watch pattern)\b[^\n]*\nCommand: ')
WRAPPER = re.compile(r'^<(environment_context|turn_aborted|recommended_plugins|user_action)>.*?</\1>$', re.S)
BROWSER = re.compile(r'^<in-app-browser-context\b[^>]*>.*?</in-app-browser-context>\s*## My request:\s*', re.S)


def human_source(session):
    # Additional constraint on already admitted messages. The native
    # collector remains responsible for delivery/steering verification.
    return (session['source'] in ('cli', 'tui', 'local')
            and session['created_source'] in (None, 'tui', 'unknown'))


def category(agent, raw, session=None):
    if agent == 'hermes':
        if session['source'] == 'subagent':
            return 'worker'
        if not human_source(session):
            return 'nonhuman'
        if PROCESS.match(raw) and ('\nOutput:' in raw or '\nMatched output:' in raw):
            return 'process'
        if raw.startswith(('[CONTEXT COMPACTION — REFERENCE ONLY]', '[ASYNC DELEGATION BATCH COMPLETE — ',
                           '[Your active task list was preserved across context')):
            return 'internal'
    elif agent == 'codex':
        match = WRAPPER.fullmatch(raw.strip())
        if match and (match[1] != 'user_action' or
                      ('<action>review</action>' in raw and '<results>' in raw)):
            return 'internal'
    return ''



STAMP = re.compile(r'(?<!\S)\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3,9}Z(?=\s)')
ANSI = re.compile(r'\x1b\[[0-9;]*m')


def compact_runs(text, raw):
    # Verify repeated whole lines in the original before operating on
    # the whitespace-flattened projection. Never join separate messages.
    for line, items in groupby(raw.splitlines()):
        count = sum(1 for _ in items)
        line = ' '.join(line.split())
        if count >= 3 and len(line) >= 16:
            text = text.replace(' '.join([line] * count), f'{line} [×{count} lines]', 1)
    return text


def normalize(text, agent, raw=''):
    """Only strip protocol framing or redundant machine prefixes."""
    if agent == 'codex':
        body = BROWSER.sub('', text)
        if body.strip():
            text = body
    text = compact_runs(text, raw)
    marks = list(STAMP.finditer(text))
    if len(marks) >= 3 and (not raw or
            len(re.findall(r'(?m)^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d+Z ', raw)) >= 3):
        # Preserve the first/last timestamps and the actual diagnostics.
        pieces = [text[:marks[0].end()]]
        previous = None
        for index, (start, end) in enumerate(zip(marks, marks[1:])):
            line = text[start.end():end.start()]
            if line != previous:
                pieces.append(line)
            else:
                pieces.append(' [repeat] ' if len(line) > 10 else line)
            previous = line
        pieces.append(text[marks[-1].start():])
        text = ''.join(pieces)
    return terminal_runs(ANSI.sub('', text))


def resolve(rows, text):
    if rows and rows[0]['message_uid'] and len({
            (r['message_uid'], r['timestamp'], r['content']) for r in rows}) == 1:
        return rows[0]
    if len(rows) == 1:
        return rows[0]
    # Old SQLite rows can share a millisecond. Never pick by order.
    plain = ' '.join(text.split())
    matches = [m for m in rows if plain.startswith(' '.join(m['content'].split())[:16])]
    if len(matches) != 1:
        raise ValueError('ambiguous native locator')
    return matches[0]


class Projection:
    """Sidecar records canonical identities without modifying the ledger."""
    def __init__(self, db):
        self.sessions = {x['id']: x for x in db.execute('select * from sessions')}
        self.edges, series = hermes_lineage(db)
        self.process_ids = defaultdict(dict)
        self.users = defaultdict(list)
        self.represented = {}
        self.by_id = {}
        self.audit = {}
        for sid, rows in series.items():
            for row in rows:
                if row['role'] == 'tool' and 'proc_' in (row['content'] or ''):
                    try:
                        pid = json.loads(row['content']).get('session_id')
                    except (ValueError, AttributeError):
                        continue
                    if isinstance(pid, str) and pid.startswith('proc_'):
                        self.process_ids[sid].setdefault(pid, row['id'])
                if row['role'] == 'user':
                    self.by_id[row['id']] = row
                    self.users[sid, int(row['timestamp'] * 1000)].append(row)

    def notice(self, row):
        sid = row['session_id']
        seen = set()
        pid = row['content'].split(' ')[3]
        while sid in self.sessions and sid not in seen:
            seen.add(sid)
            if self.process_ids[sid].get(pid, row['id']) < row['id']:
                return True
            parent = self.sessions.get(self.sessions[sid]['parent_session_id'])
            if (not parent or parent['end_reason'] != 'compression' or
                    parent['source'] != self.sessions[sid]['source']):
                break
            sid = parent['id']
        return False

    def check_owners(self, lower_ms):
        """Fail closed if the only in-window representative would be lost."""
        for record in self.audit.values():
            if record['kind'] != 'restored' or 'original' not in record:
                continue
            key = record['original']
            if int(self.by_id[key]['timestamp'] * 1000) >= lower_ms:
                if key not in self.represented:
                    raise ValueError('missing native representative')
                record['alias_of'] = self.represented[key]

    def raw(self, ev):
        item = self.audit[ev]
        return self.by_id[item['native']]['content'] if 'native' in item else ''

    def inspect(self, ev, sid, at, agent, text):
        item = self.audit[ev] = dict(agent=agent, sid=sid, at=at)
        if agent == 'hermes':
            row = resolve(self.users[sid, at], text)
            ident = row['id']
            item.update(native=ident, uid=row['message_uid'])
            kind = category(agent, row['content'], self.sessions[sid])
            if kind == 'process' and not self.notice(row):
                kind = ''
            seen = set()
            while ident in self.edges:
                if ident in seen:
                    raise ValueError('cyclic carry')
                seen.add(ident)
                ident = self.edges[ident]
            if ident in self.represented and not kind:
                item['alias_of'] = self.represented[ident]
                kind = 'restored'
            if not kind and not seen:
                self.represented[ident] = ev
            if seen:
                item.update(original=ident, original_uid=self.by_id[ident]['message_uid'])
                if not kind:
                    kind = 'restored'
        else:
            kind = category(agent, text)
        item['kind'] = kind or 'human'
        return item['kind']


def encode(data):
    return json.dumps(data, ensure_ascii=False, separators=(',', ':')).encode()


def batches(payload, prompt, limit, *, overhead=8573, output=6000, slope=0.35):
    """Greedy ordered packing. Split only a session too large by itself."""
    cap = int((limit - overhead - output) / slope) - len(prompt)
    tasks = payload['tasks']

    def size(sessions):
        return len(encode(dict(tasks=tasks, sessions=sessions)))

    def fragments(s):
        if size([s]) <= cap:
            yield s
            return
        history = list(s['contextOnly'])
        todo = list(s['evaluate'])
        while todo:
            chunk = dict(s, contextOnly=history[:], evaluate=[])
            while chunk['contextOnly'] and size([dict(chunk, evaluate=todo[:1])]) > cap:
                chunk['contextOnly'].pop(0)
            while todo and size([dict(chunk, evaluate=chunk['evaluate'] + todo[:1])]) <= cap:
                chunk['evaluate'].append(todo.pop(0))
            if not chunk['evaluate']:
                raise ValueError('single instruction cannot fit without alteration')
            yield chunk
            history.extend([['H' + r[0], *r[1:]] for r in chunk['evaluate']])

    packet = []
    for s in payload['sessions']:
        for part in fragments(s):
            if packet and (size(packet + [part]) > cap or packet[-1]['id'] == part['id']):
                yield dict(tasks=tasks, sessions=packet)
                packet = []
            packet.append(part)
    if packet:
        yield dict(tasks=tasks, sessions=packet)



# Restrict repeat elision to unmistakable process tables, stack traces and
# machine logs. Every distinct token sequence stays in the same message.
LOG = re.compile(
    r'(?m)(?:\bTID\s+PRIO?\s+USER|(?:\b\d+ (?:be|rt)/\d+\s+)|'
    r'(?:^|\s)Traceback \(most recent call last\):|'
    r'#[0-9]+ \[private_path omitted\]: |HTTP/\d\.\d" \d{3}|'
    r'##\[group\]|(?:^|\s)\[WebServer\] )')


def terminal_runs(text):
    if not LOG.search(text):
        return text
    words = list(re.finditer(r'\S+', text))
    index = {}
    output = []
    i = 0
    last = 0
    width = 8
    while i + width <= len(words):
        key = text[words[i].start():words[i+width-1].end()]
        prev = index.get(key)
        if prev is None:
            index[key] = i
        elif prev + width <= i:
            n = width
            while (i+n < len(words) and prev+n < i
                   and words[prev+n][0] == words[i+n][0]):
                n += 1
            lo, hi = words[i].start(), words[i+n-1].end()
            if hi-lo >= 256 and text[lo:hi] == text[words[prev].start():words[prev+n-1].end()]:
                output.extend([text[last:lo], f'[repeated output from word {prev+1}, {n} words]'])
                last = hi
                i += n
                continue
        i += 1
    return ''.join(output) + text[last:]
