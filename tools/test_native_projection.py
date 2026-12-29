import json
import sqlite3
import unittest

import native_projection as p


def msg(n, role, text, time, uid=None):
    return dict(id=n, role=role, content=text, timestamp=time, message_uid=uid,
                tool_calls=None, tool_call_id=None)


class ProjectionTests(unittest.TestCase):
    def test_legacy_prefix(self):
        a = [msg(1,'user','again',1), msg(2,'assistant','fine',2)]
        b = [msg(3,'user','again',10), msg(4,'assistant','fine',10.01),
             msg(5,'user','again',20), msg(6,'assistant','fine',21)]
        self.assertEqual(p.carried(a,b,9), {3:1})
        self.assertFalse(p.carried(a,b[:1],9))
        self.assertFalse(p.carried(a,b[2:],9))

    def test_current_uid(self):
        original = msg(10,'user','inspect',4,'x')
        self.assertEqual(p.carried([original],[dict(original,id=11)],10),{11:10})
        for change in (dict(timestamp=5),dict(message_uid='other'),dict(content='new')):
            self.assertFalse(p.carried([original],[dict(original,id=12,**change)],10))

    def test_handoff_after_open_call(self):
        a = [msg(1,'user','ship',1)]
        b = [msg(2,'user','ship',4),
             dict(msg(3,'assistant','',4.01),tool_calls='[{"id":"job"}]'),
             dict(msg(4,'tool','ok',4.02),tool_call_id='job')]
        self.assertEqual(p.carried(a,b,2), {2:1})
        b[-1]['tool_call_id']='different'
        self.assertFalse(p.carried(a,b,2))

    def test_no_cross_session_text_merge(self):
        with sqlite3.connect(':memory:') as db:
            db.row_factory = sqlite3.Row
            db.executescript("""
            create table sessions(id,source,created_source,parent_session_id,
                started_at,ended_at,end_reason,rewind_count);
            create table messages(id,session_id,role,message_uid,timestamp,
                content,tool_call_id,tool_calls);
            insert into sessions values ('a','cli',null,null,0,3,'close',0),
                ('b','cli',null,'a',4,9,'close',0),
                ('c','subagent',null,'a',4,9,'close',0);
            insert into messages values (1,'a','user','u',1,'yes',null,null),
                (2,'a','assistant','v',2,'ok',null,null),
                (3,'b','user','w',4,'yes',null,null),
                (4,'b','assistant','z',4.01,'ok',null,null),
                (5,'c','user','p',4,'yes',null,null);
            """)
            projection = p.Projection(db)
            self.assertFalse(projection.edges)
            self.assertEqual(projection.inspect('u','b',4000,'hermes','yes'),'human')
            self.assertEqual(projection.inspect('v','c',4000,'hermes','yes'),'worker')
            db.execute("update sessions set end_reason='compression' where id='a'")
            self.assertEqual(p.hermes_lineage(db)[0],{3:1})
            db.execute("update sessions set rewind_count=1 where id='a'")
            self.assertFalse(p.hermes_lineage(db)[0])
            note = '[IMPORTANT: Background process proc_test exited (exit code 1).\nCommand: true\nOutput:\ntext]'
            db.execute("insert into messages values(8,'b','user','n',8,?,null,null)", (note,))
            self.assertEqual(p.Projection(db).inspect('n','b',8000,'hermes',note),'human')
            db.execute("insert into messages values(7,'b','tool','y',7,?,'call',null)",
                       (json.dumps({'session_id':'proc_test'}),))
            self.assertEqual(p.Projection(db).inspect('n','b',8000,'hermes',note),'process')

    def test_wrappers(self):
        self.assertEqual(p.category('codex','<turn_aborted>stop</turn_aborted>'),'internal')
        self.assertFalse(p.category('codex','<turn_aborted>stop</turn_aborted> review'))
        self.assertEqual(p.normalize('<in-app-browser-context a="x">url</in-app-browser-context> ## My request: Привет','codex'),'Привет')
        self.assertEqual(p.normalize('λ'*20000,'hermes'),'λ'*20000)

    def test_terminal(self):
        line = 'server polling request'
        raw = '\n'.join([line]*8)
        self.assertEqual(p.normalize(' '.join([line]*8),'hermes',raw),line+' [×8 lines]')
        body = 'Traceback (most recent call last): '+'unit abc '*70
        result = p.normalize(body+body+' ValueError: bad','codex')
        self.assertIn('ValueError: bad', result)
        self.assertIn('repeated output', result)

    def test_batches(self):
        def session(i, n):
            return dict(id=str(i),titles=[],contextOnly=[],
                        evaluate=[[f'Q{i}{j}',j,'detail'*12] for j in range(n)])
        data = dict(tasks={'T1':{}},sessions=[session(1,2),session(2,2),session(3,8)])
        split = list(p.batches(data,b'',450,overhead=0,output=0,slope=1))
        self.assertEqual([s['id'] for b in split for s in b['sessions']][:2],['1','2'])
        self.assertTrue(all(len(p.encode(b))<=450 for b in split))
        self.assertTrue(split[-1]['sessions'][0]['contextOnly'])
        self.assertEqual([q for b in split for s in b['sessions'] for q in s['evaluate']],
                         [q for s in data['sessions'] for q in s['evaluate']])
        with self.assertRaises(ValueError):
            list(p.batches(data,b'',10,overhead=0,output=0,slope=1))

if __name__ == '__main__':
    unittest.main()
