"""Stream execution evidence to and from P3-compatible ZIP volumes."""

import argparse
import contextlib
import errno
import fcntl
import gzip
import hashlib
import io
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import signal
import stat
import sys
import tarfile
import tempfile
import zipfile


GIB = 1024**3
CHUNK_BYTES = 1024**2
PART_BYTES = 8 * CHUNK_BYTES
MAX_INDEX_BYTES = 64 * CHUNK_BYTES
FORMAT_PREFIX = "alan/performance-p3/raw-evidence/"
FORMAT = FORMAT_PREFIX + "v3"
INDEX_NAME = "evidence-index.json"
LIFECYCLE_DIRECTORY = Path(__file__).resolve().parents[1] / "artifact-lifecycle"


class Cancelled(RuntimeError):
    pass


def cancel(signum, _frame):
    raise Cancelled(signum)


class BudgetExceeded(RuntimeError):
    def __init__(self, requested_bytes, available_bytes, limit):
        super().__init__(f"publication {limit} budget exhausted")
        self.requested_bytes = requested_bytes
        self.available_bytes = max(0, available_bytes)
        self.limit = limit

    def outcome(self):
        return {
            "status": "resource_exhausted",
            "limit": self.limit,
            "requested_bytes": self.requested_bytes,
            "available_bytes": self.available_bytes,
        }


def require(condition, message):
    if not condition:
        raise ValueError(message)


def relative(name):
    require(isinstance(name, str), f"unsafe path {name!r}")
    path = PurePosixPath(name)
    require(name not in ("", ".") and not path.is_absolute() and
            ".." not in path.parts and "\\" not in name and "\x00" not in name and
            path.as_posix() == name, f"unsafe relative path {name!r}")
    return path


def regular(path):
    info = path.lstat()
    require(stat.S_ISREG(info.st_mode), f"expected a regular file at {path}")
    return info


@contextlib.contextmanager
def open_regular(path):
    before = regular(path)
    with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW), "rb") as file:
        opened = os.fstat(file.fileno())
        require(_identity(before) == _identity(opened), f"file changed before reading: {path}")
        yield file
        require(_identity(before) == _identity(os.fstat(file.fileno())) == _identity(regular(path)),
                f"file changed during reading: {path}")


def _identity(info):
    return info.st_dev, info.st_ino, info.st_size, info.st_mtime_ns, info.st_ctime_ns


def chunks(file):
    yield from iter(lambda: file.read(CHUNK_BYTES), b"")


def sha(data):
    return hashlib.sha256(data).hexdigest()


def digest(chunks):
    h = hashlib.sha256()
    for chunk in chunks:
        h.update(chunk)
    return h.hexdigest()


def _json(data):
    return (json.dumps(data, sort_keys=True, separators=(",", ":")) + "\n").encode()


def _metadata(path):
    with open_regular(path) as source:
        return {"bytes": os.fstat(source.fileno()).st_size, "sha256": digest(chunks(source))}


def _payload_key(metadata):
    require(isinstance(metadata, dict) and set(metadata) == {"bytes", "sha256"} and
            type(metadata["bytes"]) is int and metadata["bytes"] >= 0 and
            isinstance(metadata["sha256"], str) and re.fullmatch(r"[0-9a-f]{64}", metadata["sha256"]),
            "invalid file metadata")
    return metadata["bytes"], metadata["sha256"]


def _read_index(folder, pinned):
    with open_regular(folder / INDEX_NAME) as f:
        data = f.read(MAX_INDEX_BYTES + 1)
    require(len(data) <= MAX_INDEX_BYTES, "evidence index exceeds supported size")
    index_sha = sha(data)
    require(pinned is None or index_sha == pinned, "evidence index SHA-256 mismatch")
    index = json.loads(data)
    require(index["format"] in {FORMAT_PREFIX + "v2", FORMAT}, "unsupported evidence format")
    require(isinstance(index["files"], dict) and bool(index["archives"]), "missing evidence index records")
    for name, metadata in index["files"].items():
        relative(name)
        _payload_key(metadata)
    return index, index_sha


class JoinedParts(io.RawIOBase):
    """Verify each ZIP and part from a single stable handle while feeding gzip."""

    def __init__(self, folder, records):
        super().__init__()
        self._source = self._join(folder, records)
        self._buffer = memoryview(b"")
        self.hasher = hashlib.sha256()
        self.byte_count = 0

    def readable(self):
        return True

    def readinto(self, target):
        if not self._buffer:
            self._buffer = memoryview(next(self._source, b""))
        count = min(len(target), len(self._buffer))
        target[:count] = self._buffer[:count]
        self.hasher.update(self._buffer[:count])
        self.byte_count += count
        self._buffer = self._buffer[count:]
        return count

    def close(self):
        self._source.close()
        super().close()

    @staticmethod
    def _join(folder, records):
        for number, record in enumerate(records, 1):
            zip_name = f"alan-p3-raw-{number:03d}.zip"
            member_name = f"alan-p3-raw.tar.gz.part{number:03d}"
            require(record["name"] == zip_name and record["member"] == member_name,
                    "unexpected volume name or order")
            with open_regular(folder / zip_name) as f:
                require(os.fstat(f.fileno()).st_size == record["bytes"], f"ZIP length mismatch: {zip_name}")
                require(digest(chunks(f)) == record["sha256"], f"ZIP SHA-256 mismatch: {zip_name}")
                with zipfile.ZipFile(f) as archive:
                    require(archive.namelist() == [member_name], f"unexpected ZIP member: {zip_name}")
                    require(archive.getinfo(member_name).file_size == record["part_bytes"],
                            f"part length mismatch: {zip_name}")
                    with archive.open(member_name) as member:
                        h = hashlib.sha256()
                        size = 0
                        for data in chunks(member):
                            h.update(data)
                            size += len(data)
                            yield data
                        require(size == record["part_bytes"] and h.hexdigest() == record["part_sha256"],
                                f"part digest mismatch: {zip_name}")


def _inspect(folder, index, index_sha, handler=None):
    files = index["files"]
    seen = set()
    regulars = {}
    inner = None
    with JoinedParts(folder, index["archives"]) as joined, io.BufferedReader(joined) as stream:
        with gzip.GzipFile(fileobj=stream) as decompressed:
            with tarfile.open(fileobj=decompressed, mode="r|") as archive:
                for member in archive:
                    relative(member.name)
                    plain = member.type in (tarfile.REGTYPE, tarfile.AREGTYPE)
                    if member.name == "MANIFEST.json":
                        require(plain and inner is None and member.size <= MAX_INDEX_BYTES,
                                "invalid inner manifest")
                        with archive.extractfile(member) as f:
                            inner = json.load(f)
                        continue
                    require(member.name.startswith("raw/"), "unexpected TAR namespace")
                    name = member.name[4:]
                    require(name in files and name not in seen, f"unexpected or duplicate member: {name}")
                    metadata = files[name]
                    if plain:
                        require(member.size == metadata["bytes"], f"raw length mismatch: {name}")
                        with archive.extractfile(member) as f:
                            key = _payload_key(metadata)
                            h = hashlib.sha256()
                            data = _hashing_chunks(f, h)
                            if handler:
                                handler(key, data)
                            for _ in data:
                                pass
                        require(h.hexdigest() == metadata["sha256"], f"raw SHA-256 mismatch: {name}")
                        regulars[member.name] = metadata
                    else:
                        require(index["format"] == FORMAT and member.islnk() and member.size == 0 and
                                regulars.get(member.linkname) == metadata, f"invalid payload alias: {name}")
                    seen.add(name)
            for rest in chunks(decompressed):
                require(not any(rest), "unexpected data beyond TAR end")
        require(joined.byte_count == index["tar_gzip_bytes"] and
                joined.hasher.hexdigest() == index["tar_gzip_sha256"], "joined gzip digest mismatch")
    require(seen == set(files), "archive does not cover all indexed paths")
    require(inner == {key: index[key] for key in ("format", "identity", "files", "excluded")},
            "inner and outer evidence manifests differ")
    payload_bytes = sum(entry["bytes"] for entry in regulars.values())
    if index["format"] == FORMAT:
        require(len(regulars) == index["payload_files"] and payload_bytes == index["payload_bytes"],
                "payload inventory mismatch")
    return {
        "ok": True,
        "index_sha256": index_sha,
        "tar_gzip_sha256": index["tar_gzip_sha256"],
        "archives": len(index["archives"]),
        "files": len(seen),
        "bytes": sum(entry["bytes"] for entry in files.values()),
        "payload_files": len(regulars),
        "payload_bytes": payload_bytes,
    }


def verify(folder, *, index_sha256=None):
    """Verify archive identity, every part, member, alias and index entry."""
    folder = Path(folder)
    index, index_sha = _read_index(folder, index_sha256)
    return _inspect(folder, index, index_sha)


def _hashing_chunks(file, h):
    for data in chunks(file):
        h.update(data)
        yield data


def _file_cost(expected_bytes, block):
    return ((expected_bytes + block - 1) // block + 1) * block


class LocalTree:
    """Bound a single standalone staging tree; parent flock excludes sibling writers."""

    def __init__(self, path, max_output_bytes, min_free_bytes, block):
        self.path = path
        self.limit = max_output_bytes
        self.reserve = min_free_bytes
        self.block = block
        self.used = block

    def write(self, relative_path, source, *, expected_bytes):
        target = self.path / relative(str(relative_path))
        parents = []
        parent = target.parent
        while not parent.exists():
            parents.append(parent)
            parent = parent.parent
        requested = _file_cost(expected_bytes, self.block) + len(parents) * self.block
        available = self.limit - self.used
        if requested > available:
            raise BudgetExceeded(requested, available, "output")
        free = shutil.disk_usage(self.path).free - self.reserve
        if requested > free:
            raise BudgetExceeded(requested, free, "free_space")
        target.parent.mkdir(parents=True, exist_ok=True)
        self.used += requested
        received = 0
        with target.open("xb") as f:
            for data in source:
                if received + len(data) > expected_bytes:
                    raise BudgetExceeded(len(data), expected_bytes - received, "declared_output")
                available = shutil.disk_usage(self.path).free - self.reserve
                if len(data) > available:
                    raise BudgetExceeded(len(data), available, "free_space")
                f.write(data)
                received += len(data)
            require(received == expected_bytes, "stage writer supplied fewer bytes than reserved")
            f.flush()
            os.fsync(f.fileno())
            actual = os.fstat(f.fileno()).st_blocks * 512
            charged = _file_cost(expected_bytes, self.block)
            if actual > charged:
                raise BudgetExceeded(actual, charged, "filesystem_allocation")
        return target


@contextlib.contextmanager
def local_stage(output, max_output_bytes, min_free_bytes):
    sys.path.insert(0, str(LIFECYCLE_DIRECTORY))
    from storage import _rename_exclusive, _sync_directory

    parent = output.parent.resolve(strict=True)
    fd = os.open(parent, os.O_RDONLY | os.O_DIRECTORY)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        require(not output.exists() and not output.is_symlink(), f"destination already exists: {output}")
        block = max(4096, os.fstatvfs(fd).f_frsize)
        if block > max_output_bytes:
            raise BudgetExceeded(block, max_output_bytes, "output")
        free = shutil.disk_usage(parent).free - min_free_bytes
        if block > free:
            raise BudgetExceeded(block, free, "free_space")
        with tempfile.TemporaryDirectory(prefix=".alan-evidence-", dir=parent) as tmp:
            stage = Path(tmp)
            yield LocalTree(stage, max_output_bytes, min_free_bytes, block)
            _sync_directory(stage)
            _rename_exclusive(stage, output)
            _sync_directory(parent)
    except OSError as exc:
        if exc.errno in {errno.ENOSPC, errno.EDQUOT}:
            raise BudgetExceeded(0, 0, "filesystem") from exc
        raise
    finally:
        os.close(fd)


class CappedTree:
    """Publication-specific cap underneath the shared campaign lease."""

    def __init__(self, tree, limit, block):
        self.tree = tree
        self.limit = limit
        self.block = block
        self.used = block
        self.path = tree.path

    def write(self, path, source, *, expected_bytes):
        requested = _file_cost(expected_bytes, self.block)
        parent = (self.path / path).parent
        while not parent.exists():
            requested += self.block
            parent = parent.parent
        available = self.limit - self.used
        if requested > available:
            raise BudgetExceeded(requested, available, "output")
        target = self.tree.write(path, source, expected_bytes=expected_bytes)
        self.used += requested
        return target


@contextlib.contextmanager
def _stage(destination, max_output_bytes, min_free_bytes, campaign):
    if campaign is None:
        with local_stage(destination, max_output_bytes, min_free_bytes) as tree:
            yield tree
        return
    name = destination.resolve().relative_to(campaign.path.resolve()).as_posix()
    block = max(4096, os.statvfs(campaign.path).f_frsize)
    if block > max_output_bytes:
        raise BudgetExceeded(block, max_output_bytes, "output")
    with campaign.staged_tree(relative(name)) as tree:
        yield CappedTree(tree, max_output_bytes, block)


def recover(folder, name, destination, *, sqlite=False, index_sha256=None,
            max_output_bytes=2 * GIB, min_free_bytes=16 * GIB, campaign=None):
    """Recover one verified member, or one SQLite tuple, into a new directory."""
    folder, destination = Path(folder), Path(destination)
    relative(name)
    index, index_sha = _read_index(folder, index_sha256)
    files = index["files"]
    require(name in files, f"no indexed member: {name}")
    names = [name]
    if sqlite:
        require(not name.endswith(("-wal", "-shm")), "select the main SQLite database for tuple recovery")
        sidecars = [name + suffix for suffix in ("-wal", "-shm")]
        present = [sidecar for sidecar in sidecars if sidecar in files]
        require(len(present) in (0, 2), "incomplete SQLite sidecar pair")
        names.extend(present)
    wanted = {}
    for member in names:
        wanted.setdefault(_payload_key(files[member]), []).append(Path(member).name)
    if campaign is None:
        check_root = destination.parent
    else:
        check_root = campaign.path
    block = max(4096, os.statvfs(check_root).f_frsize)
    planned_bytes = block + sum(_file_cost(files[member]["bytes"], block) for member in names)
    if planned_bytes > max_output_bytes:
        raise BudgetExceeded(planned_bytes, max_output_bytes, "output")
    with _stage(destination, max_output_bytes, min_free_bytes, campaign) as stage:
        def recover_matching(key, data):
            targets = wanted.pop(key, [])
            if not targets:
                return
            first, *other = targets
            saved = stage.write(first, data, expected_bytes=key[0])
            for target in other:
                with open_regular(saved) as f:
                    stage.write(target, chunks(f), expected_bytes=key[0])

        result = _inspect(folder, index, index_sha, recover_matching)
        require(not wanted, "missing selected evidence payload")
    return {**result, "recovered": names}


def _origin(source, name):
    path = source / relative(name)
    require(path.resolve(strict=True) == path and path.is_relative_to(source),
            f"source path traverses a symlink: {name}")
    regular(path)
    return path


def _inventory(source, selection):
    if selection is None:
        def on_walk_error(exc):
            raise exc

        origins = {}
        for current, folders, names in os.walk(source, onerror=on_walk_error):
            directory = Path(current)
            for folder in folders:
                require(not (directory / folder).is_symlink(), f"unexpected source directory alias: {folder}")
            for name in names:
                path = directory / name
                origins[path.relative_to(source).as_posix()] = path.relative_to(source).as_posix()
        files = {name: _metadata(_origin(source, name)) for name in sorted(origins)}
        return origins, files, []
    require(isinstance(selection["files"], dict) and isinstance(selection.get("excluded", []), list),
            "invalid publication selection")
    origins = {}
    files = {}
    for name, entry in sorted(selection["files"].items()):
        relative(name)
        origin = entry["origin"]
        metadata = {key: entry[key] for key in ("bytes", "sha256")}
        _payload_key(metadata)
        require(_metadata(_origin(source, origin)) == metadata, f"source changed: {origin}")
        origins[name] = origin
        files[name] = metadata
    return origins, files, selection.get("excluded", [])


class VolumeWriter:
    """Split gzip into bounded RAM buffers and reserve each ZIP before writing."""

    def __init__(self, stage, part_bytes):
        self.stage = stage
        self.part_bytes = part_bytes
        self.pending = bytearray()
        self.entries = []
        self.hasher = hashlib.sha256()
        self.total = 0

    def write(self, data):
        self.hasher.update(data)
        self.total += len(data)
        remaining = memoryview(data)
        while remaining:
            count = min(len(remaining), self.part_bytes - len(self.pending))
            self.pending.extend(remaining[:count])
            remaining = remaining[count:]
            if len(self.pending) == self.part_bytes:
                self.emit()
        return len(data)

    def flush(self):
        pass

    def emit(self):
        if not self.pending:
            return
        number = len(self.entries) + 1
        zip_name = f"alan-p3-raw-{number:03d}.zip"
        member = f"alan-p3-raw.tar.gz.part{number:03d}"
        buffer = io.BytesIO()
        with zipfile.ZipFile(buffer, "w", compression=zipfile.ZIP_STORED) as archive:
            archive.writestr(zipfile.ZipInfo(member), self.pending)
        stable_zip = buffer.getvalue()
        self.stage.write(zip_name, (stable_zip,), expected_bytes=len(stable_zip))
        self.entries.append({
            "name": zip_name, "bytes": len(stable_zip), "sha256": sha(stable_zip),
            "member": member, "part_bytes": len(self.pending), "part_sha256": sha(self.pending),
        })
        self.pending.clear()


def _write_archive(stage, part_bytes, inner, inner_bytes, source, origins):
    volumes = VolumeWriter(stage, part_bytes)
    payloads = {}
    with gzip.GzipFile(fileobj=volumes, mode="wb", mtime=0) as compressed:
        with tarfile.open(fileobj=compressed, mode="w|", format=tarfile.PAX_FORMAT) as archive:
            for name, metadata in inner["files"].items():
                member = tarfile.TarInfo("raw/" + name)
                key = _payload_key(metadata)
                member.size = key[0]
                if key in payloads:
                    member.type = tarfile.LNKTYPE
                    member.size = 0
                    member.linkname = payloads[key]
                    archive.addfile(member)
                else:
                    with open_regular(_origin(source, origins[name])) as origin:
                        archive.addfile(member, origin)
                    payloads[key] = member.name
            member = tarfile.TarInfo("MANIFEST.json")
            member.size = len(inner_bytes)
            archive.addfile(member, io.BytesIO(inner_bytes))
    volumes.emit()
    return {
        **inner,
        "archives": volumes.entries,
        "tar_gzip_bytes": volumes.total,
        "tar_gzip_sha256": volumes.hasher.hexdigest(),
        "payload_files": len(payloads),
        "payload_bytes": sum(key[0] for key in payloads),
    }


def seal(source, output, identity, *, selection=None, part_bytes=PART_BYTES,
         max_output_bytes=2 * GIB, min_free_bytes=16 * GIB, campaign=None):
    """Create or reuse an immutable, verified seal directly from selected origins."""
    source = Path(source).resolve(strict=True)
    output = Path(output)
    require(not output.resolve().is_relative_to(source), "seal destination must be outside the source")
    require(0 < part_bytes <= 23 * CHUNK_BYTES, "invalid part size")
    require(isinstance(identity, dict) and "origins" not in identity, "invalid campaign identity")
    origins, files, excluded = _inventory(source, selection)
    inner = dict(format=FORMAT, identity={**identity, "origins": origins}, files=files, excluded=excluded)
    inner_bytes = _json(inner)
    require(len(inner_bytes) <= MAX_INDEX_BYTES, "evidence manifest exceeds supported size")
    if output.exists():
        index, index_sha = _read_index(output, None)
        require(inner == {key: index[key] for key in inner}, "existing seal represents different evidence")
        return _inspect(output, index, index_sha)
    with _stage(output, max_output_bytes, min_free_bytes, campaign) as stage:
        index = _write_archive(stage, part_bytes, inner, inner_bytes, source, origins)
        require((origins, files, excluded) == _inventory(source, selection), "publication sources changed")
        data = _json(index)
        require(len(data) <= MAX_INDEX_BYTES, "evidence index exceeds supported size")
        stage.write(INDEX_NAME, (data,), expected_bytes=len(data))
        result = _inspect(stage.path, index, sha(data))
    return result


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    check = commands.add_parser("verify")
    check.add_argument("seal", type=Path)
    check.add_argument("--index-sha256")
    extract = commands.add_parser("recover")
    extract.add_argument("seal", type=Path)
    extract.add_argument("member")
    extract.add_argument("destination", type=Path)
    extract.add_argument("--index-sha256")
    extract.add_argument("--sqlite", action="store_true")
    create = commands.add_parser("seal")
    create.add_argument("source", type=Path)
    create.add_argument("destination", type=Path)
    create.add_argument("--identity", required=True, type=Path)
    create.add_argument("--selection", type=Path)
    for command in (extract, create):
        command.add_argument("--max-output-bytes", default=2 * GIB, type=int)
        command.add_argument("--min-free-bytes", default=16 * GIB, type=int)
        mode = command.add_mutually_exclusive_group(required=True)
        mode.add_argument("--storage-root", type=Path)
        mode.add_argument("--standalone", action="store_true",
                          help="bounded single destination without the shared reservation ledger")
        command.add_argument("--campaign-id")
        command.add_argument("--campaign-bytes", default=12 * GIB, type=int)
        command.add_argument("--aggregate-bytes", default=18 * GIB, type=int)
    args = parser.parse_args(argv)
    if args.command == "verify":
        print(json.dumps(verify(args.seal, index_sha256=args.index_sha256), sort_keys=True))
        return 0
    require(bool(args.storage_root) == bool(args.campaign_id), "managed mode requires both storage root and campaign ID")
    require(args.max_output_bytes > 0 and args.min_free_bytes >= 0, "invalid storage limit")
    kwargs = dict(max_output_bytes=args.max_output_bytes, min_free_bytes=args.min_free_bytes)
    context = contextlib.nullcontext(None)
    budget_errors = (BudgetExceeded,)
    if args.storage_root:
        sys.path.insert(0, str(LIFECYCLE_DIRECTORY))
        from storage import Limits, ResourceExhausted, open_campaign
        limits = Limits(campaign_bytes=args.campaign_bytes, aggregate_bytes=args.aggregate_bytes,
                        min_free_bytes=args.min_free_bytes)
        context = open_campaign(args.storage_root, args.campaign_id, limits=limits)
        budget_errors += (ResourceExhausted,)
    previous = signal.signal(signal.SIGTERM, cancel)
    try:
        with context as campaign:
            if args.command == "recover":
                result = recover(args.seal, args.member, args.destination, sqlite=args.sqlite,
                                 index_sha256=args.index_sha256, campaign=campaign, **kwargs)
            else:
                selection = json.loads(args.selection.read_bytes()) if args.selection else None
                result = seal(args.source, args.destination, json.loads(args.identity.read_bytes()),
                              selection=selection, campaign=campaign, **kwargs)
    except budget_errors as exc:
        outcome = exc.outcome() if isinstance(exc, BudgetExceeded) else exc.as_dict()
        print(json.dumps(outcome, sort_keys=True), file=sys.stderr)
        return 75
    except (Cancelled, KeyboardInterrupt) as exc:
        signum = exc.args[0] if isinstance(exc, Cancelled) else signal.SIGINT
        print(json.dumps({"status": "cancelled", "signal": int(signum)}, sort_keys=True), file=sys.stderr)
        return 128 + signum
    finally:
        signal.signal(signal.SIGTERM, previous)
    print(json.dumps(result, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
