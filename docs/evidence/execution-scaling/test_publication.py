"""Small offline fixtures for split, content-addressed publication seals."""
import hashlib
import json
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

from publication import BudgetExceeded, recover, seal, verify


class PublicationTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory(prefix="alan-publication-test-")
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.source = self.root / "source"
        self.source.mkdir()
        self.output = self.root / "seal"

    def test_repeated_publication_reuses_verified_seal(self):
        (self.source / "result.json").write_bytes(b'{"original":true}')
        result = seal(self.source, self.output, {"commit": "fixture"}, part_bytes=100)
        before = {p.name: (p.stat().st_ino, p.read_bytes()) for p in self.output.iterdir()}
        self.assertEqual(seal(self.source, self.output, {"commit": "fixture"}, part_bytes=100), result)
        self.assertEqual({p.name: (p.stat().st_ino, p.read_bytes()) for p in self.output.iterdir()}, before)
        self.assertEqual({p.name for p in self.root.iterdir()}, {"source", "seal"})
        self.assertGreater(result["archives"], 1)

    def test_verify_detects_corruption_and_wrong_pinned_index(self):
        (self.source / "observations").write_bytes(b"record")
        result = seal(self.source, self.output, {"commit": "fixture"})
        self.assertEqual(verify(self.output, index_sha256=result["index_sha256"]), result)
        with self.assertRaisesRegex(ValueError, "index SHA-256"):
            verify(self.output, index_sha256="0" * 64)
        volume = next(self.output.glob("*.zip"))
        content = volume.read_bytes()
        volume.write_bytes(content[:-1] + bytes([content[-1] ^ 1]))
        with self.assertRaisesRegex(ValueError, "ZIP SHA-256"):
            verify(self.output)
        with self.assertRaises(ValueError):
            recover(self.output, "observations", self.root / "failed")
        self.assertFalse((self.root / "failed").exists())

    def test_selection_maps_origins_without_projection(self):
        (self.source / "private").write_bytes(b"never publish")
        (self.source / "original").write_bytes(b"observations")
        metadata = {"origin": "original", "bytes": 12, "sha256": hashlib.sha256(b"observations").hexdigest()}
        selection = {"files": {"evidence/report": metadata}, "excluded": [{"path": "private", "reason": "private"}]}
        result = seal(self.source, self.output, {"commit": "fixture"}, selection=selection)
        index = json.loads((self.output / "evidence-index.json").read_text())
        self.assertEqual(result["files"], 1)
        self.assertEqual(set(index["files"]), {"evidence/report"})
        self.assertEqual(index["identity"]["origins"]["evidence/report"], "original")
        self.assertEqual(index["excluded"], selection["excluded"])
        with self.assertRaisesRegex(ValueError, "unsafe"):
            seal(self.source, self.root / "bad", {}, selection={"files": {"../escape": metadata}})

    def test_selective_recovery_resolves_alias_and_preserves_sqlite_tuple(self):
        connection = sqlite3.connect(self.source / "z.sqlite")
        self.addCleanup(connection.close)
        connection.execute("PRAGMA journal_mode=WAL")
        connection.execute("PRAGMA wal_autocheckpoint=0")
        connection.execute("CREATE TABLE events (n INTEGER PRIMARY KEY)")
        connection.execute("INSERT INTO events VALUES (17)")
        connection.commit()
        original = {name: (self.source / name).read_bytes()
                    for name in ("z.sqlite", "z.sqlite-wal", "z.sqlite-shm")}
        (self.source / "a.sqlite").write_bytes(original["z.sqlite"])
        result = seal(self.source, self.output, {"commit": "fixture"})
        self.assertEqual(result["payload_files"], 3)
        recovered = self.root / "recovered"
        recover(self.output, "z.sqlite", recovered, sqlite=True, index_sha256=result["index_sha256"])
        self.assertEqual({p.name: p.read_bytes() for p in recovered.iterdir()}, original)
        self.assertEqual((recovered / "z.sqlite").stat().st_nlink, 1)
        with sqlite3.connect(recovered / "z.sqlite") as reader:
            self.assertEqual(reader.execute("SELECT n FROM events").fetchall(), [(17,)])
        self.assertEqual((self.source / "z.sqlite-wal").read_bytes(), original["z.sqlite-wal"])

    def test_cli_requires_explicit_standalone_or_managed_output(self):
        (self.source / "sample").write_bytes(b"evidence")
        identity = self.root / "identity"
        identity.write_text("{}")
        command = [sys.executable, "-B", str(Path(__file__).with_name("publication.py")), "seal",
                   str(self.source), str(self.output), "--identity", str(identity), "--min-free-bytes", "0"]
        self.assertNotEqual(subprocess.run(command, capture_output=True).returncode, 0)
        self.assertFalse(self.output.exists())
        exhausted = subprocess.run(command + ["--standalone", "--max-output-bytes", "1"],
                                   capture_output=True)
        self.assertEqual(exhausted.returncode, 75)
        self.assertEqual(json.loads(exhausted.stderr)["status"], "resource_exhausted")
        self.assertFalse(self.output.exists())

    def test_budget_refuses_and_reaps_partial_stage(self):
        (self.source / "observations").write_bytes(b"bounded")
        with self.assertRaises(BudgetExceeded):
            seal(self.source, self.output, {"commit": "fixture"}, max_output_bytes=1)
        self.assertEqual({p.name for p in self.root.iterdir()}, {"source"})
        seal(self.source, self.output, {"commit": "fixture"})
        with self.assertRaises(BudgetExceeded):
            recover(self.output, "observations", self.root / "failed", max_output_bytes=1)
        self.assertEqual({p.name for p in self.root.iterdir()}, {"source", "seal"})


if __name__ == "__main__":
    unittest.main()
