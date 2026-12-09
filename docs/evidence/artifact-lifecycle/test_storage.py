import errno
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

from storage import (
    CampaignInUse, Limits, ResourceExhausted, campaign_is_active, campaign_owner,
    lock_aggregate, open_campaign,
)


class StorageTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name) / 'managed'
        self.limits = Limits(campaign_bytes=256 * 1024, aggregate_bytes=512 * 1024,
                             min_free_bytes=0, control_bytes=32 * 1024)

    def test_run_resumes_with_original_completed_contents(self):
        with open_campaign(self.root, 'a', limits=self.limits) as run:
            with self.assertRaises(KeyboardInterrupt):
                with run.transient('temporary', [b'data'], expected_bytes=4) as scratch:
                    self.assertEqual(scratch.read_bytes(), b'data')
                    run.write('done/row', [b'proof'], expected_bytes=5)
                    raise KeyboardInterrupt
            self.assertFalse(scratch.exists())
        with open_campaign(self.root, 'a', limits=self.limits) as run:
            self.assertEqual((run.path / 'done/row').read_bytes(), b'proof')
            with self.assertRaises(FileExistsError):
                run.write('done/row', [b'other'], expected_bytes=5)
            self.assertEqual((run.path / 'done/row').read_bytes(), b'proof')

    def test_tree_promotion_is_atomic_and_cleans_failed_attempt(self):
        with open_campaign(self.root, 'a', limits=self.limits) as run:
            with self.assertRaises(KeyboardInterrupt):
                with run.staged_tree('seal') as tree:
                    tree.write('index', [b'proof'], expected_bytes=5)
                    raise KeyboardInterrupt
            self.assertFalse((run.path / 'seal').exists())
            with run.staged_tree('seal') as tree:
                tree.write('index', [b'proof'], expected_bytes=5)
            self.assertEqual((run.path / 'seal/index').read_bytes(), b'proof')
            self.assertEqual(list(run.staging.iterdir()), [])

    def test_budget_failure_preserves_completed_files_and_cleans_stage(self):
        with open_campaign(self.root, 'a', limits=self.limits) as run:
            run.write('kept', [b'proof'], expected_bytes=5)
            with self.assertRaises(ResourceExhausted) as problem:
                run.write('oversized', [b'no writes'], expected_bytes=self.limits.campaign_bytes)
            self.assertEqual(problem.exception.as_dict()['status'], 'resource_exhausted')
            self.assertEqual(problem.exception.as_dict()['reason'], 'campaign_bytes')
            with self.assertRaises(ResourceExhausted):
                run.write('overrun', [b'12', b'345678'], expected_bytes=3)
            self.assertFalse((run.path / 'overrun').exists())
            self.assertEqual((run.path / 'kept').read_bytes(), b'proof')
            self.assertEqual(list(run.staging.iterdir()), [])

    def test_live_campaign_reservation_blocks_concurrent_admission(self):
        limits = Limits(campaign_bytes=256 * 1024, aggregate_bytes=380 * 1024,
                        min_free_bytes=0, control_bytes=32 * 1024)
        with open_campaign(self.root, 'a', limits=limits):
            with lock_aggregate(self.root):
                self.assertTrue(campaign_is_active(self.root, 'a'))
            with self.assertRaises(CampaignInUse):
                with open_campaign(self.root, 'a', limits=limits):
                    pass
            with self.assertRaises(ResourceExhausted) as problem:
                with open_campaign(self.root, 'b', limits=limits):
                    pass
            self.assertEqual(problem.exception.as_dict()['reason'], 'aggregate_bytes')
        with open_campaign(self.root, 'b', limits=limits):
            pass

    def test_second_admitter_cannot_silently_raise_shared_budget(self):
        larger = Limits(campaign_bytes=256 * 1024, aggregate_bytes=1024 * 1024,
                        min_free_bytes=0, control_bytes=32 * 1024)
        with open_campaign(self.root, 'a', limits=self.limits):
            with self.assertRaisesRegex(ValueError, 'shared storage limits'):
                with open_campaign(self.root, 'b', limits=larger):
                    pass

    def test_admission_preflight_counts_growth_and_free_floor(self):
        with patch('storage.available_bytes', return_value=128 * 1024):
            with self.assertRaises(ResourceExhausted) as problem:
                with open_campaign(self.root, 'a', limits=self.limits):
                    pass
        self.assertEqual(problem.exception.as_dict()['reason'], 'free_bytes')
        self.assertFalse((self.root / 'campaigns/a').exists())

    def test_active_free_space_loss_gives_structured_failure(self):
        with open_campaign(self.root, 'a', limits=self.limits) as run:
            with patch('storage.available_bytes', return_value=0):
                with self.assertRaises(ResourceExhausted) as problem:
                    run.write('late', [b'no'], expected_bytes=2)
            self.assertEqual(problem.exception.as_dict()['reason'], 'free_bytes')
            self.assertFalse((run.path / 'late').exists())

    def test_storage_errors_are_reported_as_resource_exhaustion(self):
        def producer():
            yield b'1'
            raise OSError(errno.ENOSPC, 'no space')

        with open_campaign(self.root, 'a', limits=self.limits) as run:
            with self.assertRaises(ResourceExhausted) as problem:
                run.write('late', producer(), expected_bytes=3)
            self.assertEqual(problem.exception.as_dict()['reason'], 'filesystem_capacity')
            self.assertEqual(list(run.staging.iterdir()), [])
            self.assertFalse((run.path / 'late').exists())

    def test_old_stage_is_reconciled_after_lease_is_released(self):
        with open_campaign(self.root, 'a', limits=self.limits) as run:
            (run.staging / 'partial').write_bytes(b'crash')
            run.write('row', [b'published'], expected_bytes=9)
        with open_campaign(self.root, 'a', limits=self.limits) as run:
            self.assertEqual(list(run.staging.iterdir()), [])
            self.assertEqual((run.path / 'row').read_bytes(), b'published')

    def test_killed_process_preserves_completed_outputs_and_releases_lease(self):
        program = """
from pathlib import Path
import sys
from storage import Limits, open_campaign
limits = Limits(campaign_bytes=262144, aggregate_bytes=524288, min_free_bytes=0,
                control_bytes=32768)
with open_campaign(Path(sys.argv[1]), 'a', limits=limits) as run:
    run.write('row', [b'proof'], expected_bytes=5)
    with run.transient('staged', [b'partial'], expected_bytes=7):
        print('ready', flush=True)
        sys.stdin.buffer.read()
"""
        with subprocess.Popen([sys.executable, '-B', '-c', program, str(self.root)],
                              cwd=Path(__file__).parent, stdin=subprocess.PIPE,
                              stdout=subprocess.PIPE) as worker:
            try:
                self.assertEqual(worker.stdout.readline(), b'ready\n')
                with lock_aggregate(self.root):
                    self.assertTrue(campaign_is_active(self.root, 'a'))
            finally:
                worker.kill()
                worker.wait(timeout=5)
        with open_campaign(self.root, 'a', limits=self.limits) as run:
            self.assertEqual((run.path / 'row').read_bytes(), b'proof')
            self.assertEqual(list(run.staging.iterdir()), [])

    def test_nested_writer_cannot_replace_no_replace_target(self):
        with open_campaign(self.root, 'a', limits=self.limits) as run:
            def chunks():
                run.write('same', [b'first'], expected_bytes=5)
                yield b'second'

            with self.assertRaises(FileExistsError):
                run.write('same', chunks(), expected_bytes=6)
            self.assertEqual((run.path / 'same').read_bytes(), b'first')
            self.assertEqual(list(run.staging.iterdir()), [])

    def test_tree_promotion_cannot_replace_new_empty_destination(self):
        with open_campaign(self.root, 'a', limits=self.limits) as run:
            target = run.path / 'seal'
            with self.assertRaises(FileExistsError):
                with run.staged_tree('seal') as tree:
                    tree.write('index', [b'proof'], expected_bytes=5)
                    target.mkdir()
            self.assertEqual(list(target.iterdir()), [])
            self.assertEqual(list(run.staging.iterdir()), [])

    def test_existing_unowned_scratch_with_reserved_name_is_preserved(self):
        self.root.mkdir()
        pending = self.root / '.admission'
        pending.mkdir()
        sentinel = pending / 'unrelated'
        sentinel.write_bytes(b'keep')
        with self.assertRaisesRegex(ValueError, 'uninitialized storage root'):
            with open_campaign(self.root, 'a', limits=self.limits):
                pass
        self.assertEqual(sentinel.read_bytes(), b'keep')

    def test_replacement_charges_old_and_staged_file_until_promotion(self):
        # Either payload fits individually. The old artifact must remain
        # intact when the staged replacement does not fit beside it.
        with open_campaign(self.root, 'a', limits=self.limits) as run:
            old = b'a' * (120 * 1024)
            run.write('file', [old], expected_bytes=len(old))
            with self.assertRaises(ResourceExhausted):
                run.write('file', [b'b' * len(old)], expected_bytes=len(old), replace=True)
            self.assertEqual((run.path / 'file').read_bytes(), old)
            self.assertEqual(list(run.staging.iterdir()), [])

    def test_campaign_owner_is_immutable_and_checked_on_resume(self):
        with open_campaign(self.root, 'a', limits=self.limits) as run:
            with lock_aggregate(self.root):
                self.assertEqual(campaign_owner(self.root, 'a')['campaign_id'], 'a')
            owner = run.path.parent / '.owner.json'
        owner.write_text('{"campaign_id":"other","uid":0,"version":1}')
        with self.assertRaises(ValueError):
            with open_campaign(self.root, 'a', limits=self.limits):
                pass

    def test_output_outside_campaign_is_refused(self):
        with open_campaign(self.root, 'a', limits=self.limits) as run:
            for name in ('../escape', '/absolute', 'a/../escape'):
                with self.subTest(name=name), self.assertRaises(ValueError):
                    run.write(name, [b'x'], expected_bytes=1)
            (run.path / 'alias').symlink_to(run.staging)
            with self.assertRaises(ValueError):
                run.write('alias/escape', [b'x'], expected_bytes=1)
            self.assertFalse((run.staging / 'escape').exists())

    def test_unmanaged_subprocess_fails_closed(self):
        with open_campaign(self.root, 'a', limits=self.limits) as run:
            with self.assertRaises(ResourceExhausted) as problem:
                run.require_bounded_subprocess()
        self.assertEqual(problem.exception.as_dict()['reason'], 'unbounded_subprocess')


if __name__ == '__main__':
    unittest.main()
