import json
import sqlite3
import tempfile
import unittest
from contextlib import closing
from pathlib import Path

from compare_benchmarks import compare


class TestBenchmarkComparison(unittest.TestCase):
    def setUp(self):
        root = tempfile.TemporaryDirectory()
        self.addCleanup(root.cleanup)
        self.a = Path(root.name) / "a"
        self.b = Path(root.name) / "b"
        events = [
            ("demo", "gesture", 1000, 2000, "thumb up", 0.8, "null", None),
            ("demo", "visual", 1000, 1001, "frame", None, "null", bytes(3072)),
        ]
        for folder, elapsed in [(self.a, 4), (self.b, 3)]:
            folder.mkdir()
            with closing(sqlite3.connect(folder / "index.sqlite")) as db:
                db.executescript("""
                    CREATE TABLE videos(id,status,duration);
                    INSERT INTO videos VALUES('demo','ready',4000);
                    CREATE TABLE events(video,kind,start,end,label,confidence,words,vector);
                """)
                db.executemany("INSERT INTO events VALUES(?,?,?,?,?,?,?,?)", events)
                db.commit()
            events.reverse()
            (folder / "benchmark.json").write_text(json.dumps({
                "exit_code": 0, "db_integrity": "ok", "elapsed_s": elapsed, "avg_cores": 1,
                "memory_peak_bytes": 2**20, "max_working_set_bytes": 2**19,
                "events_by_kind": {"visual": 1, "gesture": 1},
                "video": {"id": "demo", "status": "ready", "events": 2, "duration_ms": 4000},
            }))

    def test_row_order_does_not_matter(self):
        result = compare(self.a, self.b)
        self.assertTrue(result["same_events"])
        self.assertEqual(result["time_saved_pct"], 25)
        self.assertEqual(result["working_set_peak_mib"], [0.5, 0.5])

    def test_different_embedding(self):
        with closing(sqlite3.connect(self.b / "index.sqlite")) as db:
            db.execute("UPDATE events SET vector=? WHERE kind='visual'", (b"x" * 3072,))
            db.commit()
        result = compare(self.a, self.b)
        self.assertFalse(result["same_events"])
        self.assertEqual(result["different_tracks"], ["visual"])

    def test_source_hash_mismatch(self):
        for folder in [self.a, self.b]:
            (folder / "run.json").write_text(json.dumps({"source_sha256": folder.name}))
        with self.assertRaisesRegex(ValueError, "Source file hashes differ"):
            compare(self.a, self.b)
