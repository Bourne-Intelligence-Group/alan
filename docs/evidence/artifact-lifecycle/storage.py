"""Local storage leases and bounded writes for harness-owned experiment artifacts.

Limits govern conservative filesystem accounting for these APIs. A writable Path
is deliberately not a reservation. Arbitrary child-process writes require a
separately provisioned filesystem quota and are outside this implementation.
"""
from contextlib import contextmanager
import ctypes
from dataclasses import dataclass
import errno
import fcntl
import json
import os
from pathlib import Path
import re
import shutil
import stat
import sys
import tempfile
import threading


GIB = 1 << 30
BLOCK = 4096
MANAGED_METADATA = 8 * BLOCK
CAMPAIGN_NAME = re.compile(r'[A-Za-z0-9][A-Za-z0-9._-]{0,95}\Z')


@dataclass(frozen=True)
class Limits:
    campaign_bytes: int = 12 * GIB
    aggregate_bytes: int = 18 * GIB
    min_free_bytes: int = 16 * GIB
    control_bytes: int = 256 << 20

    def __post_init__(self):
        values = (self.campaign_bytes, self.aggregate_bytes, self.min_free_bytes, self.control_bytes)
        if any(type(value) is not int or value < 0 for value in values):
            raise ValueError('storage limits must be nonnegative integer bytes')
        if not MANAGED_METADATA <= self.control_bytes < self.campaign_bytes <= self.aggregate_bytes:
            raise ValueError('control, per-campaign and aggregate limits must be ordered')


class CampaignInUse(RuntimeError):
    pass


class ResourceExhausted(RuntimeError):
    def __init__(self, campaign_id, operation, reason, requested_bytes, available_bytes):
        self.campaign_id = campaign_id
        self.operation = operation
        self.reason = reason
        self.requested_bytes = requested_bytes
        self.available_bytes = available_bytes
        super().__init__(f'{campaign_id}: {operation}: {reason}')

    def as_dict(self):
        return {
            'status': 'resource_exhausted',
            'campaign_id': self.campaign_id,
            'operation': self.operation,
            'reason': self.reason,
            'requested_bytes': self.requested_bytes,
            'available_bytes': self.available_bytes,
        }


def available_bytes(path):
    info = os.statvfs(path)
    return info.f_frsize * info.f_bavail


def _nearest_directory(path):
    while not path.exists():
        path = path.parent
    if not path.is_dir():
        raise ValueError(f'expected a directory: {path}')
    return path


def _directory(path, *, create=False):
    if create:
        path.mkdir(exist_ok=True, mode=0o700)
    if not stat.S_ISDIR(path.lstat().st_mode):
        raise ValueError(f'unsafe managed directory: {path}')
    return path


def _identifier(name):
    if not isinstance(name, str) or not CAMPAIGN_NAME.fullmatch(name):
        raise ValueError('invalid campaign ID')
    return name


def _regular(stat_result):
    return stat.S_ISREG(stat_result.st_mode) and stat_result.st_nlink == 1


def _lock_file(path, *, create=False):
    flags = os.O_RDWR | os.O_NOFOLLOW | os.O_CLOEXEC
    flags |= os.O_CREAT if create else 0
    fd = os.open(path, flags, 0o600)
    if not _regular(os.fstat(fd)):
        os.close(fd)
        raise ValueError(f'unsafe lock: {path}')
    return fd


@contextmanager
def lock_aggregate(root):
    """Serialize admissions and exclusive GC. Callers must hold this during GC."""
    root = _directory(Path(root))
    lock = _lock_file(root / '.aggregate.lock', create=True)
    try:
        fcntl.flock(lock, fcntl.LOCK_EX)
        yield
    finally:
        os.close(lock)


def campaign_is_active(root, campaign_id):
    """Check the held lease while the caller holds the aggregate lock."""
    directory = Path(root) / 'campaigns' / _identifier(campaign_id)
    if not directory.exists():
        return False
    campaign_owner(root, campaign_id)
    lock = _lock_file(directory / '.lease')
    try:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            return True
        return False
    finally:
        os.close(lock)


def _owner_record(campaign_id):
    return {'version': 1, 'campaign_id': campaign_id, 'uid': os.geteuid()}


def campaign_owner(root, campaign_id):
    """Return the validated, immutable ownership record for a managed campaign."""
    campaign_id = _identifier(campaign_id)
    directory = _directory(Path(root) / 'campaigns' / campaign_id)
    path = directory / '.owner.json'
    expected = _owner_record(campaign_id)
    if _read_metadata(path) != expected:
        raise ValueError(f'campaign owner mismatch: {path}')
    return expected


def _read_metadata(path):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC)
    with os.fdopen(fd, 'rb') as record:
        metadata = os.fstat(record.fileno())
        if not _regular(metadata) or metadata.st_size > 256 or metadata.st_uid != os.geteuid():
            raise ValueError(f'unsafe storage metadata: {path}')
        return json.load(record)


def _write_metadata(path, metadata):
    with path.open('x') as record:
        json.dump(metadata, record, separators=(',', ':'))
        record.flush()
        os.fsync(record.fileno())


def _check_initial_root(root):
    config = root / '.limits.json'
    if config.exists() or config.is_symlink():
        return
    if any(p.name not in ('.aggregate.lock', '.limits.pending') for p in root.iterdir()):
        raise ValueError(f'uninitialized storage root is not empty: {root}')


def _shared_limits(root, limits):
    _check_initial_root(root)
    expected = {
        'version': 1,
        'uid': os.geteuid(),
        'aggregate_bytes': limits.aggregate_bytes,
        'min_free_bytes': limits.min_free_bytes,
    }
    config = root / '.limits.json'
    if config.exists() or config.is_symlink():
        if _read_metadata(config) != expected:
            raise ValueError('configured shared storage limits differ from the requested limits')
        return
    pending = root / '.limits.pending'
    if pending.exists() or pending.is_symlink():
        item = pending.lstat()
        if not _regular(item) or item.st_uid != os.geteuid() or item.st_size > 256:
            raise ValueError(f'unsafe incomplete storage configuration: {pending}')
        if _read_metadata(pending) != expected:
            raise ValueError(f'incomplete storage configuration must be reviewed: {pending}')
    else:
        _write_metadata(pending, expected)
    _rename_exclusive(pending, config)
    _sync_directory(root)


def _sync_directory(path):
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def _rename_exclusive(source, target):
    # A plain Python rename may replace existing files and empty directories.
    # Use the system's atomic no-replace operation on the supported hosts.
    libc = ctypes.CDLL(None, use_errno=True)
    if sys.platform == 'darwin':
        rename = libc.renamex_np
        rename.argtypes = [ctypes.c_char_p, ctypes.c_char_p, ctypes.c_uint]
        args = (os.fsencode(source), os.fsencode(target), 4)  # RENAME_EXCL
    elif sys.platform.startswith('linux') and hasattr(libc, 'renameat2'):
        rename = libc.renameat2
        rename.argtypes = [ctypes.c_int, ctypes.c_char_p, ctypes.c_int,
                           ctypes.c_char_p, ctypes.c_uint]
        args = (-100, os.fsencode(source), -100, os.fsencode(target), 1)  # AT_FDCWD, RENAME_NOREPLACE
    else:
        raise OSError(errno.ENOTSUP, 'atomic no-replace rename unavailable', str(target))
    if rename(*args):
        problem = ctypes.get_errno()
        raise OSError(problem, os.strerror(problem), str(target))


def _recover_admission(root, device):
    pending = root / '.admission'
    if not (pending.exists() or pending.is_symlink()):
        return
    _directory(pending)
    if pending.stat().st_dev != device or pending.stat().st_uid != os.geteuid():
        raise ValueError(f'unowned admission directory: {pending}')
    for item in pending.iterdir():
        info = item.lstat()
        if info.st_dev != device or info.st_uid != os.geteuid():
            raise ValueError(f'unowned admission entry: {item}')
        if item.name in ('files', 'stage'):
            if stat.S_ISDIR(info.st_mode) and not any(item.iterdir()):
                continue
        if item.name in ('.owner.json', '.lease') and _regular(info) and info.st_size <= 256:
            continue
        raise ValueError(f'unexpected admission residue: {item}')
    shutil.rmtree(pending)


def _initialize_campaign(base, directory, reservation):
    # An unpublished control directory has fixed, tiny size. The aggregate
    # lock serializes ownership initialization and reconciliation after a kill.
    pending = base.parent / '.admission'
    pending.mkdir(mode=0o700)
    lock = None
    try:
        _directory(pending / 'files', create=True)
        _directory(pending / 'stage', create=True)
        _write_metadata(pending / '.owner.json', _owner_record(directory.name))
        lock = _lock_file(pending / '.lease', create=True)
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        _write_reservation(lock, reservation)
        _sync_directory(pending)
        _rename_exclusive(pending, directory)
        _sync_directory(base)
        return lock
    except BaseException:
        if lock is not None:
            os.close(lock)
        if pending.exists():
            shutil.rmtree(pending)
        raise


def _write_reservation(lock, reservation):
    metadata = f'{reservation}\n'.encode('ascii')
    os.pwrite(lock, metadata, 0)
    os.ftruncate(lock, len(metadata))
    os.fsync(lock)


def _file_cost(size, unit):
    return ((size + unit - 1) // unit + 1) * unit


def _tree_cost(path, unit, device):
    total = unit
    for item in path.iterdir():
        item_stat = item.lstat()
        if item_stat.st_dev != device:
            raise ValueError(f'mount boundary inside managed workspace: {item}')
        if stat.S_ISDIR(item_stat.st_mode):
            total += _tree_cost(item, unit, device)
        elif _regular(item_stat):
            total += max(_file_cost(item_stat.st_size, unit), item_stat.st_blocks * 512)
        else:
            raise ValueError(f'unsafe entry in managed workspace: {item}')
    return total


def _clear_staging(path, unit, device):
    # The lease protects this tool-owned namespace, and the scan rejects mount
    # boundaries and unexpected objects before any recursive removal.
    _tree_cost(path, unit, device)
    for item in path.iterdir():
        if item.is_dir():
            shutil.rmtree(item)
        else:
            item.unlink()


def _free(path, floor, campaign_id, operation, growth):
    free = max(0, available_bytes(path) - floor)
    if growth > free:
        raise ResourceExhausted(campaign_id, operation, 'free_bytes', growth, free)


def _reservation(directory):
    with (directory / '.lease').open('rb') as metadata:
        raw = metadata.read(32)
    if not re.fullmatch(rb'[1-9][0-9]{0,18}\n', raw):
        raise ValueError(f'invalid active reservation: {directory}')
    return int(raw)


def _other_campaigns(root, current, unit, device):
    occupied = 0
    outstanding = 0
    for directory in (root / 'campaigns').iterdir():
        if directory.name == current:
            continue
        _identifier(directory.name)
        _directory(directory)
        if campaign_is_active(root, directory.name):
            reserved = _reservation(directory)
            occupied += reserved
            # Do not race a writer's inode walk. Charge the full commitment
            # against current free space as a conservative upper bound.
            outstanding += reserved
        else:
            occupied += _tree_cost(directory, unit, device)
    return occupied, outstanding


@contextmanager
def _filesystem_errors(campaign_id, operation):
    try:
        yield
    except OSError as problem:
        if problem.errno not in (errno.ENOSPC, errno.EDQUOT):
            raise
        raise ResourceExhausted(campaign_id, operation, 'filesystem_capacity', 0, 0) from problem


@contextmanager
def open_campaign(root, campaign_id, *, limits=Limits(), reservation_bytes=None):
    """Hold an exclusive lease and reserve a bounded single-volume workspace."""
    root = Path(root).absolute()
    campaign_id = _identifier(campaign_id)
    reservation = limits.campaign_bytes if reservation_bytes is None else reservation_bytes
    if type(reservation) is not int or not limits.control_bytes < reservation <= limits.campaign_bytes:
        raise ValueError('reservation must fit between control reserve and campaign limit')

    lock = None
    campaign = None
    try:
        with _filesystem_errors(campaign_id, 'admit'):
            ancestor = _nearest_directory(root)
            unit = max(BLOCK, os.statvfs(ancestor).f_frsize)
            if limits.control_bytes < 8 * unit:
                raise ValueError('control reserve is too small for the filesystem block size')
            if not root.exists():
                # Initialize only the immediate storage root under an existing
                # parent, and preflight the root/control metadata too.
                _free(ancestor, limits.min_free_bytes, campaign_id, 'admit',
                      reservation + 8 * unit)
                root.mkdir(mode=0o700, exist_ok=True)

            # Check control-space headroom before opening a new aggregate lock
            # or creating its parent namespace on a reused, empty storage root.
            _free(root, limits.min_free_bytes, campaign_id, 'admit', 8 * unit)
            _check_initial_root(_directory(root))
            with lock_aggregate(root):
                _shared_limits(root, limits)
                base = _directory(root / 'campaigns', create=True)
                device = root.stat().st_dev
                if base.stat().st_dev != device:
                    raise ValueError('storage root and campaign directory must share a filesystem')
                _recover_admission(root, device)
                directory = base / campaign_id
                if directory.exists() or directory.is_symlink():
                    campaign_owner(root, campaign_id)
                    lock = _lock_file(directory / '.lease')
                    try:
                        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    except BlockingIOError as problem:
                        raise CampaignInUse(campaign_id) from problem
                    staging = _directory(directory / 'stage')
                    _clear_staging(staging, unit, device)
                    usage = _tree_cost(directory, unit, device)
                else:
                    usage = 0

                occupied, outstanding = _other_campaigns(root, campaign_id, unit, device)
                available = max(0, limits.aggregate_bytes - occupied - 8 * unit)
                if reservation > available:
                    raise ResourceExhausted(campaign_id, 'admit', 'aggregate_bytes', reservation, available)
                if usage > reservation - limits.control_bytes:
                    raise ResourceExhausted(campaign_id, 'resume', 'campaign_bytes', usage,
                                            reservation - limits.control_bytes)
                _free(base, limits.min_free_bytes, campaign_id, 'admit',
                      reservation - usage + outstanding)

                if lock is None:
                    lock = _initialize_campaign(base, directory, reservation)
                else:
                    _write_reservation(lock, reservation)
                staging = _directory(directory / 'stage')
                usage = _tree_cost(directory, unit, device)
                campaign = Campaign(campaign_id, _directory(directory / 'files'), staging,
                                    reservation, limits, usage, unit, device)
        yield campaign
    finally:
        if campaign is not None:
            with campaign._mutex:
                campaign.closed = True
        if lock is not None:
            os.close(lock)


class Tree:
    def __init__(self, campaign, path):
        self._campaign = campaign
        self.path = path

    def write(self, relative, chunks, *, expected_bytes):
        return self._campaign._write(self.path, relative, chunks, expected_bytes, replace=False)


class Campaign:
    def __init__(self, campaign_id, path, staging, reservation, limits, usage, unit, device):
        self.campaign_id = campaign_id
        self.path = path
        self.staging = staging
        self.reservation_bytes = reservation
        self.limits = limits
        self.used_bytes = usage
        self.unit = unit
        self.device = device
        self.closed = False
        self._mutex = threading.RLock()

    def require_bounded_subprocess(self):
        raise ResourceExhausted(self.campaign_id, 'subprocess', 'unbounded_subprocess', 0, 0)

    def _check(self, charge, operation):
        if self.closed:
            raise RuntimeError('campaign lease is closed')
        capacity = max(0, self.reservation_bytes - self.limits.control_bytes - self.used_bytes)
        if charge > capacity:
            raise ResourceExhausted(self.campaign_id, operation, 'campaign_bytes', charge, capacity)
        _free(self.path, self.limits.min_free_bytes, self.campaign_id, operation, charge)

    def _destination(self, base, relative):
        relative = Path(relative)
        if relative.is_absolute() or not relative.parts or '..' in relative.parts:
            raise ValueError(f'unsafe campaign member: {relative}')
        target = base / relative
        missing = []
        parent = base
        for part in relative.parts[:-1]:
            parent = parent / part
            try:
                parent_stat = parent.lstat()
            except FileNotFoundError:
                missing.append(parent)
                continue
            if not stat.S_ISDIR(parent_stat.st_mode) or parent_stat.st_dev != self.device:
                raise ValueError(f'unsafe campaign destination: {parent}')
        return target, missing

    def _create_parents(self, parents):
        for parent in parents:
            parent.mkdir()
            self.used_bytes += self.unit

    def _write(self, base, relative, chunks, expected_bytes, *, replace):
        if type(expected_bytes) is not int or expected_bytes < 0:
            raise ValueError('write needs exact nonnegative expected_bytes')
        with self._mutex, _filesystem_errors(self.campaign_id, 'write'):
            target, parents = self._destination(base, relative)
            previous = 0
            if target.exists() or target.is_symlink():
                if not replace:
                    raise FileExistsError(target)
                info = target.lstat()
                if not _regular(info) or info.st_dev != self.device:
                    raise ValueError(f'unsafe replacement: {target}')
                previous = max(_file_cost(info.st_size, self.unit), info.st_blocks * 512)
            charge = _file_cost(expected_bytes, self.unit)
            self._check(charge + self.unit * len(parents), 'write')
            self._create_parents(parents)
            fd, tmpname = tempfile.mkstemp(dir=self.staging)
            temp = Path(tmpname)
            self.used_bytes += charge
            committed = False
            try:
                remaining = expected_bytes
                with os.fdopen(fd, 'wb', buffering=0) as handle:
                    for chunk in chunks:
                        if not isinstance(chunk, bytes):
                            raise TypeError('bounded writes require bytes')
                        if len(chunk) > remaining:
                            raise ResourceExhausted(self.campaign_id, 'write', 'declared_output_bytes',
                                                    len(chunk), remaining)
                        _free(self.path, self.limits.min_free_bytes, self.campaign_id,
                              'write', _file_cost(len(chunk), self.unit))
                        written = handle.write(chunk)
                        if written != len(chunk):
                            raise OSError(errno.ENOSPC, 'short write')
                        remaining -= written
                    if remaining:
                        raise ValueError(f'output shorter than declared: {target}')
                    os.fsync(handle.fileno())
                actual = temp.stat().st_blocks * 512
                if actual > charge:
                    raise ResourceExhausted(self.campaign_id, 'write', 'filesystem_allocation',
                                            actual, charge)
                if replace:
                    temp.replace(target)
                else:
                    _rename_exclusive(temp, target)
                committed = True
                self.used_bytes -= previous
                _sync_directory(target.parent)
                return target
            finally:
                if not committed:
                    temp.unlink(missing_ok=True)
                    self.used_bytes -= charge

    def write(self, relative, chunks, *, expected_bytes, replace=False):
        """Write exactly the declared number of bytes and promote atomically."""
        return self._write(self.path, relative, chunks, expected_bytes, replace=replace)

    @contextmanager
    def transient(self, relative, chunks, *, expected_bytes):
        with self._mutex:
            path = self._write(self.staging, relative, chunks, expected_bytes, replace=False)
            try:
                yield path
            finally:
                path.unlink()
                self.used_bytes -= _file_cost(expected_bytes, self.unit)

    @contextmanager
    def staged_tree(self, relative):
        """Publish a fully constructed tree with one same-filesystem rename."""
        with self._mutex, _filesystem_errors(self.campaign_id, 'stage_tree'):
            target, parents = self._destination(self.path, relative)
            if target.exists() or target.is_symlink():
                raise FileExistsError(target)
            self._check(self.unit * (1 + len(parents)), 'stage_tree')
            self._create_parents(parents)
            stage = Path(tempfile.mkdtemp(dir=self.staging))
            self.used_bytes += self.unit
            try:
                yield Tree(self, stage)
                _sync_directory(stage)
                _rename_exclusive(stage, target)
                _sync_directory(target.parent)
            finally:
                if stage.exists():
                    stage_cost = _tree_cost(stage, self.unit, self.device)
                    shutil.rmtree(stage)
                    self.used_bytes -= stage_cost
