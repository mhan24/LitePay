CREATE TABLE IF NOT EXISTS cancellations (
            gateway TEXT NOT NULL, payment_id INTEGER NOT NULL, trade_id TEXT NOT NULL,
            order_id TEXT NOT NULL, outcome TEXT NOT NULL, attempts INTEGER NOT NULL,
            next_at REAL NOT NULL, updated_at REAL NOT NULL, missing_streak INTEGER NOT NULL DEFAULT 0,
            carried_generation TEXT,
            PRIMARY KEY(gateway, payment_id, trade_id, order_id));
CREATE INDEX IF NOT EXISTS cancellations_due ON cancellations(gateway,outcome,next_at,updated_at);
CREATE TABLE IF NOT EXISTS discovery(gateway TEXT PRIMARY KEY,canceled_at TEXT NOT NULL DEFAULT '',
    order_id INTEGER NOT NULL DEFAULT 0,audit_payment_id INTEGER NOT NULL DEFAULT 0,
    max_payment_id INTEGER NOT NULL DEFAULT 0,next_audit REAL NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS discovery_orders(gateway TEXT NOT NULL,order_id INTEGER NOT NULL,
    after_payment_id INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(gateway,order_id));
CREATE TABLE IF NOT EXISTS discovery_boundaries(
    gateway TEXT NOT NULL,payments INTEGER NOT NULL,until_stamp TEXT NOT NULL,until_id INTEGER NOT NULL,
    after_stamp TEXT NOT NULL,after_id INTEGER NOT NULL,verified INTEGER NOT NULL,
    PRIMARY KEY(gateway,payments));
CREATE TABLE IF NOT EXISTS discovery_seen_orders(
    gateway TEXT NOT NULL,second TEXT NOT NULL,order_id INTEGER NOT NULL,
    PRIMARY KEY(gateway,second,order_id));
CREATE TABLE IF NOT EXISTS discovery_health(gateway TEXT PRIMARY KEY,pending INTEGER NOT NULL,
    oldest_unread_at REAL NOT NULL,checked_at REAL NOT NULL);
CREATE TABLE IF NOT EXISTS gateway_epochs(gateway TEXT PRIMARY KEY,generation TEXT NOT NULL,audit_id INTEGER NOT NULL DEFAULT 0,scanned INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS epoch_receipts(gateway TEXT,payment_id INTEGER,trade_id TEXT,order_id TEXT,generation TEXT,outcome TEXT,updated_at REAL,
    PRIMARY KEY(gateway,payment_id,trade_id,order_id,generation));
CREATE TABLE IF NOT EXISTS conflict_reviews(id INTEGER PRIMARY KEY,gateway TEXT,payment_id INTEGER,trade_id TEXT,order_id TEXT,generation TEXT,operator TEXT,reason TEXT,created_at REAL);
CREATE INDEX IF NOT EXISTS conflict_reviews_payment ON conflict_reviews(gateway,payment_id,generation,trade_id,order_id);
CREATE TABLE IF NOT EXISTS missing_reviews(id INTEGER PRIMARY KEY,gateway TEXT,payment_id INTEGER,trade_id TEXT,order_id TEXT,generation TEXT,operator TEXT,reason TEXT,created_at REAL);
CREATE TABLE IF NOT EXISTS payment_anomalies(gateway TEXT NOT NULL,payment_id INTEGER NOT NULL,trade_id TEXT NOT NULL,order_id TEXT NOT NULL,
    exception_code TEXT NOT NULL,paid_at TEXT NOT NULL,outcome TEXT NOT NULL,attempts INTEGER NOT NULL DEFAULT 0,next_at REAL NOT NULL,updated_at REAL NOT NULL,
    review_generation TEXT NOT NULL DEFAULT '',checked_generation TEXT NOT NULL DEFAULT '',carried_generation TEXT,
    PRIMARY KEY(gateway,payment_id,trade_id,order_id));
CREATE INDEX IF NOT EXISTS payment_anomalies_due ON payment_anomalies(gateway,outcome,next_at,updated_at);
CREATE TABLE IF NOT EXISTS superseded_tasks (
    gateway TEXT NOT NULL,payment_id INTEGER NOT NULL,kind TEXT NOT NULL,trade_id TEXT NOT NULL,order_id TEXT NOT NULL,
    outcome TEXT NOT NULL,attempts INTEGER NOT NULL,updated_at REAL NOT NULL,next_at REAL NOT NULL,missing_streak INTEGER NOT NULL DEFAULT 0,
    exception_code TEXT NOT NULL DEFAULT '',paid_at TEXT NOT NULL DEFAULT '',
    review_generation TEXT NOT NULL DEFAULT '',checked_generation TEXT NOT NULL DEFAULT '',
    replaced_at REAL NOT NULL,PRIMARY KEY(gateway,payment_id,kind,trade_id,order_id));
CREATE TABLE IF NOT EXISTS anomaly_discovery(gateway TEXT PRIMARY KEY,updated_at TEXT NOT NULL DEFAULT '',payment_id INTEGER NOT NULL DEFAULT 0,
    max_payment_id INTEGER NOT NULL DEFAULT 0,pending INTEGER NOT NULL DEFAULT 1,oldest_unread_at REAL NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS health(id INTEGER PRIMARY KEY,last_attempt REAL,last_success REAL);
