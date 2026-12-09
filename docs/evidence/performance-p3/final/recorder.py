"""Exclusive, whitelist-only final gates; persist child status before metadata."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import time

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'qualification'))
from common import inventory, sha


def write(path, value, *, storage=None):
    data = (json.dumps(value, indent=2, sort_keys=True) + '\n').encode('utf-8')
    if storage is not None:
        storage.write(path.relative_to(storage.path.resolve()), (data,), expected_bytes=len(data))
        return
    with Path(path).open('xb') as out:
        out.write(data)
        out.flush()
        os.fsync(out.fileno())


INVENTORY_FORMAT = 'alan/gate-inventory/v1'
INVENTORY_DIR = 'gate-inventories'


def inventory_bytes(snapshot):
    return (json.dumps(snapshot, sort_keys=True, separators=(',', ':')) + '\n').encode('utf-8')


def load_inventory(path, digest):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, 'rb') as source:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            raise ValueError('gate inventory object must be a regular file: ' + str(path))
        data = source.read()
    if hashlib.sha256(data).hexdigest() != digest:
        raise ValueError('gate inventory digest mismatch: ' + str(path))
    snapshot = json.loads(data)
    if (not isinstance(snapshot, dict) or set(snapshot) != {'sources', 'tools'}
            or not all(isinstance(value, dict) for value in snapshot.values())):
        raise ValueError('invalid gate inventory object: ' + str(path))
    return snapshot


def write_inventory(root, snapshot, *, storage=None):
    data = inventory_bytes(snapshot)
    digest = hashlib.sha256(data).hexdigest()
    objects = root / INVENTORY_DIR
    if storage is None:
        objects.mkdir(exist_ok=True)
    if objects.is_symlink():
        raise ValueError('gate inventory store must not be a symlink')
    path = objects / (digest + '.json')
    try:
        load_inventory(path, digest)
        return digest
    except FileNotFoundError:
        pass
    if storage is not None:
        try:
            storage.write(path.relative_to(storage.path.resolve()), (data,), expected_bytes=len(data))
        except FileExistsError:
            load_inventory(path, digest)
        return digest

    # Publish only after the whole object is durable. A concurrent publisher
    # can win the exclusive link, but its bytes still must verify.
    with tempfile.NamedTemporaryFile(mode='wb', prefix='.pending-', dir=objects) as pending:
        pending.write(data)
        pending.flush()
        os.fsync(pending.fileno())
        try:
            os.link(pending.name, path)
        except FileExistsError:
            load_inventory(path, digest)
        dir_fd = os.open(objects, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(dir_fd)
        finally:
            os.close(dir_fd)
    return digest


def read_observation(path):
    """Load a legacy inline record or resolve a hash-bound inventory reference."""
    path = Path(path)
    record = json.loads(path.read_text())
    if not isinstance(record, dict):
        raise ValueError('invalid gate observation: ' + str(path))
    if 'inventory_format' not in record:
        return record
    digest = record.get('inventory_sha256')
    if (record['inventory_format'] != INVENTORY_FORMAT or not isinstance(digest, str)
            or len(digest) != 64 or any(c not in '0123456789abcdef' for c in digest)
            or 'sources' in record or 'tools' in record or path.parent.parent.name != 'gates'):
        raise ValueError('invalid gate inventory reference: ' + str(path))
    objects = path.parents[2] / INVENTORY_DIR
    if objects.is_symlink():
        raise ValueError('gate inventory store must not be a symlink')
    snapshot = load_inventory(objects / (digest + '.json'), digest)
    return dict(snapshot, **{k: v for k, v in record.items()
                             if k not in ('inventory_format', 'inventory_sha256')})


def write_observation(root, path, snapshot, *, storage=None, **metadata):
    digest = write_inventory(root, snapshot, storage=storage)
    write(path, dict(metadata, inventory_format=INVENTORY_FORMAT, inventory_sha256=digest), storage=storage)


def environment(root):
    return dict(PATH='/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin',
                HOME='/Users/jacob', TMPDIR='/private/tmp', GOPATH='/Users/jacob/go',
                GOCACHE='/private/tmp/alan-p3-j216kxoz/go-cache',
                STATICCHECK_CACHE=str(root.parent / (root.name + '-staticcheck-cache')),
                GOMAXPROCS='4', GOGC='100', GOMEMLIMIT='off', CGO_ENABLED='1',
                GOWORK='off', GOTOOLCHAIN='local', GOPROXY='off', GOSUMDB='off',
                GODEBUG='', GORACE='', GOFLAGS='', GOTRACEBACK='single',
                PYTHONDONTWRITEBYTECODE='1', LANG='C.UTF-8', LC_ALL='C.UTF-8')


def events(path):
    result = {'test_pass': 0, 'test_fail': [], 'test_skip': [],
              'package_pass': [], 'package_fail': [], 'no_test_packages': []}
    for line in path.read_text(errors='replace').splitlines():
        try:
            item = json.loads(line)
        except ValueError:
            if line.strip().startswith('--- PASS:'):
                result['test_pass'] += 1
            if line.strip().startswith('--- SKIP:'):
                result['test_skip'].append(line.strip())
            continue
        if not isinstance(item, dict):
            continue
        action, test = item.get('Action'), item.get('Test')
        identity = {'package': item.get('Package'), 'test': test}
        if test and action == 'pass':
            result['test_pass'] += 1
        if test and action in ('fail', 'skip'):
            result['test_' + action].append(identity)
        if not test and action in ('pass', 'fail'):
            result['package_' + action].append(item.get('Package'))
        if '[no test files]' in item.get('Output', ''):
            result['no_test_packages'].append(item.get('Package'))
    return result


class Recorder:
    def __init__(self, root, sources=None, tools=None, env=None, *, storage=None):
        self.root = Path(root).resolve()
        if storage is not None and self.root != storage.path.resolve():
            raise ValueError('gate recorder root differs from the managed campaign path')
        self.storage = storage
        self.sources = sources or {}
        self.tools = tools or []
        self.env = env or environment(self.root)
        self.gates = self.root / 'gates'
        if storage is None:
            self.gates.mkdir(exist_ok=True)

    def snapshot(self):
        return self.observe()

    def observe(self):
        return {'sources': {name: inventory(path) for name, path in self.sources.items()},
                'tools': {str(path): sha(path) for path in self.tools}}

    def run(self, name, argv, cwd=None, extra=None, expected=0, timeout=2400):
        # Frozen campaigns retain their original execution route. Managed
        # campaigns require a hard bound on native child writes before launch.
        if self.storage is not None:
            self.storage.require_bounded_subprocess()
        gate = self.gates / name
        gate.mkdir()  # Failed/partial gates are never overwritten.
        argv = list(map(str, argv))
        env = dict(self.env, **(extra or {}))
        executable = shutil.which(argv[0], path=env['PATH'])
        before = self.snapshot()
        write_observation(self.root, gate / 'before.json', before, storage=self.storage)
        record = {'argv': argv, 'cwd': str(cwd or self.root), 'environment': env,
                  'expected_exit': expected, 'timeout_seconds': timeout,
                  'executable': executable, 'executable_sha256': sha(executable),
                  'controller_sha256': sha(__file__), 'started_unix': time.time(),
                  'host_load': os.getloadavg()}
        write(gate / 'command.json', record, storage=self.storage)
        print('START ' + name, flush=True)
        outcome = {'exit': None, 'timeout': False, 'spawn_error': None}
        with (gate / 'stdout.log').open('xb') as out, (gate / 'stderr.log').open('xb') as err:
            try:
                child = subprocess.Popen(argv, cwd=record['cwd'], env=env, stdout=out,
                                         stderr=err, start_new_session=True)
                try:
                    outcome['exit'] = child.wait(timeout=timeout)
                except subprocess.TimeoutExpired:
                    outcome['timeout'] = True
                    os.killpg(child.pid, signal.SIGKILL)
                    outcome['exit'] = child.wait()
            except OSError as error:
                outcome['spawn_error'] = repr(error)
        outcome['ended_unix'] = time.time()
        outcome['seconds'] = outcome['ended_unix'] - record['started_unix']
        # Keep actual status even if the child deletes its executable or source.
        write(gate / 'outcome.json', outcome, storage=self.storage)
        try:
            # Observe independently, even for frozen recorders. A mismatch is
            # stored as a distinct object before the gate is rejected.
            after = self.observe()
            executable_after = sha(executable)
            write_observation(self.root, gate / 'after.json', after, storage=self.storage,
                              executable_sha256=executable_after,
                              stdout_sha256=sha(gate / 'stdout.log'),
                              stderr_sha256=sha(gate / 'stderr.log'),
                              events=events(gate / 'stdout.log'), host_load=os.getloadavg())
            if after != before:
                raise ValueError('source/tool bytes changed')
            if executable_after != record['executable_sha256']:
                raise ValueError('executable bytes changed')
        except Exception as error:
            write(gate / 'postmetadata-error.json', {'error': repr(error)}, storage=self.storage)
            raise
        print('EXIT ' + name + ' ' + str(outcome['exit']), flush=True)
        if outcome['exit'] != expected or outcome['timeout'] or outcome['spawn_error']:
            raise RuntimeError('gate failed; retained: ' + name)
        return gate / 'stdout.log'
