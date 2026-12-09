"""Coverage checks for translating historical projection paths to archive paths."""
import unittest

from verify_historical_publication import METADATA, check_coverage


class HistoricalPublicationTest(unittest.TestCase):
    def fixture(self):
        files = {
            "proof": {"bytes": 3, "sha256": "proof-digest"},
            **{f"_p4-publication/{name}": {"bytes": 3, "sha256": name} for name in METADATA},
        }
        inventory = {
            "original_files": {
                "proof": {"kind": "included", "size": 3, "sha256": "proof-digest"},
                "cache": {"kind": "cache", "size": 90},
            },
            "original_symlinks": {"alias": {"target": "proof"}},
            "original_source_directory": "/historical/resume",
            "policy_sha256": {"symlinks.json": "symlinks.json"},
        }
        origins = {"proof": {"path": "/historical/resume/proof", "sha256": "proof-digest"}}
        return files, inventory, origins

    def test_historical_name_mapping_covers_files_without_old_directories(self):
        files, inventory, origins = self.fixture()
        self.assertEqual(check_coverage(files, inventory, origins, "original-inventory.json"), 1)

    def test_changed_content_or_included_cache_fails(self):
        files, inventory, origins = self.fixture()
        files["proof"]["sha256"] = "changed"
        with self.assertRaisesRegex(ValueError, "original member"):
            check_coverage(files, inventory, origins, "original-inventory.json")
        files, inventory, origins = self.fixture()
        files["cache"] = {"bytes": 90, "sha256": "unexpected"}
        with self.assertRaisesRegex(ValueError, "projected members"):
            check_coverage(files, inventory, origins, "original-inventory.json")


if __name__ == "__main__":
    unittest.main()
