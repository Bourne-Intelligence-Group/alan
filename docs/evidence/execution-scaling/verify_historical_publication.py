"""Resolve historical P4 projection and extraction paths against the sealed archive.

The historical procedures and reports remain evidence of what was run. This
verifier checks the currently retained bytes and the recorded custody bindings.
"""

import argparse
import base64
import hashlib
import json
from pathlib import Path, PurePosixPath

from publication import _inspect, _read_index, chunks, digest, open_regular, relative, require, sha

METADATA = (
    "original-inventory.json",
    "exclusions.json",
    "exclusion-provenance.json",
    "symlinks.json",
    "projection-format.json",
)
STEPS = ("project", "package", "privacy", "verify", "encode")


def load(path):
    with open_regular(path) as file:
        return json.load(file)


def file_hash(path):
    with open_regular(path) as file:
        return digest(chunks(file))


def check_coverage(files, inventory, origins, inventory_sha):
    include = {name: row for name, row in inventory["original_files"].items() if row["kind"] == "included"}
    metadata = {f"_p4-publication/{name}" for name in METADATA}
    require(set(files) == set(include) | metadata and not set(files) & set(inventory["original_symlinks"]),
            "sealed paths differ from projected members")
    require(set(origins) == set(include), "origin coverage mismatch")
    raw = PurePosixPath(inventory["original_source_directory"])
    require(raw.is_absolute(), "invalid original root in inventory")
    for name, row in include.items():
        origin = raw / relative(name)
        require(files[name] == {"bytes": row["size"], "sha256": row["sha256"]} and
                origins[name] == {"path": str(origin), "sha256": row["sha256"]},
                f"changed original member: {name}")
    for name, expected in {"original-inventory.json": inventory_sha, **inventory["policy_sha256"]}.items():
        require(files[f"_p4-publication/{name}"]["sha256"] == expected, f"changed sealed metadata: {name}")
    return len(include)


def check_transport(folder, archive_entries, index_sha, recorded_sha):
    manifest = folder.parent / "transport-01/transport-manifest.json"
    with open_regular(manifest) as file:
        data = file.read(2 * 1024 * 1024 + 1)
    require(sha(data) == recorded_sha, "historical transport manifest differs")
    transport = json.loads(data)
    require(transport["index"]["sha256"] == index_sha and
            len(transport["volumes"]) == len(archive_entries), "transport coverage mismatch")
    count = 0
    for zip_entry, volume in zip(archive_entries, transport["volumes"]):
        require(all(zip_entry[key] == volume[key] for key in ("name", "bytes", "sha256")),
                "transport volume does not bind sealed ZIP")
        with open_regular(folder / zip_entry["name"]) as file:
            for part in volume["parts"]:
                require(0 < part["bytes"] <= 8 * 1024 * 1024, "unbounded transport part")
                raw = file.read(part["bytes"])
                encoded = base64.b64encode(raw)
                require(len(raw) == part["bytes"] and sha(raw) == part["sha256"] and
                        len(encoded) == part["encoded_bytes"] and sha(encoded) == part["encoded_sha256"],
                        f"transport part cannot be regenerated: {part['name']}")
                count += 1
            require(not file.read(1), "transport manifest omitted volume bytes")
    return count


def verify_history(publication, review_index, *, index_sha256):
    publication = Path(publication)
    volumes = publication / "volumes-01"
    seal = publication / "seal-01"
    historic = publication / "seal-review"
    archive, archive_sha = _read_index(volumes, index_sha256)
    projection = load(historic / "final-projection-results.json")
    checks = load(historic / "final-archive-results.json")
    require(projection["ok"] and checks["ok"] and checks["index_sha256"] == archive_sha,
            "historical verification reports disagree with the seal")
    original_path = publication / "seal-prep/inventory-strict.json"
    with open_regular(original_path) as file:
        inventory_data = file.read()
    inventory_sha = sha(inventory_data)
    require(inventory_sha == projection["original_inventory_sha256"] ==
            file_hash(seal / "projection-inventory.json"), "strict inventory mismatch")
    inventory = json.loads(inventory_data)
    for name, expected in inventory["policy_sha256"].items():
        require(file_hash(publication / "seal-prep" / relative(name)) == expected,
                f"changed local policy record: {name}")
    origin_path = seal / "projection-origins.json"
    origins = load(origin_path)
    require(file_hash(origin_path) == projection["projection_origins_sha256"], "origin map changed")
    identity_path = seal / "identity.json"
    identity = load(identity_path)
    require(file_hash(identity_path) == projection["identity_sha256"] and
            identity["original_raw_inventory_sha256"] == inventory_sha and
            archive["identity"] == {**identity, "staged_origins": origins}, "campaign identity mismatch")
    included = check_coverage(archive["files"], inventory, origins, inventory_sha)
    input_manifest_path = volumes / "input-manifest.json"
    input_manifest = {key: archive[key] for key in ("format", "identity", "files", "excluded")}
    require(file_hash(input_manifest_path) == projection["input_manifest_sha256"] and
            load(input_manifest_path) == input_manifest and not archive["excluded"],
            "package input manifest differs from seal")
    for section, prefix in (("reviews", "controller-evidence/"), ("frozen_inputs", "final-campaign-01/")):
        for name, expected in identity[section].items():
            require(archive["files"][prefix + name]["sha256"] == expected, f"changed sealed input: {name}")
    for section in ("publication_tools", "projection_tools"):
        for name, expected in identity[section].items():
            require(file_hash(publication / relative(name)) == expected, f"changed historical tool: {name}")

    reviews = load(review_index)
    require(len(reviews) == projection["review_index_records_checked"] ==
            checks["review_index_records_checked_in_extraction"], "historical review coverage mismatch")
    for row in reviews:
        name = row["path"]
        require(name.startswith("resume/") and archive["files"][name[7:]]["sha256"] == row["sha256"],
                f"changed review: {name}")

    for step in STEPS:
        directory = seal / step
        outcome_path = directory / "outcome.json"
        outcome = load(outcome_path)
        require(outcome["exit"] == 0 and file_hash(outcome_path) == checks["outcomes"][step]["outcome_sha256"],
                f"changed gate outcome: {step}")
        for name, meta in outcome["outputs"].items():
            log = directory / relative(name)
            require(log.lstat().st_size == meta["bytes"] and file_hash(log) == meta["sha256"],
                    f"changed gate output: {step}/{name}")

    privacy_path = seal / "privacy.json"
    privacy = load(privacy_path)
    local_verify = seal / "local-verify.json"
    historical_verify = load(local_verify)
    require(file_hash(privacy_path) == checks["privacy_sha256"] and privacy["ok"] and
            not privacy["findings"] and privacy["index_sha256"] == archive_sha and
            file_hash(local_verify) == checks["local_verify_sha256"] and historical_verify["ok"] and
            historical_verify["index_sha256"] == archive_sha, "historical privacy or verification witness mismatch")
    result = _inspect(volumes, archive, archive_sha)
    require(included == projection["original_included_files"] and
            result["files"] == projection["projection_files"] == privacy["files_scanned"] ==
            historical_verify["files_verified"] == checks["independent_extracted_inodes"] and
            result["bytes"] == historical_verify["bytes_verified"] == privacy["bytes_scanned"],
            "archived bytes and historical verification coverage differ")
    parts = check_transport(volumes, archive["archives"], archive_sha, checks["transport_manifest_sha256"])
    require(parts == checks["transport_parts"], "transport count mismatch")
    return {
        **result,
        "original_included_files": included,
        "sealed_projection_metadata": len(METADATA),
        "historical_review_records": len(reviews),
        "historical_gate_records": len(STEPS),
        "verified_transport_parts": parts,
        "retained_historical_inode_observations": checks["independent_extracted_inodes"],
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("publication", type=Path)
    parser.add_argument("review_index", type=Path)
    parser.add_argument("--index-sha256", required=True)
    args = parser.parse_args()
    print(json.dumps(verify_history(args.publication, args.review_index, index_sha256=args.index_sha256),
                     sort_keys=True))


if __name__ == "__main__":
    main()
