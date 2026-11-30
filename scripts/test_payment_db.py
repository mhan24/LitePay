import fcntl
import importlib.util
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('dbtool', Path(__file__).with_name('payment_db.py'))
tool = importlib.util.module_from_spec(spec)
spec.loader.exec_module(tool)


class PaymentDBTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.path = self.root / 'live.db'
        self.db = sqlite3.connect(self.path)
        self.addCleanup(self.db.close)
        self.db.executescript('''PRAGMA user_version=9; PRAGMA journal_mode=WAL;
            CREATE TABLE orders(id INTEGER PRIMARY KEY,status,provider,currency,pay_units,receiver,selected_at,expires_at);
            CREATE TABLE transactions(provider,event_id,order_id,state,receiver,currency,units,occurred_at,reason);
            CREATE TABLE callbacks(order_id,attempt_base,attempts,recoveries);
            CREATE TABLE slots(order_id,provider,currency,units);
            CREATE TABLE scan_cursors(provider,scanned_until);
            CREATE TABLE settings(payload);
            CREATE TABLE credentials(name,value);
            CREATE TABLE notify_logs(id);
            CREATE TABLE confirmation_tasks(provider,event_id,state,deadline);
            CREATE TABLE ton_scan_checkpoints(receiver,active,"from","to",pages,lt,hash);
            CREATE TABLE callback_recoveries(id);
            INSERT INTO orders VALUES(1,'PAID','okx','USDT',100,'receiver','2026-11-10 00:00','2026-11-10 01:00');
            INSERT INTO transactions VALUES('okx','deposit',1,'confirmed','receiver','USDT',100,'2026-11-10 00:30','claimed');
            INSERT INTO callbacks VALUES(1,5,6,1);
            INSERT INTO credentials VALUES('secret','do-not-print');
            INSERT INTO settings VALUES('{}');
            INSERT INTO scan_cursors VALUES('okx','2026-11-10');
            INSERT INTO ton_scan_checkpoints VALUES('wallet',1,'2026-11-09','2026-11-10',40,'200','hash');
        ''')
        self.db.commit()

    def test_wal_consistent_snapshot_and_restore_preserve_recovery_state(self):
        backup, restored = self.root / 'backup.db', self.root / 'restored.db'
        result = tool.snapshot(self.path, backup)
        self.assertNotIn('do-not-print', str(result))
        self.assertEqual(backup.stat().st_mode & 0o777, 0o600)
        tool.restore(backup, restored)
        self.assertEqual(tool.fingerprint(backup), tool.fingerprint(restored))
        self.assertEqual(tool.drill(self.path)['drill'], 'passed')

    def test_restore_refuses_active_lock_and_existing_database(self):
        backup, restored = self.root / 'backup.db', self.root / 'restored.db'
        tool.snapshot(self.path, backup)
        with open(str(restored) + '.lock', 'w') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            with self.assertRaises(BlockingIOError):
                tool.restore(backup, restored)
        tool.restore(backup, restored)
        with self.assertRaises(ValueError):
            tool.restore(backup, restored)
        with self.assertRaises(FileExistsError):
            tool.snapshot(self.path, backup)

    def test_checksum_and_payment_invariants(self):
        backup = self.root / 'backup.db'
        tool.snapshot(self.path, backup)
        with open(backup, 'ab') as file:
            file.write(b'changed')
        with self.assertRaises(ValueError):
            tool.restore(backup, self.root / 'restored.db')
        self.db.execute('DELETE FROM transactions')
        self.db.commit()
        with self.assertRaises(ValueError):
            tool.validate(self.path)

class PaymentAttemptDBTest(PaymentDBTest):
    def setUp(self):
        super().setUp()
        self.db.executescript('''PRAGMA user_version=10;
            ALTER TABLE orders ADD COLUMN signing_key_id INTEGER DEFAULT 1;
            ALTER TABLE callbacks ADD COLUMN signing_key_id INTEGER DEFAULT 1;
            ALTER TABLE transactions ADD COLUMN attempt_id INTEGER DEFAULT NULL;
            CREATE TABLE payment_attempts(id,order_id,provider,receiver,currency,units,selected_at,expires_at,settle_until);
            CREATE TABLE signing_keys(id,token);
            CREATE TABLE payment_recoveries(order_id,operator,reason,provider,event_id,attempt_id);
            CREATE TABLE historical_scans(order_id,attempt_id,cursor,"from","to",operator,reason,state);
            INSERT INTO signing_keys VALUES(1,'private-key-version');
            INSERT INTO payment_attempts VALUES(1,1,'okx','receiver','USDT',100,'2026-11-10 00:00','2026-11-10 01:00','2026-11-12 01:00');
        ''')
        self.db.commit()

    def test_versioned_keys_and_historical_attempts_preserved(self):
        self.assertEqual(tool.drill(self.path)['schema'], 10)
        self.db.execute('UPDATE orders SET signing_key_id=99')
        self.db.commit()
        with self.assertRaises(ValueError):
            tool.validate(self.path)


class CapacityDBTest(PaymentAttemptDBTest):
    expected_schema = 11
    def setUp(self):
        super().setUp()
        self.db.executescript('''PRAGMA user_version=11;
            ALTER TABLE orders ADD COLUMN selection_changes INTEGER DEFAULT 1;
            ALTER TABLE orders ADD COLUMN next_expiry_check_at TEXT;
            ALTER TABLE callbacks ADD COLUMN state TEXT DEFAULT 'merchant_review';
            ALTER TABLE callbacks ADD COLUMN delivered_at TEXT;
        ''')
        self.db.commit()

    def test_versioned_keys_and_historical_attempts_preserved(self):
        self.assertEqual(tool.drill(self.path)['schema'], self.expected_schema)
        self.db.execute('UPDATE orders SET signing_key_id=99')
        self.db.commit()
        with self.assertRaises(ValueError):
            tool.validate(self.path)

    def test_review_hold_and_expiry_schedule_invariants(self):
        self.assertEqual(tool.validate(self.path)['schema'], self.expected_schema)
        with self.db:
            self.db.execute("UPDATE callbacks SET state='delivered'")
        with self.assertRaises(ValueError):
            tool.validate(self.path)
        self.db.execute("UPDATE callbacks SET state='merchant_review'")
        self.db.execute("UPDATE callbacks SET delivered_at='2026-11-10'")
        self.db.commit()
        with self.assertRaises(ValueError):
            tool.validate(self.path)
        self.db.execute('UPDATE callbacks SET delivered_at=NULL')
        self.db.execute("INSERT INTO orders(id,status) VALUES(2,'READY')")
        self.db.commit()
        with self.assertRaises(ValueError):
            tool.validate(self.path)

    def test_in_flight_callback_is_a_valid_backup_state(self):
        self.db.execute("UPDATE callbacks SET state='in_flight'")
        self.db.commit()
        self.assertEqual(tool.drill(self.path)['schema'], self.expected_schema)


class QueueDBTest(CapacityDBTest):
    expected_schema = 12

    def setUp(self):
        super().setUp()
        self.db.executescript('''PRAGMA user_version=12;
            ALTER TABLE historical_scans ADD COLUMN chunk_millis INTEGER DEFAULT 3600000;
            ALTER TABLE historical_scans ADD COLUMN priority INTEGER DEFAULT 0;
            CREATE TABLE integration_healths(name,pending,failures,conflicts,reported_at);
            CREATE TABLE history_coverages(scan_id,provider,receiver,"from","to",observed_at);
            ALTER TABLE historical_scans ADD COLUMN id INTEGER;
            ALTER TABLE historical_scans ADD COLUMN automatic INTEGER;
            ALTER TABLE historical_scans ADD COLUMN provider TEXT;
            ALTER TABLE historical_scans ADD COLUMN receiver TEXT;
            ALTER TABLE historical_scans ADD COLUMN created_at TEXT;
            ALTER TABLE historical_scans ADD COLUMN coverage_after TEXT;
            ALTER TABLE historical_scans ADD COLUMN required_after TEXT;
        ''')
        self.db.commit()

    def test_shared_coverage_provenance_survives_backup(self):
        self.db.execute("INSERT INTO historical_scans(id,order_id,attempt_id,cursor,\"from\",\"to\",operator,reason,automatic,provider,receiver,created_at,state) VALUES(99,1,1,'2026-11-10 01:00','2026-11-10 00:00','2026-11-10 01:00','system','final',1,'okx','receiver','2026-11-12 02:00','completed')")
        self.db.execute("INSERT INTO history_coverages VALUES(99,'okx','receiver','2026-11-10 00:00','2026-11-10 01:00','2026-11-12 02:00')")
        self.db.commit()
        self.assertEqual(tool.drill(self.path)['schema'], self.expected_schema)
        for stamp in ('2026-11-12 01:00', '2026-11-12 02:00:00.000000001', None):
            with self.subTest(stamp=stamp):
                with self.db:
                    self.db.execute("UPDATE history_coverages SET observed_at=?", (stamp,))
                with self.assertRaises(ValueError):
                    tool.validate(self.path)
        with self.db:
            self.db.execute("UPDATE history_coverages SET observed_at='2026-11-12 02:00'")
            self.db.execute("UPDATE historical_scans SET cursor='2026-11-10 00:30', state='pending'")
        with self.assertRaises(ValueError):
            tool.validate(self.path)  # Claim extends past the stored checkpoint.
        with self.db:
            self.db.execute("""UPDATE history_coverages SET "to"='2026-11-10 00:30'""")
        self.assertEqual(tool.validate(self.path)['schema'], self.expected_schema)
        with self.db:
            self.db.execute("UPDATE historical_scans SET state='completed'")
        with self.assertRaises(ValueError):
            tool.validate(self.path)


class FairQueueDBTest(QueueDBTest):
    expected_schema = 13

    def setUp(self):
        super().setUp()
        self.db.executescript("PRAGMA user_version=13; ALTER TABLE scan_cursors ADD COLUMN historical_turn INTEGER NOT NULL DEFAULT 0;")
        self.db.commit()

    def test_fair_scheduler_progress_is_backed_up_and_validated(self):
        self.db.execute('UPDATE scan_cursors SET historical_turn=3')
        self.db.commit()
        self.assertEqual(tool.drill(self.path)['schema'], self.expected_schema)
        self.db.execute('UPDATE scan_cursors SET historical_turn=8')
        self.db.commit()
        with self.assertRaises(ValueError):
            tool.validate(self.path)


class RecoveryDBTest(FairQueueDBTest):
    expected_schema = 14

    def setUp(self):
        super().setUp()
        self.db.executescript("""PRAGMA user_version=14;
            ALTER TABLE orders ADD COLUMN trade_no TEXT;
            ALTER TABLE orders ADD COLUMN out_trade_no TEXT;
            CREATE TABLE gateway_recoveries(id INTEGER PRIMARY KEY,generation TEXT,acknowledged INTEGER,reason TEXT,created_at TEXT);
            INSERT INTO gateway_recoveries VALUES(1,'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',1,'initial','2026-11-10');
            ALTER TABLE integration_healths ADD COLUMN missing INTEGER DEFAULT 0;
            CREATE TABLE cancellation_intents(out_trade_no TEXT PRIMARY KEY,trade_no TEXT,created_at TEXT);
            INSERT INTO cancellation_intents VALUES('canceled-mall','canceled-gateway','2026-11-10');
        """)
        self.db.commit()

    def test_wal_consistent_snapshot_and_restore_preserve_recovery_state(self):
        backup, restored = self.root / 'backup.db', self.root / 'restored.db'
        tool.snapshot(self.path, backup)
        tool.restore(backup, restored)
        self.assertEqual(tool.fingerprint(backup,exclude_recovery=True),tool.fingerprint(restored,exclude_recovery=True))
        with sqlite3.connect(restored) as recovered:
            generation,acknowledged=recovered.execute('SELECT generation,acknowledged FROM gateway_recoveries').fetchone()
            self.assertNotEqual(generation,'a'*32)
            self.assertEqual(acknowledged,0)
            self.assertEqual(recovered.execute('SELECT count(*) FROM cancellation_intents').fetchone()[0],1)
        self.assertEqual(tool.drill(self.path)['drill'],'passed')




class DiscoveryHealthDBTest(RecoveryDBTest):
    expected_schema = 15

    def setUp(self):
        super().setUp()
        self.db.executescript('''PRAGMA user_version=15;
            ALTER TABLE integration_healths ADD COLUMN discovery_pending INTEGER NOT NULL DEFAULT 0;
            ALTER TABLE integration_healths ADD COLUMN discovery_lag_seconds INTEGER NOT NULL DEFAULT 0;
        ''')
        self.db.commit()

    def test_invalid_discovery_metrics_are_rejected(self):
        self.db.execute("INSERT INTO integration_healths(name,pending,failures,conflicts,reported_at,missing,discovery_pending,discovery_lag_seconds) VALUES('dujiao_cancel_sync',0,0,0,1,0,2,0)")
        self.db.commit()
        with self.assertRaises(ValueError):
            tool.validate(self.path)
        self.db.execute('UPDATE integration_healths SET discovery_pending=1,discovery_lag_seconds=300')
        self.db.commit()
        self.assertEqual(tool.drill(self.path)['schema'],self.expected_schema)


class CancellationReviewDBTest(DiscoveryHealthDBTest):
    expected_schema = 16

    def setUp(self):
        super().setUp()
        self.db.executescript("""PRAGMA user_version=16;
            CREATE TABLE cancellation_reviews(id INTEGER PRIMARY KEY,order_id,provider,event_id,state,review_generation,operator,reason,refund_reference,resolved_at);
            CREATE TABLE cancellation_review_audits(id INTEGER PRIMARY KEY,review_id,generation,operator,reason,refund_reference);
        """)
        self.db.commit()

    def test_refund_audit_survives_restore_without_changing_payment_ownership(self):
        self.db.execute("INSERT INTO cancellation_reviews VALUES(1,1,'okx','deposit','refund_recorded',?,'operator','checked actual refund','external-refund','2026-11-11')",('a'*32,))
        self.db.execute("INSERT INTO cancellation_review_audits VALUES(1,1,?,'operator','checked actual refund','external-refund')",('a'*32,))
        self.db.execute("UPDATE callbacks SET state='canceled_refunded'")
        self.db.execute("UPDATE transactions SET units=100 WHERE event_id='deposit'")
        self.db.commit()
        self.assertEqual(tool.drill(self.path)['schema'],self.expected_schema)
        self.db.execute('DELETE FROM cancellation_review_audits');self.db.commit()
        with self.assertRaises(ValueError):tool.validate(self.path)


class CompleteCancellationReviewDBTest(CancellationReviewDBTest):
    expected_schema = 17

    def setUp(self):
        super().setUp()
        self.db.execute('PRAGMA user_version=17')
        self.db.commit()

    def test_partial_refund_cannot_be_a_terminal_callback(self):
        self.db.execute("UPDATE transactions SET units=100 WHERE event_id='deposit'")
        self.db.execute("INSERT INTO transactions(provider,event_id,state,attempt_id,receiver,currency,units,occurred_at) VALUES('okx','extra','confirmed',1,'receiver','USDT',100,'2026-11-10 00:30')")
        self.db.execute("INSERT INTO cancellation_reviews VALUES(1,1,'okx','deposit','refund_recorded',?,'operator','actual refund A','proof-A','2026-11-11')", ('a'*32,))
        self.db.execute("INSERT INTO cancellation_review_audits VALUES(1,1,?,'operator','actual refund A','proof-A')",('a'*32,))
        self.db.execute("UPDATE callbacks SET state='canceled_refunded'")
        self.db.commit()
        with self.assertRaises(ValueError):
            tool.validate(self.path)
        self.db.execute("INSERT INTO cancellation_reviews VALUES(2,1,'okx','extra','open','','','','',NULL)")
        self.db.commit()
        with self.assertRaises(ValueError):
            tool.validate(self.path)
        self.db.execute("UPDATE callbacks SET state='merchant_review'")
        self.db.commit()
        self.assertEqual(tool.drill(self.path)['schema'],17)

    def test_snapshot_cleanup_and_manifest_validation_edge_cases(self):
        from unittest.mock import patch
        missing = self.root / 'missing.db'
        out = self.root / 'out.db'
        with self.assertRaises(sqlite3.Error):
            tool.snapshot(missing, out)
        self.assertFalse(out.exists())

        preexisting_sidecar = Path(str(out) + '.json')
        preexisting_sidecar.write_text('keep-me')
        with self.assertRaises(FileExistsError):
            tool.snapshot(self.path, out)
        self.assertFalse(out.exists())
        self.assertEqual(preexisting_sidecar.read_text(), 'keep-me')

        backup = self.root / 'valid-backup.db'
        tool.snapshot(self.path, backup)
        sidecar = Path(str(backup) + '.json')
        sidecar.write_text('[]')
        with self.assertRaises(ValueError):
            tool.restore(backup, self.root / 'r1.db')
        with self.assertRaises(ValueError):
            tool.restore(backup, backup)

        # Collision retry on gateway_recoveries.generation rotation.
        tool.snapshot(self.path, self.root / 'valid-backup2.db')
        old_gen = self.db.execute('SELECT generation FROM gateway_recoveries WHERE id=1').fetchone()[0]
        restored = self.root / 'r2.db'
        with patch.object(tool.secrets, 'token_hex', side_effect=[old_gen, 'b' * 32]):
            tool.restore(self.root / 'valid-backup2.db', restored)
        with sqlite3.connect(restored) as conn:
            self.assertEqual(conn.execute('SELECT generation FROM gateway_recoveries WHERE id=1').fetchone()[0], 'b' * 32)

        self.db.execute('UPDATE settings SET payload=NULL')
        self.db.commit()
        with self.assertRaises(ValueError):
            tool.validate(self.path)

    def test_snapshot_cleans_up_on_keyboard_interrupt(self):
        from unittest.mock import patch
        out = self.root / 'interrupted.db'
        with patch.object(tool, 'validate', side_effect=KeyboardInterrupt):
            with self.assertRaises(KeyboardInterrupt):
                tool.snapshot(self.path, out)
        self.assertFalse(out.exists())
        self.assertFalse(Path(str(out) + '.json').exists())




class BackupEvidenceTest(unittest.TestCase):
    def test_paid_order_matches_its_claimed_receipt_with_or_without_an_attempt(self):
        for schema, fixture_type in [(8, PaymentDBTest), (9, PaymentDBTest),
                                     (10, PaymentAttemptDBTest), (17, CompleteCancellationReviewDBTest)]:
            fixture = fixture_type()
            fixture.setUp()
            self.addCleanup(fixture.doCleanups)
            fixture.db.execute('PRAGMA user_version=' + str(schema))
            if schema >= 10:
                fixture.db.execute('UPDATE transactions SET attempt_id=1')
            fixture.db.commit()
            self.assertEqual(tool.validate(fixture.path)['schema'], schema)
            for column, value in [('pay_units', 101), ('provider', 'bitget'), ('receiver', None),
                                  ('currency', 'USDC'), ('selected_at', '2026-11-10 00:31'), ('expires_at', None)]:
                with self.subTest(schema=schema, column=column):
                    original = fixture.db.execute('SELECT ' + column + ' FROM orders').fetchone()[0]
                    with fixture.db:
                        fixture.db.execute('UPDATE orders SET ' + column + '=?', (value,))
                    with self.assertRaises(ValueError):
                        tool.validate(fixture.path)
                    with fixture.db:
                        fixture.db.execute('UPDATE orders SET ' + column + '=?', (original,))

    def test_attempt_requires_a_complete_payment_window_and_amount(self):
        fixture = PaymentAttemptDBTest()
        fixture.setUp()
        self.addCleanup(fixture.doCleanups)
        for field in ('selected_at', 'expires_at', 'settle_until', 'units'):
            with self.subTest(field=field):
                original = fixture.db.execute('SELECT ' + field + ' FROM payment_attempts').fetchone()[0]
                with fixture.db:
                    fixture.db.execute('UPDATE payment_attempts SET ' + field + '=NULL')
                with self.assertRaises(ValueError):
                    tool.validate(fixture.path)
                with fixture.db:
                    fixture.db.execute('UPDATE payment_attempts SET ' + field + '=?', (original,))

    def test_manual_payment_requires_audit_for_same_claim_and_attempt(self):
        fixture = PaymentAttemptDBTest()
        fixture.setUp()
        self.addCleanup(fixture.doCleanups)
        with fixture.db:
            fixture.db.execute("UPDATE transactions SET attempt_id=1,reason='manual_reconciled'")
            fixture.db.execute("INSERT INTO payment_recoveries VALUES(1,'admin','checked','okx','deposit',1)")
        self.assertEqual(tool.drill(fixture.path)['schema'], 10)
        for change in ["UPDATE payment_recoveries SET attempt_id=2",
                       "UPDATE payment_recoveries SET event_id='missing'",
                       "DELETE FROM payment_recoveries",
                       "INSERT INTO payment_recoveries SELECT * FROM payment_recoveries",
                       "UPDATE transactions SET reason='claimed'"]:
            with self.subTest(change=change):
                with fixture.db:
                    fixture.db.execute(change)
                with self.assertRaises(ValueError):
                    tool.validate(fixture.path)
                with fixture.db:
                    fixture.db.execute('DELETE FROM payment_recoveries')
                    fixture.db.execute("INSERT INTO payment_recoveries VALUES(1,'admin','checked','okx','deposit',1)")
                    fixture.db.execute("UPDATE transactions SET reason='manual_reconciled'")

    def test_callback_must_use_the_key_pinned_to_its_order(self):
        fixture = PaymentAttemptDBTest()
        fixture.setUp()
        self.addCleanup(fixture.doCleanups)
        with fixture.db:
            fixture.db.execute("INSERT INTO signing_keys VALUES(2,'second-key')")
            fixture.db.execute("UPDATE callbacks SET signing_key_id=2")
        with self.assertRaises(ValueError):
            tool.snapshot(fixture.path, fixture.root / 'invalid.db')

    def test_linked_receipt_requires_a_matching_amount_and_timestamp(self):
        fixture = PaymentAttemptDBTest()
        fixture.setUp()
        self.addCleanup(fixture.doCleanups)
        for units, stamp in [(None, '2026-11-10 00:30'), (100, None)]:
            with self.subTest(units=units, stamp=stamp):
                with fixture.db:
                    fixture.db.execute("UPDATE transactions SET attempt_id=1,receiver='receiver',currency='USDT',units=?,occurred_at=?", (units, stamp))
                with self.assertRaises(ValueError):
                    tool.validate(fixture.path)


class BackupPublicationTest(unittest.TestCase):
    def test_checkpointed_wal_read_keeps_gateway_stopped_and_requires_no_journals(self):
        fixture = PaymentDBTest()
        fixture.setUp()
        self.addCleanup(fixture.doCleanups)
        self.assertEqual(fixture.db.execute('PRAGMA wal_checkpoint(TRUNCATE)').fetchone()[0], 0)
        fixture.db.close()
        for suffix in tool.SQLITE_JOURNALS:
            Path(str(fixture.path) + suffix).unlink(missing_ok=True)
        lock_path = Path(str(fixture.path) + '.lock')
        lock_path.touch(mode=0o600)

        # Exercise the macOS read-only WAL failure on SQLite builds that create a
        # shared-memory index automatically, too.
        original_connect = sqlite3.connect

        class MissingWALIndex(sqlite3.Connection):
            def execute(self, sql, *params):
                if sql == 'PRAGMA schema_version':
                    raise sqlite3.OperationalError('unable to open database file')
                return super().execute(sql, *params)

        def no_index(database, **kwargs):
            if database.endswith('?mode=ro'):
                kwargs['factory'] = MissingWALIndex
            return original_connect(database, **kwargs)

        with patch.object(tool.sqlite3, 'connect', side_effect=no_index), lock_path.open('rb') as service_lock:
            with tool.connect(fixture.path) as reader:
                self.assertEqual(reader.execute('SELECT count(*) FROM orders').fetchone()[0], 1)
                with self.assertRaises(BlockingIOError):
                    fcntl.flock(service_lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            fcntl.flock(service_lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            with self.assertRaises(BlockingIOError):
                tool.validate(fixture.path)
            fcntl.flock(service_lock, fcntl.LOCK_UN)
            for suffix in tool.SQLITE_JOURNALS:
                journal = Path(str(fixture.path) + suffix)
                journal.touch()
                with self.subTest(suffix=suffix), self.assertRaises(ValueError):
                    tool.validate(fixture.path)
                journal.unlink()
            os.link(fixture.path, fixture.root / 'alias.db')
            with self.assertRaises(ValueError):
                tool.validate(fixture.path)

    def test_destination_side_files_appearing_during_staging_are_preserved(self):
        fixture = PaymentDBTest()
        fixture.setUp()
        self.addCleanup(fixture.doCleanups)
        backup = fixture.root / 'valid-backup.db'
        tool.snapshot(fixture.path, backup)
        validate = tool.validate
        for operation, source, suffix in [(tool.snapshot, fixture.path, '-wal'), (tool.restore, backup, '.json')]:
            with self.subTest(operation=operation.__name__):
                output = fixture.root / operation.__name__
                existing = Path(str(output) + suffix)

                def write_side_file(staged):
                    result = validate(staged)
                    existing.write_bytes(b'concurrent file')
                    return result

                with patch.object(tool, 'validate', side_effect=write_side_file), self.assertRaises(ValueError):
                    operation(source, output)
                self.assertFalse(output.exists())
                self.assertEqual(existing.read_bytes(), b'concurrent file')
                if operation == tool.snapshot:
                    self.assertFalse(Path(str(output) + '.json').exists())

    def test_backup_and_restore_reserve_manifest_paths(self):
        fixture = PaymentDBTest()
        fixture.setUp()
        self.addCleanup(fixture.doCleanups)
        with self.assertRaises(ValueError):
            tool.snapshot(fixture.path, Path(str(fixture.path) + '.json'))
        backup = fixture.root / 'backup.db'
        tool.snapshot(fixture.path, backup)
        target = fixture.root / 'restored.db'
        sidecar = Path(str(target) + '.json')
        sidecar.write_text('pre-existing manifest')
        with self.assertRaises(ValueError):
            tool.restore(backup, target)
        self.assertFalse(target.exists())
        self.assertEqual(sidecar.read_text(), 'pre-existing manifest')

    def test_check_command_verifies_a_backup_against_its_manifest(self):
        fixture = PaymentDBTest()
        fixture.setUp()
        self.addCleanup(fixture.doCleanups)
        backup = fixture.root / 'backup.db'
        tool.snapshot(fixture.path, backup)
        with sqlite3.connect(backup) as changed:
            changed.execute("INSERT INTO notify_logs VALUES(9)")
        for command, path, expected in [('check', fixture.path, 0), ('check', backup, 1), ('drill', backup, 1)]:
            with self.subTest(command=command, database=path.name):
                result = subprocess.run([sys.executable, tool.__file__, command, '--database', str(path)],
                                        capture_output=True, text=True)
                self.assertEqual(result.returncode, expected, result.stderr)

    def test_archived_wal_database_can_be_checked_drilled_and_restored_in_order(self):
        fixture = PaymentDBTest()
        fixture.setUp()
        self.addCleanup(fixture.doCleanups)
        backup = fixture.root / 'backup.db'
        manifest = tool.snapshot(fixture.path, backup)
        writer = sqlite3.connect(backup)
        try:
            writer.execute('PRAGMA journal_mode=WAL')
        finally:
            writer.close()
        manifest['sha256'] = tool.checksum(backup)
        Path(str(backup) + '.json').write_text(json.dumps(manifest))
        self.assertEqual(tool.check(backup)['schema'], 9)
        self.assertEqual(tool.drill(backup)['drill'], 'passed')
        self.assertEqual(tool.restore(backup, fixture.root / 'restored.db')['schema'], 9)
        self.assertEqual(tool.checksum(backup), manifest['sha256'])
        for suffix in ('-wal', '-shm', '-journal'):
            self.assertFalse(Path(str(backup) + suffix).exists())

        writer = sqlite3.connect(backup)
        self.addCleanup(writer.close)
        writer.execute('PRAGMA wal_autocheckpoint=0')
        with writer:
            writer.execute("INSERT INTO notify_logs VALUES(10)")
        self.assertEqual(tool.checksum(backup), manifest['sha256'])
        for operation, args in [(tool.check, (backup,)), (tool.drill, (backup,)),
                                (tool.restore, (backup, fixture.root / 'second.db'))]:
            with self.subTest(operation=operation.__name__), self.assertRaisesRegex(ValueError, 'side file'):
                operation(*args)

    def test_final_path_stays_free_until_validation_and_preserves_concurrent_file(self):
        fixture = PaymentDBTest()
        fixture.setUp()
        self.addCleanup(fixture.doCleanups)
        backup = fixture.root / 'backup.db'
        validate = tool.validate

        def finish_another_job(staged):
            result = validate(staged)
            with backup.open('xb') as other:
                other.write(b'already published')
            return result

        with patch.object(tool, 'validate', side_effect=finish_another_job):
            with self.assertRaises(FileExistsError):
                tool.snapshot(fixture.path, backup)
        self.assertEqual(backup.read_bytes(), b'already published')
        self.assertFalse(Path(str(backup) + '.json').exists())
        self.assertFalse(Path(str(backup) + '-shm').exists())

    def test_restore_rejects_backup_side_files(self):
        fixture = PaymentDBTest()
        fixture.setUp()
        self.addCleanup(fixture.doCleanups)
        backup = fixture.root / 'backup.db'
        tool.snapshot(fixture.path, backup)
        for suffix in ('-wal', '-shm', '-journal', '.lock'):
            target = Path(str(backup) + suffix)
            with self.subTest(suffix=suffix), self.assertRaises(ValueError):
                tool.restore(backup, target)
            self.assertFalse(target.exists())

    def test_restore_verifies_the_bytes_it_actually_stages(self):
        fixture = PaymentDBTest()
        fixture.setUp()
        self.addCleanup(fixture.doCleanups)
        backup = fixture.root / 'backup.db'
        target = fixture.root / 'restored.db'
        tool.snapshot(fixture.path, backup)
        original_lock = fcntl.flock

        def lock_and_change_source(fd, operation):
            original_lock(fd, operation)
            with sqlite3.connect(backup) as db:
                db.execute("INSERT INTO notify_logs VALUES(99)")

        with patch.object(tool.fcntl, 'flock', side_effect=lock_and_change_source):
            with self.assertRaisesRegex(ValueError, 'checksum'):
                tool.restore(backup, target)
        self.assertFalse(target.exists())


if __name__ == '__main__':
    unittest.main()
