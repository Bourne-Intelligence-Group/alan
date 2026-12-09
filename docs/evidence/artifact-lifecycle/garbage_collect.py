"""Review and apply exact file removals within managed campaign scratch."""
import argparse
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import stat

import storage


MAX_MANIFEST_BYTES = 8 * 1024 * 1024
REMOVABLE = frozenset(('transient', 'reproducible', 'redundant'))
DIRECTORY_FLAGS = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW


def relative_path(value):
    path = PurePosixPath(value)
    if path.is_absolute() or not path.parts or '..' in path.parts or str(path) != value:
        raise ValueError(f'invalid relative path: {value!r}')
    return path


def marker(path):
    return '.retention/pins/' + hashlib.sha256(str(path).encode()).hexdigest()


def pin(campaign, path):
    """Protect an evidence path with a durable marker written under its lease."""
    path = relative_path(path)
    base = os.open(campaign.path, DIRECTORY_FLAGS)
    try:
        with parent(base, path, os.fstat(base).st_dev) as (fd, name):
            exact_name(fd, name)
    finally:
        os.close(base)
    raw = (str(path) + '\n').encode()
    campaign.write(marker(path), [raw], expected_bytes=len(raw), replace=True)


def exact_name(fd, name):
    if name not in os.listdir(fd):
        os.stat(name, dir_fd=fd, follow_symlinks=False)
        raise OSError('filesystem alias does not match the stored file name')


@contextmanager
def parent(base, path, device):
    fd = os.dup(base)
    try:
        for part in path.parts[:-1]:
            exact_name(fd, part)
            next_fd = os.open(part, DIRECTORY_FLAGS, dir_fd=fd)
            os.close(fd)
            fd = next_fd
            if os.fstat(fd).st_dev != device:
                raise OSError('path crosses a filesystem boundary')
        yield fd, path.name
    finally:
        os.close(fd)


def pinned(base, relative, device):
    for path in (relative, *relative.parents):
        if not path.parts:
            continue
        try:
            with parent(base, PurePosixPath(marker(path)), device) as (fd, name):
                os.stat(name, dir_fd=fd, follow_symlinks=False)
        except FileNotFoundError:
            continue
        return True
    return False


def fingerprint(info):
    return (info.st_dev, info.st_ino, info.st_mode, info.st_size, info.st_nlink,
            info.st_mtime_ns, info.st_ctime_ns)


def check_file(fd, name, size, expected, device, *, protect_sqlite=False):
    exact_name(fd, name)
    h = hashlib.sha256()
    f = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=fd)
    with os.fdopen(f, 'rb') as stream:
        info = os.fstat(stream.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_dev != device or info.st_nlink != 1:
            raise OSError('expected an independent regular file on the managed filesystem')
        if protect_sqlite:
            for suffix in ('-wal', '-shm'):
                try:
                    os.stat(name + suffix, dir_fd=fd, follow_symlinks=False)
                except FileNotFoundError:
                    continue
                return 'protected'
            if stream.read(16) == b'SQLite format 3\0':
                return 'protected'
            stream.seek(0)
        if info.st_size != size:
            return None
        for block in iter(lambda: stream.read(1024 * 1024), b''):
            h.update(block)
        identity = fingerprint(info)
        if h.hexdigest() != expected or identity != fingerprint(os.fstat(stream.fileno())):
            return None
    return identity


def disposition(base, device, path, entry, apply):
    if pinned(base, path, device):
        return 'protected'
    if entry['classification'] == 'redundant':
        canonical = relative_path(entry['canonical'])
        if canonical.parts[0] != 'sealed':
            return 'canonical_unavailable'
        try:
            with parent(base, canonical, device) as (fd, name):
                if not check_file(fd, name, entry['bytes'], entry['sha256'], device):
                    return 'canonical_unavailable'
        except OSError:
            return 'canonical_unavailable'
    with parent(base, path, device) as (fd, name):
        expected = check_file(fd, name, entry['bytes'], entry['sha256'], device, protect_sqlite=True)
        if expected == 'protected':
            return expected
        if expected is None:
            return 'changed'
        if not apply:
            return 'eligible'
        if fingerprint(os.stat(name, dir_fd=fd, follow_symlinks=False)) != expected:
            return 'changed'
        os.unlink(name, dir_fd=fd)
        os.fsync(fd)
        return 'removed'


def load_manifest(path):
    with path.open('rb') as stream:
        data = stream.read(MAX_MANIFEST_BYTES + 1)
    if len(data) > MAX_MANIFEST_BYTES:
        raise ValueError('GC manifest is too large')
    record = json.loads(data)
    if record['version'] != 1:
        raise ValueError('unsupported GC manifest version')
    seen = set()
    for entry in record['entries']:
        campaign = entry['campaign']
        path = relative_path(entry['path'])
        identity = (campaign, path)
        if (not storage.CAMPAIGN_NAME.fullmatch(campaign)
                or identity in seen
                or not re.fullmatch(r'[0-9a-f]{64}', entry['sha256'])
                or type(entry['bytes']) is not int or entry['bytes'] < 0):
            raise ValueError('invalid or repeated GC entry')
        if entry['classification'] == 'redundant':
            relative_path(entry['canonical'])
        seen.add(identity)
    return record['entries'], hashlib.sha256(data).hexdigest()


def missing_or_unsafe(error):
    if isinstance(error, FileNotFoundError):
        return 'missing'
    return 'unsafe'


def collect(root, manifest, *, apply=False, expected_manifest_sha256=None):
    """Only managed scratch can be considered, and applying requires the same review digest."""
    entries, digest = load_manifest(manifest)
    if apply and expected_manifest_sha256 is None:
        raise ValueError('apply requires a reviewed manifest digest')
    if expected_manifest_sha256 is not None and digest != expected_manifest_sha256:
        raise ValueError('GC manifest digest changed')
    results = []
    root = root.resolve(strict=True)
    lock = (root / '.aggregate.lock').lstat()
    if not stat.S_ISREG(lock.st_mode) or lock.st_nlink != 1:
        raise ValueError('expected an initialized managed root')
    root_fd = os.open(root, DIRECTORY_FLAGS)
    try:
        device = os.fstat(root_fd).st_dev
        with storage.lock_aggregate(root):
            for entry in entries:
                campaign = entry['campaign']
                path = relative_path(entry['path'])
                if (len(path.parts) < 2 or path.parts[0] != 'scratch'
                        or entry['classification'] not in REMOVABLE
                        or path.name.casefold().endswith(('.sqlite', '.sqlite3', '-wal', '-shm', '.db'))):
                    status = 'protected'
                else:
                    folder = PurePosixPath('campaigns', campaign, 'files', 'placeholder')
                    try:
                        with parent(root_fd, folder, device) as (fd, _):
                            storage.campaign_owner(root, campaign)
                            if storage.campaign_is_active(root, campaign):
                                status = 'active'
                            else:
                                status = disposition(fd, device, path, entry, apply)
                    except OSError as error:
                        status = missing_or_unsafe(error)
                    except ValueError:
                        status = 'unsafe'
                results.append({'campaign': campaign, 'path': str(path), 'status': status})
    finally:
        os.close(root_fd)
    return results


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('root', type=Path)
    parser.add_argument('manifest', type=Path)
    parser.add_argument('--apply-sha256', help='apply exactly the reviewed dry-run manifest digest')
    args = parser.parse_args()
    digest = load_manifest(args.manifest)[1]
    results = collect(args.root, args.manifest, apply=args.apply_sha256 is not None,
                      expected_manifest_sha256=args.apply_sha256 or digest)
    print(json.dumps({'manifest_sha256': digest, 'applied': args.apply_sha256 is not None,
                      'results': results}, sort_keys=True))


if __name__ == '__main__':
    main()
