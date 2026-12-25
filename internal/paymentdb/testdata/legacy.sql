PRAGMA user_version=9; PRAGMA journal_mode=WAL;
CREATE TABLE orders(id INTEGER PRIMARY KEY,status,provider,currency,pay_units,receiver,selected_at,expires_at);
CREATE TABLE transactions(provider,event_id,order_id,state,receiver,currency,units,occurred_at,reason);
CREATE TABLE callbacks(order_id,attempt_base,attempts,recoveries,attempt_limit INTEGER DEFAULT 0);
CREATE TABLE slots(order_id,provider,currency,units);
CREATE TABLE scan_cursors(provider,scanned_until);
CREATE TABLE settings(payload);
CREATE TABLE credentials(name,value);
CREATE TABLE notify_logs(id);
CREATE TABLE confirmation_tasks(provider,event_id,state,deadline,occurred_at,order_id);
CREATE TABLE ton_scan_checkpoints(receiver,active,"from","to",pages,lt,hash);
CREATE TABLE callback_recoveries(id);
INSERT INTO orders VALUES(1,'PAID','okx','USDT',100,'receiver','2026-11-10 00:00','2026-11-10 01:00');
INSERT INTO transactions VALUES('okx','deposit',1,'confirmed','receiver','USDT',100,'2026-11-10 00:30','claimed');
INSERT INTO callbacks(order_id,attempt_base,attempts,recoveries) VALUES(1,5,6,1);
INSERT INTO credentials VALUES('secret','do-not-print');
INSERT INTO settings VALUES('{}');
INSERT INTO scan_cursors VALUES('okx','2026-11-10');
INSERT INTO ton_scan_checkpoints VALUES('wallet',1,'2026-11-09','2026-11-10',40,'200','hash');

PRAGMA user_version=10;
ALTER TABLE orders ADD COLUMN signing_key_id INTEGER DEFAULT 1;
ALTER TABLE callbacks ADD COLUMN signing_key_id INTEGER DEFAULT 1;
ALTER TABLE transactions ADD COLUMN attempt_id INTEGER DEFAULT NULL;
CREATE TABLE payment_attempts(id,order_id,provider,receiver,currency,units,selected_at,expires_at,settle_until);
CREATE TABLE signing_keys(id,token);
CREATE TABLE payment_recoveries(order_id,operator,reason,provider,event_id,attempt_id);
CREATE TABLE historical_scans(order_id,attempt_id,cursor,"from","to",operator,reason,state);
INSERT INTO signing_keys VALUES(1,'private-key-version');
INSERT INTO payment_attempts VALUES(1,1,'okx','receiver','USDT',100,'2026-11-10 00:00','2026-11-10 01:00','2026-11-12 01:00');

PRAGMA user_version=11;
ALTER TABLE orders ADD COLUMN selection_changes INTEGER DEFAULT 1;
ALTER TABLE orders ADD COLUMN next_expiry_check_at TEXT;
ALTER TABLE callbacks ADD COLUMN state TEXT DEFAULT 'merchant_review';
ALTER TABLE callbacks ADD COLUMN delivered_at TEXT;
ALTER TABLE callbacks ADD COLUMN next_at TEXT;
ALTER TABLE callbacks ADD COLUMN lease_until TEXT;

PRAGMA user_version=12;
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

PRAGMA user_version=13; ALTER TABLE scan_cursors ADD COLUMN historical_turn INTEGER NOT NULL DEFAULT 0;

PRAGMA user_version=14;
ALTER TABLE orders ADD COLUMN trade_no TEXT;
ALTER TABLE orders ADD COLUMN out_trade_no TEXT;
CREATE TABLE gateway_recoveries(id INTEGER PRIMARY KEY,generation TEXT,acknowledged INTEGER,reason TEXT,created_at TEXT);
INSERT INTO gateway_recoveries VALUES(1,'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',1,'initial','2026-11-10');
ALTER TABLE integration_healths ADD COLUMN missing INTEGER DEFAULT 0;
CREATE TABLE cancellation_intents(out_trade_no TEXT PRIMARY KEY,trade_no TEXT,created_at TEXT);
INSERT INTO cancellation_intents VALUES('canceled-mall','canceled-gateway','2026-11-10');

PRAGMA user_version=15;
ALTER TABLE integration_healths ADD COLUMN discovery_pending INTEGER NOT NULL DEFAULT 0;
ALTER TABLE integration_healths ADD COLUMN discovery_lag_seconds INTEGER NOT NULL DEFAULT 0;

PRAGMA user_version=16;
CREATE TABLE cancellation_reviews(id INTEGER PRIMARY KEY,order_id,provider,event_id,state,review_generation,operator,reason,refund_reference,resolved_at);
CREATE TABLE cancellation_review_audits(id INTEGER PRIMARY KEY,review_id,generation,operator,reason,refund_reference);

PRAGMA user_version=17;

PRAGMA user_version=18;
ALTER TABLE transactions ADD COLUMN second_precision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE orders ADD COLUMN quote_precision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE orders ADD COLUMN quote_step INTEGER NOT NULL DEFAULT 0;
ALTER TABLE orders ADD COLUMN quote_minimum INTEGER NOT NULL DEFAULT 0;
ALTER TABLE orders ADD COLUMN quote_max_offset INTEGER NOT NULL DEFAULT 0;
CREATE TABLE cancellation_dispute_audits(id INTEGER PRIMARY KEY,order_id,attempt_id,provider,event_id,generation,outcome,reference,operator,reason,created_at,UNIQUE(provider,event_id,generation));
CREATE TABLE dispute_candidates(provider,event_id,order_id,PRIMARY KEY(provider,event_id,order_id));
