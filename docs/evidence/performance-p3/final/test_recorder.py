"""Actual child/timeout/privacy failures, not mocked outcome assertions."""
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

from recorder import Recorder, environment, read_observation, write_observation

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / 'artifact-lifecycle'))
from storage import Limits, ResourceExhausted, open_campaign


class RecorderTests(unittest.TestCase):
    def test_repeated_gates_share_one_payload_and_keep_two_observations(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / 'source'
            source.mkdir()
            (source / 'input.txt').write_text('frozen')
            rec = Recorder(root, sources={'source': source})
            expected = rec.snapshot()
            for name in ('one', 'two'):
                rec.run(name, [sys.executable, '-c', 'pass'])
                gate = rec.gates / name
                before = gate / 'before.json'
                after = gate / 'after.json'
                self.assertEqual(read_observation(before), expected)
                actual = read_observation(after)
                self.assertEqual({k: actual[k] for k in expected}, expected)
                self.assertIn('stdout_sha256', actual)
                first, last = (json.loads(p.read_text()) for p in (before, after))
                self.assertNotIn('sources', first)
                self.assertNotIn('tools', last)
                self.assertEqual(first['inventory_sha256'], last['inventory_sha256'])
            self.assertEqual(len(list((root / 'gate-inventories').iterdir())), 1)

    def test_changed_input_is_separately_preserved(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / 'source'
            source.mkdir()
            path = source / 'input.txt'
            path.write_text('before')
            rec = Recorder(root, sources={'source': source})
            with self.assertRaisesRegex(ValueError, 'source/tool bytes changed'):
                rec.run('mutation', [sys.executable, '-c',
                      'from pathlib import Path; Path("source/input.txt").write_text("after")'])
            before, after = (read_observation(rec.gates / 'mutation' / name)
                             for name in ('before.json', 'after.json'))
            self.assertNotEqual(before['sources'], after['sources'])
            self.assertEqual(len(list((root / 'gate-inventories').iterdir())), 2)

    def test_legacy_records_read_and_missing_or_corrupt_objects_fail(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            rec = Recorder(root)
            rec.run('sample', [sys.executable, '-c', 'pass'])
            before = rec.gates / 'sample' / 'before.json'
            legacy = before.with_name('legacy.json')
            legacy.write_text('{"sources":{"bound":{}},"tools":{}}')
            self.assertEqual(read_observation(legacy), {'sources': {'bound': {}}, 'tools': {}})
            obj, = (root / 'gate-inventories').iterdir()
            obj.write_text('{"sources":{},"tools":{}}')
            with self.assertRaisesRegex(ValueError, 'inventory digest'):
                read_observation(before)
            obj.unlink()
            with self.assertRaises(FileNotFoundError):
                read_observation(before)

    def test_managed_observation_writes_are_reserved_and_children_fail_closed(self):
        limits = Limits(campaign_bytes=1 << 20, aggregate_bytes=2 << 20,
                        min_free_bytes=0, control_bytes=65536)
        with tempfile.TemporaryDirectory() as directory:
            with open_campaign(Path(directory), 'managed', limits=limits) as storage:
                rec = Recorder(storage.path, storage=storage)
                gate = rec.gates / 'managed'
                initial_usage = storage.used_bytes
                with self.assertRaises(ResourceExhausted) as failure:
                    rec.run('managed', [sys.executable, '-c', 'pass'])
                self.assertEqual(failure.exception.as_dict()['reason'], 'unbounded_subprocess')
                self.assertFalse(rec.gates.exists())
                self.assertEqual(storage.used_bytes, initial_usage)

                snapshot = rec.snapshot()
                write_observation(rec.root, gate / 'before.json', snapshot, storage=storage)
                write_observation(rec.root, gate / 'after.json', snapshot, storage=storage)
                self.assertGreater(storage.used_bytes, initial_usage)
                self.assertEqual(len(list((rec.root / 'gate-inventories').iterdir())), 1)
                self.assertEqual(read_observation(gate / 'after.json'), snapshot)

    def test_failed_child_status_survives_deleted_executable(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            child = root / 'child'
            child.write_text('#!/bin/sh\nrm -- "$0"\nexit 23\n')
            child.chmod(0o755)
            with self.assertRaises(FileNotFoundError):
                Recorder(root).run('failed', [child], timeout=10)
            gate = root / 'gates/failed'
            self.assertEqual(json.loads((gate / 'outcome.json').read_text())['exit'], 23)
            self.assertTrue((gate / 'postmetadata-error.json').exists())
            with self.assertRaises(FileExistsError):
                Recorder(root).run('failed', [sys.executable, '-c', 'pass'])

    def test_timeout_is_not_success(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            with self.assertRaises(RuntimeError):
                Recorder(root).run('timeout', [sys.executable, '-c', 'import time; time.sleep(30)'], timeout=0.1)
            outcome = json.loads((root / 'gates/timeout/outcome.json').read_text())
            self.assertTrue(outcome['timeout'])
            self.assertEqual(outcome['exit'], -9)

    def test_credentials_are_not_inherited_or_recorded(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            secret = 'synthetic-credential-not-for-recording'
            with patch.dict(os.environ, {'P3_SYNTHETIC_SECRET': secret}):
                env = environment(root)
                path = Recorder(root, env=env).run('privacy', [sys.executable, '-c',
                    'import os; assert "P3_SYNTHETIC_SECRET" not in os.environ'], timeout=10)
            self.assertEqual(path.read_text(), '')
            for file in (root / 'gates/privacy').iterdir():
                self.assertNotIn(secret, file.read_text())


if __name__ == '__main__':
    unittest.main()
