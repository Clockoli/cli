import json
import unittest
import re
from active import Replay, clean
from benchmark import propagated
from score import measure
from wire import Codec, item


def turn(**changes):
    return dict(dict(ts=100, tick=180, grant={"a","b","c","d"}, text="verify changes",
                     order=["c","a","b","d"], exact=[], base=[], early=[], follow=True,
                     refs=set(), session="s", switch=False, key=2, past=[1]), **changes)


class ActiveStudy(unittest.TestCase):
    def setUp(self):
        self.replay = Replay({"a":[(80,5,70,"Ice")],"b":[(220,1,2,"New title")],
                              "c":[(10,-3,-2,"Archive")],"d":[(50,1,4,"Stone")]},
                             dict(lo=0,hi=400,timezone="UTC"))

    def test_unrelated_terms_do_not_bar_authorized_options(self):
        windows,offers,det,_,titles = self.replay.snapshot(turn(),180)
        self.assertEqual(set(offers["G"]),{"a","d"})
        self.assertEqual(len(offers["B"]),1)
        self.assertFalse(det)
        self.assertNotIn("b",windows["J"])
        self.assertNotIn("b",titles)
        self.assertIn("b",self.replay.snapshot(turn(),230)[1]["G"])
        self.assertNotIn("c",offers["G"])
        self.assertIn("c",self.replay.snapshot(turn(refs={"c"}),180)[1]["H"])
        self.assertFalse(self.replay.snapshot(turn(grant=set(),refs={"d"}))[1]["H"])

    def test_sanitized(self):
        s = clean("work /home/owner/private https://host/path person@mail.test excluded",re.compile("excluded"),200)
        for forbidden in ("home","host","mail","excluded"):
            self.assertNotIn(forbidden,s)

    def test_context(self):
        old = turn(key=1,past=[],ts=1)
        anchors = {1:("a",90,"high")}
        def trial(e=turn(),prev=old,seeds=anchors):
            return propagated(e,{1:prev},seeds,180)
        self.assertEqual(trial(),(1,"a",1))
        self.assertIsNone(trial(seeds={}))
        self.assertIsNone(trial(seeds={1:("a",190,"high")}))
        self.assertIsNone(trial(seeds={1:("a",90,"low")}))
        for changed in (turn(session="parallel"),turn(grant={"b"}),turn(follow=False),
                        turn(switch=True),turn(ts=86402),turn(past=[])):
            self.assertIsNone(trial(changed))
        self.assertIsNone(trial(prev=turn(text="",grant=set())))
        chain = {k:turn(key=k,ts=k) for k in range(1,10)}
        self.assertEqual(propagated(turn(past=[1,2,3]),chain,anchors,180),(1,"a",3))
        self.assertIsNone(propagated(turn(past=list(chain)),chain,anchors,180))
        chain[2]["switch"] = True
        self.assertIsNone(propagated(turn(past=[1,2,3]),chain,anchors,180))

    def test_compaction_and_resumption(self):
        anchor = turn(key=1,session="verified-logical",ts=0,past=[])
        linked = turn(session="verified-logical",text="Debug the remaining tests")
        seeds = {1:("a",5,"high")}
        self.assertEqual(propagated(linked,{1:anchor},seeds,180),(1,"a",1))
        # A new unlinked conversation must obtain its own authorization.
        self.assertIsNone(propagated(turn(session="new"),{1:anchor},seeds,180))
        self.assertIsNone(propagated(turn(session="verified-logical",ts=99000),{1:anchor},seeds,99000))
        self.assertIsNone(propagated(linked,{1:anchor},{},180))

    def test_packing(self):
        old = turn(key=1,ts=20,past=[])
        e = turn()
        rows = {1:old,2:e}
        a,b = [item(k,r,"G",self.replay.snapshot(r),rows) for k,r in rows.items()]
        codec = Codec.__new__(Codec)
        codec.prefix = b""
        raw,_ = codec.encode([a,b],"G")
        self.assertEqual(json.loads(raw)["requests"][1]["previous"],"Q1")
        b["scope"] = a["scope"] + ("extra",)
        with self.assertRaises(ValueError):
            codec.encode([a,b],"G")
        self.assertEqual(len(list(codec.batches([a,b],"G"))),2)

    def test_denominator(self):
        q = {k:dict(status="confirmed",expected="a",ms=1,total=1) for k in range(3)}
        q[2]["status"] = "negative"
        result = measure(q,[],set(q),{0:["a"],2:["a"]},{0:["a"],1:[],2:["a"]})
        self.assertEqual((result["precision"],result["recall"],result["no_options"]),(.5,.5,1))


if __name__=="__main__":
    unittest.main()
