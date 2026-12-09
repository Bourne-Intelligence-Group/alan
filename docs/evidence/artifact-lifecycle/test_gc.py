import hashlib
import json
from pathlib import Path
import tempfile
import unittest

import garbage_collect
import storage


class GarbageCollectionTest(unittest.TestCase):
    def setUp(self):
        self.scratch = tempfile.TemporaryDirectory()
        self.addCleanup(self.scratch.cleanup)
        self.root = Path(self.scratch.name)
        self.limits = storage.Limits(campaign_bytes=1 << 20, aggregate_bytes=2 << 20,
                                     min_free_bytes=0, control_bytes=65536)

    def entry(self, path, content, retention='transient', canonical=None):
        item = {'campaign': 'campaign', 'path': path, 'sha256': hashlib.sha256(content).hexdigest(),
                'bytes': len(content), 'classification': retention}
        if canonical is not None:
            item['canonical'] = canonical
        return item

    def save(self, entries):
        p = self.root / 'gc.json'
        p.write_text(json.dumps({'version': 1, 'entries': entries}))
        return p

    def apply(self, manifest):
        return garbage_collect.collect(self.root, manifest, apply=True,
                                       expected_manifest_sha256=hashlib.sha256(manifest.read_bytes()).hexdigest())

    def test_dry_run_active_and_idempotent_apply(self):
        with storage.open_campaign(self.root, 'campaign', limits=self.limits) as run:
            run.write('scratch/result', [b'result'], expected_bytes=6)
            manifest = self.save([self.entry('scratch/result', b'result')])
            self.assertEqual(garbage_collect.collect(self.root, manifest)[0]['status'], 'active')
        self.assertEqual(garbage_collect.collect(self.root, manifest)[0]['status'], 'eligible')
        self.assertEqual(self.apply(manifest)[0]['status'], 'removed')
        self.assertEqual(self.apply(manifest)[0]['status'], 'missing')

    def test_protects_pinned_paths_authoritative_and_changed(self):
        with storage.open_campaign(self.root, 'campaign', limits=self.limits) as run:
            run.write('sealed/result', [b'sealed'], expected_bytes=6)
            run.write('scratch/changed', [b'current'], expected_bytes=7)
            run.write('scratch/claim', [b'claim'], expected_bytes=5)
            run.write('scratch/pinned', [b'pinned'], expected_bytes=6)
        manifest = self.save([self.entry('sealed/result', b'sealed'),
                              self.entry('scratch/changed', b'old'),
                              self.entry('scratch/claim', b'claim', 'authoritative'),
                              self.entry('scratch/pinned', b'pinned')])
        with storage.open_campaign(self.root, 'campaign', limits=self.limits) as run:
            garbage_collect.pin(run, 'scratch/pinned')
        result = self.apply(manifest)
        self.assertEqual([r['status'] for r in result], ['protected', 'changed', 'protected', 'protected'])

    def test_protects_sqlite_with_unusual_name(self):
        main = b'SQLite format 3\0' + bytes(84)
        with storage.open_campaign(self.root, 'campaign', limits=self.limits) as run:
            run.write('scratch/extensionless', [main], expected_bytes=len(main))
            run.write('scratch/with-sidecar', [b'frozen'], expected_bytes=6)
            run.write('scratch/with-sidecar-wal', [b'wal'], expected_bytes=3)
        manifest = self.save([self.entry('scratch/extensionless', main),
                              self.entry('scratch/with-sidecar', b'frozen')])
        self.assertEqual([r['status'] for r in self.apply(manifest)], ['protected', 'protected'])

    def test_pin_cannot_be_bypassed_by_case_alias(self):
        with storage.open_campaign(self.root, 'campaign', limits=self.limits) as run:
            path = run.write('scratch/Evidence', [b'old'], expected_bytes=3)
            garbage_collect.pin(run, 'scratch/Evidence')
        if not path.with_name('evidence').exists():
            self.skipTest('requires a case-insensitive filesystem')
        manifest = self.save([self.entry('scratch/evidence', b'old')])
        self.assertEqual(self.apply(manifest)[0]['status'], 'unsafe')
        self.assertTrue(path.exists())

    def test_refuses_aliases_and_missing_canonical(self):
        with storage.open_campaign(self.root, 'campaign', limits=self.limits) as run:
            run.write('scratch/render', [b'raw'], expected_bytes=3)
        campaign = self.root / 'campaigns' / 'campaign' / 'files'
        scratch = campaign / 'scratch'
        (scratch / 'alias').symlink_to(scratch / 'render')
        manifest = self.save([self.entry('scratch/alias', b'raw'),
                              self.entry('scratch/render', b'raw', 'redundant', 'sealed/missing')])
        self.assertEqual([r['status'] for r in self.apply(manifest)],
                         ['unsafe', 'canonical_unavailable'])
        self.assertTrue((scratch / 'render').exists())


if __name__ == '__main__':
    unittest.main()
