"""Synthetic guard tests. No local history required."""
import sqlite3
import unittest
from resources import exclusive_slice


class TestHistoricalUsage(unittest.TestCase):
    def setUp(self):
        self.db = sqlite3.connect(':memory:')
        self.addCleanup(self.db.close)
        self.db.executescript("""
          CREATE TABLE messages(session_id,role,finish_reason,timestamp,compacted,_compressed_summary,display_kind,id);
          CREATE TABLE sessions(id,ended_at,end_reason,created_source,parent_session_id,rewind_count,started_at,api_call_count,
                                input_tokens,cache_read_tokens,cache_write_tokens,output_tokens,reasoning_tokens);
          CREATE TABLE session_model_usage(session_id,model,api_call_count,input_tokens,cache_read_tokens,
                                           cache_write_tokens,output_tokens,reasoning_tokens,first_seen,last_seen,task);
          INSERT INTO sessions VALUES ('s',NULL,NULL,'tui',NULL,0,1,1,10,20,1,3,2);
          INSERT INTO messages VALUES ('s','user',NULL,1,0,0,NULL,1),('s','assistant','stop',2,0,0,NULL,2);
          INSERT INTO session_model_usage VALUES ('s','model',1,10,20,1,3,2,2,2,''),
                                                 ('s','model',1,10,20,1,3,2,2,2,'background');
        """)

    def test_inclusive_reasoning_and_background(self):
        self.assertEqual(exclusive_slice(self.db, 1000, 2000, 3000)['tokens'], 34)
        self.assertIsNone(exclusive_slice(self.db, 1000, 2000, 2000))

    def test_reject_ambiguous_or_late(self):
        for statement in (
            "UPDATE session_model_usage SET last_seen=5",
            "UPDATE sessions SET input_tokens=12",
            "UPDATE messages SET compacted=1",
            "UPDATE messages SET finish_reason='error'",
            "INSERT INTO messages SELECT * FROM messages WHERE role='user'",
            "INSERT INTO messages VALUES ('s','user',NULL,3,0,0,NULL,3)",
            "UPDATE sessions SET parent_session_id='other'",
            "UPDATE sessions SET rewind_count=1",
            "UPDATE sessions SET ended_at=3",
        ):
            with self.subTest(statement=statement):
                self.db.execute(statement)
                self.assertIsNone(exclusive_slice(self.db, 1000, 2000, 3000))
                self.db.rollback()
