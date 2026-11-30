#!/usr/bin/env python3
"""Consistent SQLite backup, integrity checks, restoration to a NEW path, and an offline drill.

Backups contain account credentials. All artifacts are mode 0600; store them on protected,
separately backed-up storage. This tool never sends callbacks or contacts a payment provider.
"""
import argparse
import datetime
import fcntl
import hashlib
import json
import os
import secrets
import shutil
from pathlib import Path
import sqlite3
import tempfile
from contextlib import closing, contextmanager

BASE_TABLES = ('orders', 'transactions', 'callbacks', 'scan_cursors', 'settings', 'credentials', 'slots', 'notify_logs')
NEW_TABLES = ('confirmation_tasks', 'ton_scan_checkpoints', 'callback_recoveries')
ATTEMPT_TABLES = ('payment_attempts', 'signing_keys', 'payment_recoveries', 'historical_scans')
SQLITE_JOURNALS = ('-wal', '-shm', '-journal')
RESTORE_FILES = ('', '.json') + SQLITE_JOURNALS


@contextmanager
def connect(path):
    path = Path(path).resolve()
    uri = path.as_uri() + '?mode=ro'
    with closing(sqlite3.connect(uri, uri=True, timeout=20)) as db:
        try:
            db.execute('PRAGMA schema_version').fetchone()
        except sqlite3.OperationalError as error:
            if str(error) != 'unable to open database file':
                raise
        else:
            yield db
            return

    # Some SQLite builds cannot open a checkpointed WAL database read-only after
    # shutdown removed its journals. Hold the gateway lock for the entire fallback.
    lock_fd = os.open(str(path) + '.lock', os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW)
    try:
        fcntl.flock(lock_fd, fcntl.LOCK_SH | fcntl.LOCK_NB)
        with path.open('rb') as file:
            header = file.read(20)
            if os.fstat(file.fileno()).st_nlink != 1 or header[:16] != b'SQLite format 3\x00' or header[18:20] != b'\x02\x02':
                raise ValueError('offline read requires a standalone checkpointed WAL database')
        if any(os.path.lexists(str(path) + suffix) for suffix in SQLITE_JOURNALS):
            raise ValueError('offline read requires a database without SQLite side files')
        with closing(sqlite3.connect(uri + '&immutable=1', uri=True)) as db:
            yield db
    finally:
        os.close(lock_fd)


def validate(path):
    with connect(path) as db:
        db.execute('BEGIN')  # Keep all checks on one committed snapshot of a live database.
        if db.execute('PRAGMA integrity_check').fetchall() != [('ok',)]:
            raise ValueError('SQLite integrity check failed')
        if db.execute('PRAGMA foreign_key_check').fetchall():
            raise ValueError('foreign key check failed')
        version = db.execute('PRAGMA user_version').fetchone()[0]
        if version not in (8, 9, 10, 11, 12, 13, 14, 15, 16, 17):
            raise ValueError('unsupported payment schema')
        tables = BASE_TABLES + (NEW_TABLES if version >= 9 else ())
        tables += ATTEMPT_TABLES if version >= 10 else ()
        tables += ('integration_healths', 'history_coverages') if version >= 12 else ()
        tables += ('gateway_recoveries', 'cancellation_intents') if version >= 14 else ()
        tables += ('cancellation_reviews','cancellation_review_audits') if version >= 16 else ()
        counts = {name: db.execute('SELECT count(*) FROM ' + name).fetchone()[0] for name in tables}
        problems = [
            "SELECT count(*) FROM orders o WHERE o.status='PAID' AND ((SELECT count(*) FROM transactions t WHERE t.order_id=o.id AND t.state='confirmed')<>1 OR (SELECT count(*) FROM callbacks c WHERE c.order_id=o.id)<>1)",
            """SELECT count(*) FROM transactions t WHERE t.order_id IS NOT NULL AND NOT EXISTS (
                SELECT 1 FROM orders o WHERE o.id=t.order_id AND o.status='PAID' AND t.state='confirmed'
                AND t.event_id<>'' AND t.receiver<>'' AND t.units>0 AND t.provider=o.provider
                AND t.receiver=o.receiver AND t.currency=o.currency AND t.units=o.pay_units
                AND t.occurred_at BETWEEN o.selected_at AND o.expires_at)""",
            "SELECT count(*) FROM callbacks c LEFT JOIN orders o ON o.id=c.order_id WHERE o.id IS NULL OR o.status<>'PAID'",
            "SELECT count(*) FROM slots s LEFT JOIN orders o ON o.id=s.order_id WHERE s.order_id IS NOT NULL AND (o.id IS NULL OR o.status<>'READY' OR s.provider<>o.provider OR s.currency<>o.currency OR s.units<>o.pay_units)",
        ]
        if version >= 9:
            problems += [
                "SELECT count(*) FROM confirmation_tasks q LEFT JOIN transactions t ON t.provider=q.provider AND t.event_id=q.event_id WHERE t.event_id IS NULL OR q.state NOT IN ('pending','resolved','manual_review') OR q.deadline IS NULL",
                "SELECT count(*) FROM ton_scan_checkpoints WHERE active=1 AND (receiver='' OR \"from\">\"to\" OR (pages>0 AND (lt='' OR hash='')))",
                "SELECT count(*) FROM callbacks WHERE attempt_base>attempts OR recoveries<0",
            ]
        if version >= 10:
            # Superseded instructions keep their own reservations for the same order.
            problems[3] = "SELECT count(*) FROM slots s LEFT JOIN orders o ON o.id=s.order_id WHERE s.order_id IS NOT NULL AND (o.id IS NULL OR o.status<>'READY' OR NOT EXISTS (SELECT 1 FROM payment_attempts a WHERE a.order_id=o.id AND a.provider=s.provider AND a.currency=s.currency AND a.units=s.units))"
            problems += [
                "SELECT count(*) FROM orders o LEFT JOIN signing_keys k ON k.id=o.signing_key_id WHERE o.signing_key_id<>0 AND k.id IS NULL",
                "SELECT count(*) FROM callbacks c JOIN orders o ON o.id=c.order_id LEFT JOIN signing_keys k ON k.id=c.signing_key_id WHERE c.signing_key_id IS NOT o.signing_key_id OR (c.signing_key_id<>0 AND k.id IS NULL)",
                "SELECT count(*) FROM payment_attempts a LEFT JOIN orders o ON o.id=a.order_id WHERE o.id IS NULL OR (a.selected_at<=a.expires_at AND a.expires_at<=a.settle_until AND a.units>0) IS NOT TRUE",
                "SELECT count(*) FROM transactions t LEFT JOIN payment_attempts a ON a.id=t.attempt_id WHERE t.attempt_id IS NOT NULL AND (a.id IS NULL OR (t.order_id IS NOT NULL AND a.order_id IS NOT t.order_id) OR a.provider IS NOT t.provider OR a.receiver IS NOT t.receiver OR a.currency IS NOT t.currency OR a.units IS NOT t.units OR t.occurred_at IS NULL OR t.occurred_at<a.selected_at OR t.occurred_at>a.expires_at)",
                """SELECT count(*) FROM payment_recoveries r WHERE NULLIF(trim(r.operator),'') IS NULL
                    OR NULLIF(trim(r.reason),'') IS NULL OR NOT EXISTS (
                    SELECT 1 FROM transactions t WHERE t.provider=r.provider AND t.event_id=r.event_id
                    AND t.order_id=r.order_id AND t.attempt_id=r.attempt_id AND t.reason='manual_reconciled')""",
                """SELECT count(*) FROM transactions t WHERE t.reason='manual_reconciled' AND
                    (SELECT count(*) FROM payment_recoveries r WHERE r.order_id=t.order_id
                    AND r.provider=t.provider AND r.event_id=t.event_id AND r.attempt_id=t.attempt_id)<>1""",
                """SELECT count(*) FROM historical_scans h LEFT JOIN payment_attempts a ON a.id=h.attempt_id
                    WHERE a.id IS NULL OR a.order_id IS NOT h.order_id OR (h.cursor BETWEEN h."from" AND h."to") IS NOT TRUE
                    OR (h.state='completed' AND h.cursor<>h."to") OR h.reason='' OR h.operator=''""",
            ]
        if version >= 11:
            callback_states="'queued','sending','in_flight','delivered','exhausted','merchant_review'"+(",'canceled_refunded'" if version>=16 else "")
            problems += [
                "SELECT count(*) FROM orders WHERE selection_changes<0 OR (status='READY' AND (next_expiry_check_at IS NULL OR next_expiry_check_at<'0002-01-01'))",
                "SELECT count(*) FROM callbacks WHERE state NOT IN ("+callback_states+") OR (state='delivered' AND delivered_at IS NULL) OR (state IN ('merchant_review','canceled_refunded') AND delivered_at IS NOT NULL)",
            ]
        if version >= 12:
            problems += [
                "SELECT count(*) FROM historical_scans WHERE chunk_millis<1 OR priority<0 OR priority>2",
                """SELECT count(*) FROM historical_scans WHERE automatic=1 AND state='completed'
                    AND required_after>'0002-01-01' AND (coverage_after BETWEEN required_after AND created_at) IS NOT TRUE""",
                """SELECT count(*) FROM history_coverages c WHERE NOT EXISTS (
                    SELECT 1 FROM historical_scans h WHERE h.id=c.scan_id AND h.automatic=1
                    AND c.provider=h.provider AND c.receiver=h.receiver AND c.observed_at=h.created_at
                    AND h."from"<=c."from" AND c."from"<c."to" AND c."to"<=h.cursor)""",
                "SELECT count(*) FROM integration_healths WHERE name<>'dujiao_cancel_sync' OR pending<0 OR failures<0 OR conflicts<0 OR reported_at<0",
            ]
        if version >= 13:
            problems += ["SELECT count(*) FROM scan_cursors WHERE historical_turn IS NULL OR historical_turn<0 OR historical_turn>7"]
        if version >= 14:
            if db.execute('SELECT count(*) FROM gateway_recoveries WHERE id=1').fetchone()[0] != 1:
                raise ValueError('missing recovery generation')
            problems += [
                "SELECT count(*) FROM gateway_recoveries WHERE id<>1 OR length(generation)<>32 OR generation GLOB '*[^0-9a-f]*' OR acknowledged NOT IN (0,1)",
                "SELECT count(*) FROM integration_healths WHERE missing<0",
                "SELECT count(*) FROM cancellation_intents i WHERE i.trade_no='' OR i.out_trade_no='' OR EXISTS(SELECT 1 FROM orders o WHERE o.trade_no=i.trade_no OR o.out_trade_no=i.out_trade_no)",
            ]
        if version >= 15:
            problems += ["SELECT count(*) FROM integration_healths WHERE discovery_pending NOT IN (0,1) OR discovery_lag_seconds<0"]
        if version >= 16:
            problems += [
                "SELECT count(*) FROM callbacks c WHERE c.state='canceled_refunded' AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=c.order_id AND r.state='refund_recorded')",
                "SELECT count(*) FROM cancellation_reviews r LEFT JOIN orders o ON o.id=r.order_id LEFT JOIN transactions t ON t.provider=r.provider AND t.event_id=r.event_id LEFT JOIN payment_attempts a ON a.id=t.attempt_id WHERE o.id IS NULL OR o.status NOT IN ('CANCELED','PAID') OR t.event_id IS NULL OR t.state<>'confirmed' OR t.units IS NULL OR t.units<=0 OR (t.order_id IS NOT NULL AND t.order_id<>r.order_id) OR (t.order_id IS NULL AND (a.id IS NULL OR a.order_id<>r.order_id)) OR r.state NOT IN ('open','refund_recorded')",
                "SELECT count(*) FROM cancellation_reviews r WHERE r.state='refund_recorded' AND (r.refund_reference='' OR r.operator='' OR r.reason='' OR r.resolved_at IS NULL OR length(r.review_generation)<>32 OR NOT EXISTS(SELECT 1 FROM cancellation_review_audits a WHERE a.review_id=r.id AND a.generation=r.review_generation AND a.refund_reference=r.refund_reference))",
                "SELECT count(*) FROM cancellation_review_audits a LEFT JOIN cancellation_reviews r ON r.id=a.review_id WHERE r.id IS NULL OR a.operator='' OR a.reason='' OR a.refund_reference='' OR length(a.generation)<>32",
            ]
        if version >= 17:
            problems += [
                "SELECT count(*) FROM callbacks c WHERE c.state='canceled_refunded' AND EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=c.order_id AND r.state<>'refund_recorded')",
                "SELECT count(*) FROM callbacks c WHERE c.state='canceled_refunded' AND EXISTS(SELECT 1 FROM transactions t JOIN payment_attempts p ON p.id=t.attempt_id WHERE p.order_id=c.order_id AND t.order_id IS NULL AND t.state IN ('confirmed','ambiguous') AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=c.order_id AND r.provider=t.provider AND r.event_id=t.event_id))",
            ]
        if any(db.execute(sql).fetchone()[0] for sql in problems):
            raise ValueError('payment evidence, reservation, or recovery invariants failed')
        for (payload,) in db.execute('SELECT payload FROM settings'):
            if not isinstance(payload, str) or not isinstance(json.loads(payload), dict):
                raise ValueError('invalid stored configuration')
        return {'schema': version, 'integrity': 'ok', 'counts': counts}


def fsync_file(path):
    with open(path, 'rb') as f:
        os.fsync(f.fileno())


def fsync_dir(path):
    fd = os.open(path, os.O_RDONLY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def checksum(path):
    digest = hashlib.sha256()
    with path.open('rb') as file:
        for block in iter(lambda: file.read(1024 * 1024), b''):
            digest.update(block)
    return digest.hexdigest()


def manifest_checksum(sidecar):
    if not sidecar.is_file():
        raise ValueError('backup manifest is required')
    manifest = json.loads(sidecar.read_text())
    if not isinstance(manifest, dict) or not isinstance(manifest.get('sha256'), str):
        raise ValueError('invalid backup manifest')
    return manifest['sha256']


def reject_archive_journals(source):
    # Empty WAL files and shared-memory indexes carry no database pages.
    for suffix in ('-wal', '-journal'):
        try:
            if Path(str(source) + suffix).stat().st_size:
                raise ValueError('backup has SQLite side files outside its manifest')
        except FileNotFoundError:
            pass


def copy_archive(source, staged, expected):
    reject_archive_journals(source)
    with open(staged, 'xb', opener=lambda name, flags: os.open(name, flags, 0o600)) as dest:
        with source.open('rb') as backup:
            shutil.copyfileobj(backup, dest)
    reject_archive_journals(source)
    if checksum(staged) != expected:
        raise ValueError('backup checksum mismatch')
    # Older standalone archives may retain WAL mode. Open only the private copy.
    with closing(sqlite3.connect(staged)) as db:
        db.execute('PRAGMA journal_mode=DELETE')


def check(path):
    path = Path(path).resolve()
    sidecar = Path(str(path) + '.json')
    if not os.path.lexists(sidecar):
        return validate(path)
    with tempfile.TemporaryDirectory(prefix='litepay-backup-check-') as directory:
        staged = Path(directory) / 'backup.db'
        copy_archive(path, staged, manifest_checksum(sidecar))
        return validate(staged)


def require_unused_files(path, suffixes):
    if any(os.path.lexists(str(path) + suffix) for suffix in suffixes):
        raise ValueError('destination database or side files already exist')


def snapshot(source, output):
    source, output = Path(source).resolve(), Path(output).absolute()
    if source == output:
        raise ValueError('backup destination must differ from live database')
    output.parent.mkdir(parents=True, mode=0o700, exist_ok=True)
    output = output.parent.resolve() / output.name
    if output in (Path(str(source) + suffix) for suffix in RESTORE_FILES + ('.lock',)):
        raise ValueError('backup destination must differ from source database, side files and manifest')
    sidecar = Path(str(output) + '.json')
    if os.path.lexists(output) or os.path.lexists(sidecar):
        raise FileExistsError('backup database or manifest already exists')
    require_unused_files(output, SQLITE_JOURNALS)
    with tempfile.TemporaryDirectory(prefix='.litepay-backup-', dir=output.parent) as directory:
        staged = Path(directory) / 'backup.db'
        staged_manifest = Path(directory) / 'manifest.json'
        source_manifest = Path(str(source) + '.json')
        if os.path.lexists(source_manifest):
            copy_archive(source, staged, manifest_checksum(source_manifest))
        else:
            staged.touch(mode=0o600, exist_ok=False)
            with connect(source) as src, closing(sqlite3.connect(staged)) as dest:
                src.backup(dest, pages=256, sleep=0.01)
                dest.execute("PRAGMA journal_mode=DELETE")
        result = validate(staged)
        fsync_file(staged)
        result['sha256'] = checksum(staged)
        result['created_at'] = datetime.datetime.now(datetime.timezone.utc).isoformat()
        with open(staged_manifest, 'x', opener=lambda name, flags: os.open(name, flags, 0o600)) as file:
            json.dump(result, file, indent=2)
            file.flush()
            os.fsync(file.fileno())
        # Expose the database only after its complete manifest is in place.
        os.link(staged_manifest, sidecar)
        try:
            fsync_dir(output.parent)
            require_unused_files(output, SQLITE_JOURNALS)
            os.link(staged, output)
        except (OSError, ValueError):
            sidecar.unlink()
            raise
        fsync_dir(output.parent)
        return result


def restore(source, target):
    source, target = Path(source).resolve(), Path(target).absolute()
    expected = manifest_checksum(Path(str(source) + '.json'))
    target.parent.mkdir(parents=True, mode=0o700, exist_ok=True)
    target = target.parent.resolve() / target.name
    if target in (Path(str(source) + suffix) for suffix in RESTORE_FILES + ('.lock',)):
        raise ValueError('restore destination must differ from the backup and its side files')
    lock_fd = os.open(str(target) + '.lock', os.O_CREAT | os.O_RDWR | getattr(os, 'O_NOFOLLOW', 0), 0o600)
    try:
        fcntl.flock(lock_fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        require_unused_files(target, RESTORE_FILES)
        with tempfile.TemporaryDirectory(prefix='.litepay-restore-', dir=target.parent) as directory:
            staged = Path(directory) / 'restored.db'
            copy_archive(source, staged, expected)
            result = validate(staged)
            # A restored gateway must revalidate independent merchant cancellation receipts.
            if result['schema'] >= 14:
                with closing(sqlite3.connect(staged)) as recovered:
                    old_gen = recovered.execute('SELECT generation FROM gateway_recoveries WHERE id=1').fetchone()[0]
                    new_gen = secrets.token_hex(16)
                    while new_gen == old_gen:
                        new_gen = secrets.token_hex(16)
                    recovered.execute("UPDATE gateway_recoveries SET generation=?,acknowledged=0,reason='SQLite backup restore',created_at=? WHERE id=1",
                                      (new_gen, datetime.datetime.now(datetime.timezone.utc).isoformat(' ')))
                    recovered.commit()
                result = validate(staged)
            fsync_file(staged)
            require_unused_files(target, RESTORE_FILES)
            os.link(staged, target)
            fsync_dir(target.parent)
        return result
    finally:
        os.close(lock_fd)


def fingerprint(path, exclude_recovery=False):
    with connect(path) as db:
        digest = hashlib.sha256()
        for line in db.iterdump():
            if exclude_recovery and line.startswith('INSERT INTO \"gateway_recoveries\"'):
                continue
            digest.update(line.encode())
        return digest.hexdigest()


def drill(source):
    with tempfile.TemporaryDirectory(prefix='litepay-recovery-drill-') as directory:
        backup, restored = Path(directory) / 'backup.db', Path(directory) / 'restored.db'
        snapshot(source, backup)
        result = restore(backup, restored)
        if fingerprint(backup, exclude_recovery=True) != fingerprint(restored, exclude_recovery=True):
            raise ValueError('orders, evidence, cursors, credentials, or task state changed during recovery')
        result['drill'] = 'passed'
        return result


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('command', choices=('check', 'backup', 'restore', 'drill'))
    parser.add_argument('--database', required=True, help='live DB, or backup DB for restore')
    parser.add_argument('--output', help='new backup or restoration path')
    args = parser.parse_args()
    if args.command in ('backup', 'restore') and not args.output:
        parser.error('--output is required')
    try:
        if args.command == 'check':
            result = check(args.database)
        elif args.command == 'backup':
            result = snapshot(args.database, args.output)
        elif args.command == 'restore':
            result = restore(args.database, args.output)
        else:
            result = drill(args.database)
        print(json.dumps(result))
    except Exception as error:
        # Never dump configuration, credential values, or raw DB rows into diagnostics.
        parser.exit(1, 'Payment DB operation failed: ' + type(error).__name__ + '\n')


if __name__ == '__main__':
    main()
