import json
import os
from pathlib import Path
import sqlite3
import subprocess
import tempfile
import unittest

from semantic_trial import Record, Turn, account, encode, invert, prepare, retrieval_files


class Trial(unittest.TestCase):
    week = (100, 900)
    records = [Record("a", "Write a field guide", 110, 150, 170, "Tidal observations"),
               Record("b", "Survey readers", 420, 450, 600),
               Record("c", "Past work", 1, 42, 43)]
    turns = [Turn("i", "x", 190, "Write the opening", 220, "Guide"),
             Turn("j", "x", 260, "Continue", 270, "Guide"),
             Turn("k", "x", 510, "Interview readers", 620)]
    ranks = {"i": ["a", "a"], "j": ["b", "a"], "k": ["b"]}

    def test_joint_dictionary_local_choices(self):
        options, packets = prepare(self.turns[::-1], self.records, self.week, self.ranks, "A")
        self.assertEqual(options["i"], ["a"])
        p, = packets
        self.assertEqual(len(p.body["tasks"]), 2)
        self.assertEqual(len(p.body["sessions"]), 1)
        self.assertEqual(p.body["tasks"]["T1"]["description"], "Tidal observations")
        self.assertEqual([r["text"] for r in p.body["requests"]], [t.text for t in self.turns])
        def response(first):
            return encode({"results": [{"id":"Q1","tasks":first},
                                       {"id":"Q2","tasks":["T2","T1"]},
                                       {"id":"Q3","tasks":[]}]})
        self.assertEqual(account(packets, [response(["T1"])], dict),
                         {"i":["a"], "j":["b","a"], "k":[]})
        for raw in (response(["T2"]), response(["T1","T1"]), '{"results":[]}',
                    response([]).replace("Q2","Q1"), '{"results":[],"results":[]}'):
            with self.assertRaises(ValueError):
                account(packets, [raw], self.fail)

    def test_chronology_and_context(self):
        retrospective, _ = prepare(self.turns, self.records, self.week, {}, "C")
        self.assertEqual(retrospective["i"], ["a","b"])
        live, packets = prepare(self.turns, self.records, self.week, {}, "C-live")
        self.assertEqual(live, {"i":["a"],"j":["a"],"k":["a","b"]})
        self.assertNotIn("Survey readers", packets[0].wire("B").decode())
        self.assertEqual(packets[1].body["sessions"][0]["prior"][0]["text"], self.turns[0].text)
        self.assertNotIn("title", packets[0].body["sessions"][0])
        self.assertEqual(prepare(self.turns, [], self.week, {}, "C")[1], [])

    def test_split_and_rank(self):
        turns = [Turn(str(i),"s",i,"next",i) for i in range(129)]
        _, packets = prepare(turns, self.records, self.week, {}, "C")
        self.assertEqual([len(p.keys) for p in packets], [128, 1])
        self.assertEqual([x["at"] for x in packets[1].body["sessions"][0]["prior"]], [126,127])
        def entry(score):
            return {"ranked_all":[dict(activity_alias="a",score=score,rank=1)],
                    "offers":{"200":["a"]}}
        self.assertEqual(invert({"alpha":entry(1),"beta":entry(2)}), {"a":["beta","alpha"]})

    @unittest.skipUnless(os.getenv("TRIAL_GO_TEST"), "opt-in local FTS integration")
    def test_no_tracker_or_repository(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            db = sqlite3.connect(root/"activity.sqlite")
            db.executescript("""
              create table activities(activity_alias,event_alias,logical_alias,agent,utc,native_status,
                native_turn_alias,title,repository,branch,chunks_json,typed_refs_json,prior_events_json,partial);
              create virtual table activity_fts using fts5(activity_alias unindexed,text);
              insert into activities values('i','e','s','agent','1970-01-01T00:00:00.190Z','completed',
                null,null,null,null,'["Tidal observations"]','[]','[]',0);
              insert into activity_fts values('i','Tidal observations');
            """)
            db.close()
            manifest, graph = retrieval_files(self.records)
            (root/"manifest.json").write_text(encode(manifest))
            (root/"graph.json").write_text(encode(graph))
            out = root/"result"
            subprocess.run([os.environ["TRIAL_GO_TEST"], "-test.run=^TestTrialRetrieval$"], check=True,
                           env=dict(os.environ, TRIAL_INPUT=folder, TRIAL_OUTPUT=str(out),
                                    TRIAL_START="1970-01-01T00:00:00Z", TRIAL_END="1970-01-01T00:00:01Z"))
            tasks = json.loads(out.read_text())["tasks"]
            self.assertEqual(invert(tasks)["i"][0], "a")
            self.assertEqual(tasks["a"]["ranked_all"][0]["term_overlap"], 2)


if __name__ == "__main__":
    unittest.main()
