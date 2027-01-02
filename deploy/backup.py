"""Private archives for a single installation. manage.sh holds the install lock."""

import hashlib
import os
import re
import shutil
import sqlite3
import stat
import sys
import tarfile
import tempfile
import time
from contextlib import closing
from pathlib import Path


mode, *args = sys.argv[1:]
state, backups, release = map(Path, args)
daily_pattern = r'daily-\d{8}T\d{6}Z\.[a-f0-9]{64}\.tar\.gz'
services = ['core']
if mode != 'daily' and (release / 'gateway').is_file():
    services.append('gateway')  # TEMPORARY, see manage.sh.
dirs = [state / ('projects-' + service) for service in services]


def space(needed=0):
    if shutil.disk_usage(backups).free < needed + (1 << 30):
        sys.exit('Backup skipped: not enough space to leave 1 GiB free')


def snapshot(source, dest):
    # Hold a single read snapshot in WAL mode. Concurrent writes won't keep
    # restarting the copy, and the read transaction ends before compression.
    with closing(sqlite3.connect(source.as_uri() + '?mode=ro', uri=True)) as db:
        db.execute('BEGIN')
        pages = db.execute('PRAGMA page_count').fetchone()[0]
        size = db.execute('PRAGMA page_size').fetchone()[0]
        space(pages * size)
        with closing(sqlite3.connect(dest)) as out:
            db.backup(out, pages=1024, progress=lambda *_: space(1024 * size))
            if out.execute('PRAGMA quick_check').fetchone() != ('ok',):
                sys.exit('Backup failed: invalid SQLite snapshot')
    owner = source.parent.stat()
    os.chown(dest, owner.st_uid, owner.st_gid)
    dest.chmod(0o600)


def files(root, skip):
    # Do not follow links into other parts of the server. Exclude only the
    # top-level SQLite files: providers may have databases of their own.
    for directory, children, names in os.walk(root, onerror=failed):
        for name in sorted(children + names):
            path = Path(directory) / name
            if path not in skip and not path.is_socket():
                yield path
        children.sort()


def failed(error):
    raise error


def entries(daily, temp):
    skip = set()
    for service, directory in zip(services, dirs):
        if directory.is_symlink() or not directory.is_dir():
            sys.exit('Backup failed: missing state directory')
        if daily:
            db = directory / (service + '.db')
            copy = temp / db.name
            snapshot(db, copy)
            yield copy, db
            skip.update(directory / (db.name + suffix) for suffix in ('', '-wal', '-shm', '-journal'))
        yield directory, directory
        for path in files(directory, skip):
            yield path, path


def fingerprint(items):
    # Hash the database images, not the volatile WAL and shared-memory files.
    # Include file additions, changes and removals outside SQLite as well.
    result = hashlib.sha256()
    for source, path in items:
        result.update(os.fsencode(path) + b'\0')
        if source != path:
            with source.open('rb') as f:
                result.update(hashlib.file_digest(f, 'sha256').digest())
        else:
            info = path.lstat()
            if not stat.S_ISDIR(info.st_mode):
                result.update(str(info.st_ctime_ns).encode())
    return result.hexdigest()


class Output:
    # Keep checking during the write: other users can consume disk too.
    def __init__(self, file):
        self.file = file
        self.next = 0

    def write(self, data):
        if self.file.tell() >= self.next:
            space(4 << 20)
            self.next = self.file.tell() + (4 << 20)
        return self.file.write(data)

    def flush(self):
        self.file.flush()


def copy(folder):
    # For a release that tries its changes of the database before an upgrade.
    db = dirs[0] / 'core.db'
    snapshot(db, folder / db.name)


def archive(temp):
    daily = mode == 'daily'
    stamp = time.strftime('%Y%m%dT%H%M%SZ', time.gmtime())
    space()
    items = list(entries(daily, temp))
    if daily:
        digest = fingerprint(items)
        days = newest(backups, daily_pattern)
        if days and days[0].name.endswith('.' + digest + '.tar.gz'):
            print('Backup skipped: state unchanged')
            return
        name = f'daily-{stamp}.{digest}.tar.gz'
    else:
        name = f'{stamp}.{temp.name[-8:]}.tar.gz'
    extra = release / 'commit' if daily else release
    items.append((extra, extra))
    if not daily:
        items.extend((p, p) for p in files(release, ()))
    space(sum(p.lstat().st_size + 1024 for p, _ in items))
    partial = temp / 'archive'
    with partial.open('xb') as f:
        with tarfile.open(fileobj=Output(f), mode='w:gz', compresslevel=1) as tar:
            for source, path in items:
                tar.add(source, arcname=str(path).lstrip('/'), recursive=False)
        f.flush()
        os.fsync(f.fileno())
    partial.rename(backups / name)
    print('Backup:', backups / name)


def newest(folder, pattern):
    return sorted((p for p in folder.iterdir() if re.fullmatch(pattern, p.name)
                   and not p.is_symlink()), key=lambda p: p.stat().st_ctime_ns, reverse=True)


os.umask(0o077)
backups.mkdir(parents=True, exist_ok=True)
backups.chmod(0o700)
if mode == 'prune':
    releases = newest(release.parent, r'[a-f0-9]{40}(\.[a-f0-9]{12}(\.wildcard)?)?')
    # Prefer the last working releases over failed candidates.
    releases.sort(key=lambda p: (p / '.accepted').is_file(), reverse=True)
    for old in [p for p in releases if p != release and (p / 'commit').is_file()][4:]:
        shutil.rmtree(old)
elif mode == 'copy':
    copy(release)
else:
    # Temporary directories are private and never used by a restore. Clean up
    # interrupted copies under the same lock before allocating a new one.
    for old in newest(backups, r'\.partial-[a-z0-9_]{8}'):
        shutil.rmtree(old)
    with tempfile.TemporaryDirectory(dir=backups, prefix='.partial-') as folder:
        archive(Path(folder))
    history = newest(backups, r'\d{8}T\d{6}Z\.[a-zA-Z0-9_]{8}\.tar\.gz')
    for old in newest(backups, daily_pattern)[7:] + history[5:]:
        old.unlink()
