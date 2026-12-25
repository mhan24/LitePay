package cancelsync

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fixtureGateway = "https://pay.example.com"
const commerceSchema = `
CREATE TABLE orders(id INTEGER PRIMARY KEY,status TEXT,paid_at TIMESTAMP,canceled_at TIMESTAMP,deleted_at TIMESTAMP);
CREATE TABLE payments(id INTEGER PRIMARY KEY,order_id INTEGER,channel_id INTEGER,provider_type TEXT,status TEXT,paid_at TIMESTAMP,deleted_at TIMESTAMP,provider_ref TEXT,gateway_order_no TEXT,pay_url TEXT,exception_code TEXT,updated_at TIMESTAMP);
CREATE TABLE payment_channels(id INTEGER PRIMARY KEY,provider_type TEXT,config_json TEXT);
CREATE INDEX orders_cancel_cursor ON orders(canceled_at);
CREATE INDEX payments_order_cursor ON payments(order_id);
CREATE INDEX payments_update_cursor ON payments(updated_at);
INSERT INTO payment_channels VALUES(1,'bepusdt','{"gateway_url":"https://pay.example.com/","auth_token":"private"}');
`

type commerceFixture struct {
	merchant        *sql.DB
	source          *Source
	state           *sql.DB
	path, statePath string
}

func sourceExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func newCommerceFixture(t *testing.T) *commerceFixture {
	t.Helper()
	d := t.TempDir()
	f := &commerceFixture{path: filepath.Join(d, "commerce.db"), statePath: filepath.Join(d, "journal.db")}
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	f.merchant = db
	t.Cleanup(func() { db.Close() })
	sourceExec(t, db, commerceSchema)
	source, err := OpenSource(context.Background(), f.path)
	if err != nil {
		t.Fatal(err)
	}
	f.source = source
	t.Cleanup(func() { source.Close() })
	state, err := OpenJournal(context.Background(), f.statePath)
	if err != nil {
		t.Fatal(err)
	}
	f.state = state
	t.Cleanup(func() { state.Close() })
	return f
}

func (f *commerceFixture) add(t *testing.T, id int) {
	t.Helper()
	sourceExec(t, f.merchant, "INSERT INTO orders(id,status,canceled_at) VALUES(?,'canceled','2026-01-01')", id)
	sourceExec(t, f.merchant, "INSERT INTO payments(id,order_id,channel_id,provider_type,status,provider_ref,gateway_order_no,pay_url) VALUES(?,?,1,'bepusdt','expired',?,?,?)", id, id, fmt.Sprint("trade", id), fmt.Sprint("order", id), fixtureGateway+"/pay/test")
}

func sourceCount(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var count int
	if err := db.QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (f *commerceFixture) discover(t *testing.T, now float64) {
	t.Helper()
	if err := f.source.Discover(context.Background(), f.state, fixtureGateway, now); err != nil {
		t.Fatal(err)
	}
}

func TestSourceReadOnlyAndTokenContract(t *testing.T) {
	f := newCommerceFixture(t)
	ctx := context.Background()
	for i := 1; i <= 9; i++ {
		f.add(t, i)
	}
	sourceExec(t, f.merchant, "UPDATE orders SET status='pending_payment' WHERE id=2")
	sourceExec(t, f.merchant, "UPDATE payments SET paid_at='2026-01-01' WHERE id=3")
	sourceExec(t, f.merchant, "UPDATE payments SET pay_url='https://old.example.com/pay' WHERE id=4")
	sourceExec(t, f.merchant, "UPDATE payments SET pay_url='https://unexpected@pay.example.com/pay' WHERE id=5")
	sourceExec(t, f.merchant, "UPDATE payments SET provider_ref=NULL WHERE id=6")
	sourceExec(t, f.merchant, "UPDATE payments SET deleted_at='2026-01-01' WHERE id=7")
	sourceExec(t, f.merchant, "UPDATE orders SET paid_at='2026-01-01' WHERE id=8")
	sourceExec(t, f.merchant, `INSERT INTO payment_channels VALUES(2,'bepusdt','{"GATEWAY_URL":"https://pay.example.com","auth_token":"unexpected"}'),(3,'bepusdt','malformed'),(4,'bepusdt','null')`)
	sourceExec(t, f.merchant, "UPDATE payments SET channel_id=2 WHERE id=9")
	if _, err := f.source.db.Exec("UPDATE orders SET status='paid'"); err == nil {
		t.Fatal("commerce connection writable")
	}
	if token, err := f.source.GatewayToken(ctx, fixtureGateway); err != nil || token != "private" {
		t.Fatal("gateway token", err)
	}
	f.discover(t, 10)
	if sourceCount(t, f.state, "SELECT COUNT(*) FROM cancellations") != 1 {
		t.Fatal("ineligible cancellations queued")
	}
	if token, ok, err := f.source.Lookup(ctx, fixtureGateway, 1, "trade1", "order1", false); err != nil || !ok || token != "private" {
		t.Fatal("identity lookup", err)
	}
	sourceExec(t, f.merchant, "UPDATE payment_channels SET config_json=? WHERE id=1", `{"gateway_url":"https://pay.example.com","auth_token":"rotated"}`)
	if token, ok, err := f.source.Lookup(ctx, fixtureGateway, 1, "trade1", "order1", false); err != nil || !ok || token != "rotated" {
		t.Fatal("rotated source key", err)
	}
	sourceExec(t, f.merchant, "UPDATE payments SET gateway_order_no='changed' WHERE id=1")
	if _, ok, err := f.source.Lookup(ctx, fixtureGateway, 1, "trade1", "order1", false); err != nil || ok {
		t.Fatal("stale identity", err)
	}
	sourceExec(t, f.merchant, `UPDATE payment_channels SET config_json='{"gateway_url":"https://pay.example.com","auth_token":"different"}' WHERE id=2`)
	if _, err := f.source.GatewayToken(ctx, fixtureGateway); err == nil {
		t.Fatal("conflicting channel credentials accepted")
	}
	missing := filepath.Join(t.TempDir(), "absent.db")
	if source, err := OpenSource(ctx, missing); err == nil {
		source.Close()
		t.Fatal("missing commerce DB opened")
	}
	if _, err := OpenSource(ctx, "postgresql://operator:private@%xx"); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("malformed PostgreSQL location must report an error without its credentials")
	}
}

func TestPaymentAndChannelGatewayOrigins(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	for _, tc := range []struct {
		channel, payment       string
		wantToken, wantPayment bool
	}{
		{fixtureGateway, "http://pay.example.com/pay", true, false},
		{fixtureGateway, "//pay.example.com/pay", true, false},
		{fixtureGateway, "https://PAY.example.com:443/pay", true, true},
		{fixtureGateway, "https://pay.example.com:0443/pay", true, true},
		{"https://PAY.example.com:443/", fixtureGateway + "/pay", true, true},
		{fixtureGateway, "https://pay.example.com:444/pay", true, false},
		{"http://pay.example.com", fixtureGateway + "/pay", false, false},
		{"https://pay.example.com:444", fixtureGateway + "/pay", false, false},
		{fixtureGateway + "/other", fixtureGateway + "/pay", false, false},
		{fixtureGateway + "?", fixtureGateway + "/pay", false, false},
		{fixtureGateway + "#", fixtureGateway + "/pay", false, false},
	} {
		sourceExec(t, f.merchant, "UPDATE payment_channels SET config_json=?", fmt.Sprintf(`{"gateway_url":%q,"auth_token":"private"}`, tc.channel))
		sourceExec(t, f.merchant, "UPDATE payments SET pay_url=?", tc.payment)
		token, err := f.source.GatewayToken(t.Context(), fixtureGateway)
		if (err == nil) != tc.wantToken || (token == "private") != tc.wantToken {
			t.Errorf("channel %q: token match=%t, err=%v", tc.channel, token == "private", err)
		}
		_, found, err := f.source.Lookup(t.Context(), fixtureGateway, 1, "trade1", "order1", false)
		if err != nil || found != tc.wantPayment {
			t.Errorf("channel %q, payment %q: found=%t, err=%v", tc.channel, tc.payment, found, err)
		}
	}
}

func TestInternationalGatewayHostIdentity(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	const gateway = "https://σ.example"
	sourceExec(t, f.merchant, `UPDATE payment_channels SET config_json='{"gateway_url":"https://xn--4xa.example","auth_token":"private"}'`)
	sourceExec(t, f.merchant, "UPDATE payments SET pay_url=?", gateway+"/pay")
	if _, found, err := f.source.Lookup(t.Context(), gateway, 1, "trade1", "order1", false); err != nil || !found {
		t.Error("matching internationalized gateway rejected", err)
	}
	sourceExec(t, f.merchant, `UPDATE payment_channels SET config_json='{"gateway_url":"https://ς.example","auth_token":"private"}'`)
	if _, err := f.source.GatewayToken(t.Context(), gateway); err == nil {
		t.Error("different internationalized channel supplied a credential")
	}
}

func TestGatewayIPv6ZoneIdentity(t *testing.T) {
	want, err := parseGatewayOrigin("https://[fe80::1%25en0]")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		url  string
		same bool
	}{
		{"https://[FE80:0:0:0:0:0:0:1%25en0]:443", true},
		{"https://[fe80::1%25EN0]", false},
		{"https://[fe80::1]", false},
	} {
		got, err := parseGatewayOrigin(tc.url)
		if err != nil || (got == want) != tc.same {
			t.Errorf("%s: same=%t, err=%v", tc.url, got == want, err)
		}
	}
}

func TestSQLiteSourceUsesOriginalWAL(t *testing.T) {
	f := newCommerceFixture(t)
	sourceExec(t, f.merchant, "PRAGMA journal_mode=WAL")
	f.add(t, 1)
	sourceExec(t, f.merchant, "PRAGMA wal_checkpoint(TRUNCATE)")
	sourceExec(t, f.merchant, "UPDATE orders SET status='paid' WHERE id=1")
	alias := filepath.Join(t.TempDir(), "merchant.db")
	if err := os.Link(f.path, alias); err != nil {
		t.Fatal(err)
	}
	if s, err := OpenSource(t.Context(), alias); err == nil {
		s.Close()
		t.Error("accepted a hard link without the merchant WAL")
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.path, alias); err != nil {
		t.Fatal(err)
	}
	s, err := OpenSource(t.Context(), alias)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, found, err := s.Lookup(t.Context(), fixtureGateway, 1, "trade1", "order1", false); err != nil || found {
		t.Fatalf("cancellation eligibility after committed status change: %t, %v", found, err)
	}
}

func TestSourceProgressLagAndResumeAcrossLargeTimestampGroup(t *testing.T) {
	f := newCommerceFixture(t)
	// Discover recent orders separately from the historical audit and give each payment the same update time.
	sourceExec(t, f.state, "INSERT INTO discovery(gateway,next_audit) VALUES(?,99999)", fixtureGateway)
	sourceExec(t, f.merchant, `WITH RECURSIVE n(i) AS(SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<401)
 INSERT INTO orders(id,status,canceled_at) SELECT i,'canceled','2026-11-17 15:17:17.123456789+00:00' FROM n`)
	sourceExec(t, f.merchant, `INSERT INTO payments(id,order_id,channel_id,provider_type,status,provider_ref,gateway_order_no,pay_url,updated_at)
 SELECT id,id,1,'bepusdt','expired','trade'||id,'order'||id,'https://pay.example.com/pay','2026-11-17 15:17:17.123456789+00:00' FROM orders`)
	f.discover(t, 1)
	if sourceCount(t, f.state, "SELECT order_id FROM discovery") != recentOrderBatch || sourceCount(t, f.state, "SELECT count(*) FROM cancellations") != discoveryOrderBatch {
		t.Fatal("first page bounds")
	}
	for _, table := range []string{"discovery_health", "anomaly_discovery"} {
		var pending bool
		var oldest float64
		if err := f.state.QueryRow("SELECT pending,oldest_unread_at FROM "+table).Scan(&pending, &oldest); err != nil || !pending || oldest != 1794928637.123456 {
			t.Fatalf("%s pending=%v oldest=%v err=%v", table, pending, oldest, err)
		}
	}
	if err := f.state.Close(); err != nil {
		t.Fatal(err)
	}
	state, err := OpenJournal(context.Background(), f.statePath)
	if err != nil {
		t.Fatal(err)
	}
	f.state = state
	t.Cleanup(func() { state.Close() })
	for cycle := 2; cycle <= 10; cycle++ {
		f.discover(t, float64(cycle))
	}
	if sourceCount(t, state, "SELECT count(*) FROM cancellations") != 401 || sourceCount(t, state, "SELECT count(*) FROM discovery_orders") != 0 || sourceCount(t, state, "SELECT pending FROM anomaly_discovery") != 0 || sourceCount(t, state, "SELECT pending FROM discovery_health") != 0 {
		t.Fatal("incomplete resumed discovery")
	}
}

func TestDiscoveryRechecksLastSecond(t *testing.T) {
	checkDiscoveryLastSecond(t, newCommerceFixture(t))
}

func TestDiscoveryReplaysForwardInterval(t *testing.T) {
	for _, warm := range []bool{false, true} {
		t.Run(fmt.Sprintf("warm=%v", warm), func(t *testing.T) {
			checkDiscoveryForwardInterval(t, newCommerceFixture(t), warm)
		})
	}
}

func checkDiscoveryForwardInterval(t *testing.T, f *commerceFixture, warm bool) {
	t.Helper()
	sourceExec(t, f.state, "INSERT OR IGNORE INTO discovery(gateway) VALUES(?)", fixtureGateway)
	sourceExec(t, f.state, "UPDATE discovery SET next_audit=99999")
	sourceExec(t, f.merchant, `INSERT INTO orders(id,status,canceled_at) VALUES
		(21,'canceled','2026-11-19T12:00:17Z'),(22,'pending_payment',NULL),
		(23,'canceled','2026-11-19T12:00:17Z'),(24,'pending_payment',NULL);
		INSERT INTO payments(id,order_id,channel_id,provider_type,status,provider_ref,gateway_order_no,pay_url,updated_at)
		SELECT id,id,1,'bepusdt','expired',CASE WHEN id=23 THEN NULL ELSE 't'||id END,'o'||id,
			'https://pay.example.com/pay','2026-11-19T12:00:17Z' FROM orders WHERE id BETWEEN 21 AND 24`)
	if warm {
		f.discover(t, 301)
	}
	sourceExec(t, f.merchant, `UPDATE orders SET status='canceled',canceled_at='2026-11-19T12:00:19Z' WHERE id=24;
		UPDATE payments SET updated_at='2026-11-19T12:00:19Z' WHERE id=24`)
	f.discover(t, 302)
	// Commit an order and a separate payment inside the interval just read.
	// Neither will be discovered via the other lane or a scheduled audit.
	sourceExec(t, f.merchant, `UPDATE orders SET status='canceled',canceled_at='2026-11-19T12:00:18Z' WHERE id=22;
		UPDATE payments SET provider_ref='t23',updated_at='2026-11-19T12:00:18Z' WHERE id=23`)
	f.discover(t, 303)
	for _, id := range []int{22, 23} {
		if sourceCount(t, f.state, "SELECT count(*) FROM cancellations WHERE payment_id=?", id) != 1 {
			t.Errorf("missed late commit %d inside the last forward interval", id)
		}
	}
}

func TestBoundaryLagSurvivesNewForwardPage(t *testing.T) {
	f := newCommerceFixture(t)
	const stamp = "2026-11-17T15:17:17Z"
	sourceExec(t, f.state, "INSERT INTO discovery(gateway,canceled_at,order_id,next_audit) VALUES(?,?,201,99999)", fixtureGateway, stamp)
	sourceExec(t, f.state, "INSERT INTO anomaly_discovery(gateway,updated_at,payment_id) VALUES(?,?,201)", fixtureGateway, stamp)
	sourceExec(t, f.merchant, `WITH RECURSIVE n(i) AS(SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<202)
		INSERT INTO orders(id,canceled_at) SELECT i,CASE WHEN i=202 THEN '2026-11-17T15:18:17Z' ELSE ? END FROM n`, stamp)
	sourceExec(t, f.merchant, "INSERT INTO payments(id,order_id,updated_at) SELECT id,id,canceled_at FROM orders")
	f.discover(t, 10)
	for _, table := range []string{"discovery_health", "anomaly_discovery"} {
		if got := stateScalar[float64](t, f.state, "SELECT oldest_unread_at FROM "+table); got != 1794928637 {
			t.Errorf("%s reported newer page as oldest unread: %v", table, got)
		}
	}
}

func TestDiscoveryVerifiesIntermediateSecondsDuringDenseReplay(t *testing.T) {
	f := newCommerceFixture(t)
	sourceExec(t, f.state, "INSERT INTO discovery(gateway,next_audit) VALUES(?,99999)", fixtureGateway)
	sourceExec(t, f.merchant, `WITH RECURSIVE n(i) AS(SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<400)
		INSERT INTO orders(id,status,canceled_at) SELECT i,'canceled','2026-11-17T15:17:17Z' FROM n`)
	f.add(t, 500)
	sourceExec(t, f.merchant, "UPDATE orders SET canceled_at='2026-11-17T15:17:18Z' WHERE id=500")
	sourceExec(t, f.merchant, "UPDATE payments SET updated_at='2026-11-17T15:17:18Z' WHERE id=500")
	sourceExec(t, f.merchant, "INSERT INTO payments(id,order_id,updated_at) SELECT id,id,canceled_at FROM orders WHERE id<=400")
	for i := 1; i <= 3; i++ {
		f.discover(t, float64(i))
	}
	if sourceCount(t, f.state, "SELECT order_id FROM discovery") != 500 ||
		sourceCount(t, f.state, "SELECT count(*) FROM discovery_boundaries WHERE after_id=200") != 2 {
		t.Fatal("expected both boundary passes to trail the forward scan")
	}
	f.add(t, 450)
	f.add(t, 451)
	f.add(t, 600)
	// Separate the two paths. 450 can only be discovered by canceled_at,
	// 451 only by updated_at. The slow audit is not yet due.
	sourceExec(t, f.merchant, `UPDATE orders SET canceled_at='2026-11-17T15:17:18Z' WHERE id=450;
		UPDATE payments SET updated_at='2026-11-17T15:17:18Z' WHERE id=451;
		UPDATE orders SET canceled_at='2026-11-17T15:17:19Z' WHERE id=600;
		UPDATE payments SET updated_at='2026-11-17T15:17:19Z' WHERE id=600`)
	f.discover(t, 4)
	if sourceCount(t, f.state, "SELECT order_id FROM discovery") != 600 ||
		sourceCount(t, f.state, "SELECT payment_id FROM anomaly_discovery") != 600 {
		t.Fatal("a dense second blocked newer updates")
	}
	for i := 5; i <= 12; i++ {
		f.discover(t, float64(i))
	}
	if sourceCount(t, f.state, "SELECT count(*) FROM cancellations WHERE payment_id IN (450,451)") != 2 {
		t.Fatal("skipped the intermediate second while draining the previous one")
	}
	if sourceCount(t, f.state, "SELECT count(*) FROM discovery_seen_orders") != 1 ||
		sourceCount(t, f.state, "SELECT count(*) FROM discovery_orders") != 0 {
		t.Fatal("old order marks or work survived the completed pass")
	}
}

func TestDiscoveryBoundaryResumesAndDrains(t *testing.T) {
	f := newCommerceFixture(t)
	sourceExec(t, f.state, "INSERT INTO discovery(gateway,next_audit) VALUES(?,99999)", fixtureGateway)
	const stamp = "2026-11-17T15:17:17Z"
	sourceExec(t, f.merchant, `WITH RECURSIVE n(i) AS(SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<401)
		INSERT INTO orders(id,status,canceled_at) SELECT 2*i,'canceled',? FROM n`, stamp)
	sourceExec(t, f.merchant, `INSERT INTO payments(id,order_id,channel_id,provider_type,status,provider_ref,gateway_order_no,pay_url,updated_at)
		SELECT id,id,1,'bepusdt','expired','t'||id,'o'||id,'https://pay.example.com/pay',? FROM orders`, stamp)
	for i := 1; i <= 3; i++ {
		f.discover(t, float64(i))
	}
	if sourceCount(t, f.state, "SELECT count(*) FROM discovery_boundaries WHERE after_id=400 AND verified=0") != 2 {
		t.Fatal("dense boundary did not retain both continuations")
	}
	// A smaller ID now appears behind the primary cursors. The next overlap
	// page must find it even if the source advances into another second.
	f.add(t, 401)
	sourceExec(t, f.merchant, "UPDATE orders SET canceled_at=? WHERE id=401", stamp)
	f.add(t, 805)
	sourceExec(t, f.merchant, "UPDATE orders SET canceled_at='2026-11-17T15:17:18Z' WHERE id=805")
	sourceExec(t, f.merchant, "UPDATE payments SET updated_at='2026-11-17T15:17:18Z' WHERE id=805")
	sourceExec(t, f.merchant, `UPDATE payments SET status='success',paid_at='2026-11-17T15:17:17Z',
		exception_code='closed_order_payment_succeeded' WHERE id=402`)
	if err := f.state.Close(); err != nil {
		t.Fatal(err)
	}
	state, err := OpenJournal(t.Context(), f.statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	f.state = state
	sourceExec(t, state, `CREATE TRIGGER fail_boundary BEFORE INSERT ON payment_anomalies
		BEGIN SELECT RAISE(ABORT,'test boundary failure'); END`)
	if err = f.source.Discover(t.Context(), state, fixtureGateway, 4); err == nil || !strings.Contains(err.Error(), "test boundary failure") {
		t.Fatal("expected failed boundary enqueue", err)
	}
	if sourceCount(t, state, "SELECT after_id FROM discovery_boundaries WHERE payments=1") != 400 ||
		sourceCount(t, state, "SELECT payment_id FROM anomaly_discovery") != 802 {
		t.Fatal("failed enqueue advanced a checkpoint")
	}
	sourceExec(t, state, "DROP TRIGGER fail_boundary")
	for i := 5; i <= 14; i++ {
		f.discover(t, float64(i))
	}
	if sourceCount(t, state, "SELECT count(*) FROM cancellations") != 402 ||
		sourceCount(t, state, "SELECT count(*) FROM cancellations WHERE payment_id IN (401,805)") != 2 ||
		sourceCount(t, state, "SELECT count(*) FROM payment_anomalies WHERE payment_id=402") != 1 ||
		sourceCount(t, state, "SELECT count(*) FROM discovery_orders") != 0 ||
		sourceCount(t, state, "SELECT count(*) FROM discovery_seen_orders") != 1 {
		t.Fatal("missed a late row, requeued old orders, or leaked boundary marks")
	}
	if err := resetDiscovery(t.Context(), state, fixtureGateway); err != nil {
		t.Fatal(err)
	}
	if sourceCount(t, state, "SELECT count(*) FROM discovery_boundaries") != 0 ||
		sourceCount(t, state, "SELECT count(*) FROM discovery_seen_orders") != 0 {
		t.Fatal("reset retained boundary state")
	}
}

// Run against both text timestamps and PostgreSQL TIMESTAMPTZ. A late commit
// may sort before the cursor even though the application clock never regressed.
func checkDiscoveryLastSecond(t *testing.T, f *commerceFixture) {
	t.Helper()
	sourceExec(t, f.state, "INSERT OR REPLACE INTO discovery(gateway,next_audit) VALUES(?,99999)", fixtureGateway)
	sourceExec(t, f.merchant, `INSERT INTO orders(id,status,canceled_at) VALUES
		(11,'pending_payment',NULL),(12,'pending_payment',NULL),
		(13,'canceled','2026-11-18T12:00:00Z'),(14,'canceled','2026-11-18T12:00:00Z'),
		(15,'canceled','2026-11-18T12:00:00Z'),(16,'canceled','2026-11-18T12:00:00Z');
		INSERT INTO payments(id,order_id,channel_id,provider_type,status,provider_ref,gateway_order_no,pay_url,updated_at)
		SELECT id,id,1,'bepusdt','expired',CASE WHEN id IN (13,14) THEN NULL ELSE 't'||id END,'o'||id,
			'https://pay.example.com/pay','2026-11-18T12:00:00Z' FROM orders WHERE id BETWEEN 11 AND 16`)
	f.discover(t, 200)
	if got := sourceCount(t, f.state, "SELECT count(*) FROM cancellations WHERE payment_id BETWEEN 11 AND 16"); got != 2 {
		t.Fatal("unexpected initial cancellations", got)
	}
	sourceExec(t, f.merchant, `UPDATE orders SET status='canceled',canceled_at='2026-11-18T12:00:00Z' WHERE id=11;
		UPDATE orders SET status='canceled',canceled_at='2026-11-18T12:00:00.1Z' WHERE id=12;
		UPDATE payments SET provider_ref='t13' WHERE id=13;
		UPDATE payments SET provider_ref='t14',updated_at='2026-11-18T12:00:00.12Z' WHERE id=14;
		UPDATE payments SET status='success',paid_at='2026-11-18T12:00:00Z',
			exception_code='closed_order_payment_succeeded' WHERE id=15`)
	f.discover(t, 205)
	for _, id := range []int{11, 12, 13, 14, 16} {
		if sourceCount(t, f.state, "SELECT count(*) FROM cancellations WHERE payment_id=? AND outcome='queued'", id) != 1 {
			t.Errorf("missed payment %d at the previous cursor boundary", id)
		}
	}
	if sourceCount(t, f.state, "SELECT count(*) FROM payment_anomalies WHERE payment_id=15 AND outcome='queued'") != 1 ||
		sourceCount(t, f.state, "SELECT count(*) FROM cancellations WHERE payment_id=15") != 0 {
		t.Error("late success at the previous cursor boundary was not moved to the anomaly queue")
	}
}

func TestSourceOrderExpansionAndAtomicCheckpoint(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	sourceExec(t, f.state, "INSERT INTO discovery(gateway,next_audit) VALUES(?,99999)", fixtureGateway)
	sourceExec(t, f.merchant, `WITH RECURSIVE n(i) AS(SELECT 2 UNION ALL SELECT i+1 FROM n WHERE i<121)
 INSERT INTO payments(id,order_id,channel_id,provider_type,status,provider_ref,gateway_order_no,pay_url) SELECT i,1,1,'bepusdt','expired','trade'||i,'order'||i,'https://pay.example.com/pay' FROM n`)
	sourceExec(t, f.state, `CREATE TRIGGER fail_fixture BEFORE INSERT ON cancellations BEGIN SELECT RAISE(ABORT,'fixture write failure'); END`)
	if err := f.source.Discover(context.Background(), f.state, fixtureGateway, 1); err == nil {
		t.Fatal("failed enqueue succeeded")
	}
	if sourceCount(t, f.state, "SELECT after_payment_id FROM discovery_orders") != 0 || sourceCount(t, f.state, "SELECT COUNT(*) FROM cancellations") != 0 {
		t.Fatal("failed page advanced")
	}
	sourceExec(t, f.state, "DROP TRIGGER fail_fixture")
	for i, want := range []int{50, 100, 121} {
		f.discover(t, float64(i+1))
		if got := sourceCount(t, f.state, "SELECT count(*) FROM cancellations"); got != want {
			t.Fatalf("got %d, want %d", got, want)
		}
	}
}

func TestSourceCaughtUpWithHundredThousandPayments(t *testing.T) {
	f := newCommerceFixture(t)
	const n = 100_000
	const stamp = "2026-11-17"
	const numbers = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?) "
	sourceExec(t, f.merchant, numbers+"INSERT INTO orders(id,status,canceled_at) SELECT i,'canceled',? FROM n", n, stamp)
	sourceExec(t, f.merchant, `INSERT INTO payments(id,order_id,channel_id,provider_type,status,provider_ref,gateway_order_no,pay_url,updated_at)
 SELECT id,id,1,'bepusdt','expired','t'||id,'o'||id,'https://pay.example.com/pay',? FROM orders`, stamp)
	sourceExec(t, f.state, numbers+`INSERT INTO cancellations(gateway,payment_id,trade_id,order_id,outcome,attempts,next_at,updated_at)
 SELECT ?,i,'t'||i,'o'||i,'closed',1,0,0 FROM n`, n, fixtureGateway)
	sourceExec(t, f.state, "INSERT INTO discovery(gateway,canceled_at,order_id,max_payment_id) VALUES(?,?,?,?)", fixtureGateway, stamp, n, n)
	sourceExec(t, f.state, "INSERT INTO anomaly_discovery(gateway,updated_at,payment_id,max_payment_id) VALUES(?,?,?,?)", fixtureGateway, stamp, n, n)
	// The slow audit may revisit one page of completed payments.
	sourceExec(t, f.state, `CREATE TRIGGER page_bound BEFORE INSERT ON cancellations WHEN NEW.payment_id>500 BEGIN SELECT RAISE(ABORT,'audit exceeded page'); END`)
	f.discover(t, 10)
	if sourceCount(t, f.state, "SELECT audit_payment_id FROM discovery") != auditPaymentBatch ||
		sourceCount(t, f.state, "SELECT COUNT(*) FROM discovery_orders") != 0 ||
		sourceCount(t, f.state, "SELECT COUNT(*) FROM cancellations WHERE outcome='queued'") != 0 ||
		sourceCount(t, f.state, "SELECT pending FROM anomaly_discovery") != 0 {
		t.Fatal("caught-up journals should advance only the bounded historical audit")
	}
}

func TestSourceRestoreAndBackdatedAudit(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 100)
	f.discover(t, 10)
	sourceExec(t, f.merchant, "DELETE FROM payments")
	sourceExec(t, f.merchant, "DELETE FROM orders")
	f.add(t, 1)
	sourceExec(t, f.merchant, "UPDATE orders SET canceled_at='2020-01-01'")
	f.discover(t, 15)
	if sourceCount(t, f.state, "SELECT max_payment_id FROM discovery") != 1 || sourceCount(t, f.state, "SELECT COUNT(*) FROM cancellations WHERE payment_id=1") != 1 {
		t.Fatal("source restore did not rewind")
	}
	f.add(t, 2)
	sourceExec(t, f.merchant, "UPDATE orders SET canceled_at='2010-01-01' WHERE id=2")
	f.discover(t, 16)
	if sourceCount(t, f.state, "SELECT COUNT(*) FROM cancellations WHERE payment_id=2") != 0 {
		t.Fatal("audit ignored due time")
	}
	f.discover(t, 46)
	if sourceCount(t, f.state, "SELECT COUNT(*) FROM cancellations WHERE payment_id=2") != 1 {
		t.Fatal("backdated cancellation not revisited")
	}
	sourceExec(t, f.merchant, `UPDATE payments SET status='success',exception_code='closed_order_payment_succeeded',paid_at='2026-11-17 10:00:00',updated_at='2026-11-17 10:01:00' WHERE id=1`)
	f.discover(t, 47)
	if sourceCount(t, f.state, "SELECT COUNT(*) FROM payment_anomalies") != 1 {
		t.Fatal("late success on old payment was missed")
	}
}

func TestSourceReplayPaginatesAndKeepsCurrentReceipt(t *testing.T) {
	f := newCommerceFixture(t)
	ctx := context.Background()
	g := strings.Repeat("a", 32)
	sourceExec(t, f.merchant, `WITH RECURSIVE n(i) AS(SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<501) INSERT INTO orders(id,status,canceled_at) SELECT i,'canceled','2026-11-17' FROM n`)
	sourceExec(t, f.merchant, `INSERT INTO payments(id,order_id,channel_id,provider_type,status,provider_ref,gateway_order_no,pay_url) SELECT id,id,1,'bepusdt','expired','t'||id,'o'||id,'https://pay.example.com/pay' FROM orders`)
	sourceExec(t, f.state, "INSERT INTO gateway_epochs(gateway,generation) VALUES(?,?)", fixtureGateway, g)
	sourceExec(t, f.state, "INSERT INTO cancellations(gateway,payment_id,trade_id,order_id,outcome,attempts,next_at,updated_at) VALUES(?,1,'t1','o1','closed',1,0,0)", fixtureGateway)
	sourceExec(t, f.state, "INSERT INTO epoch_receipts VALUES(?,1,'t1','o1',?,'closed',0)", fixtureGateway, g)
	if err := f.source.ReplayGeneration(ctx, f.state, fixtureGateway, 10); err != nil {
		t.Fatal(err)
	}
	if sourceCount(t, f.state, "SELECT scanned FROM gateway_epochs") != 0 || sourceCount(t, f.state, "SELECT COUNT(*) FROM cancellations WHERE outcome='queued'") != 499 {
		t.Fatal("first replay page/receipt")
	}
	if err := f.source.ReplayGeneration(ctx, f.state, fixtureGateway, 11); err != nil {
		t.Fatal(err)
	}
	if sourceCount(t, f.state, "SELECT scanned FROM gateway_epochs") != 1 || sourceCount(t, f.state, "SELECT COUNT(*) FROM cancellations WHERE outcome='queued'") != 500 {
		t.Fatal("second replay page")
	}
}

func TestSourceTimestampEncodings(t *testing.T) {
	for _, val := range []string{"2026-11-17T15:17:17.1Z", "2026-11-17 15:17:17.100000000z", "2026-11-17 15:17:17.10+00", "2026-11-17 16:17:17.1000+0100", "2026-11-17 15:17:17.1"} {
		ts, _, ok := sourceTime(val)
		if !ok || ts.UnixMilli() != 1794928637100 {
			t.Fatalf("%s %v", val, ts)
		}
	}
	tests := map[string]string{"2026-11-17 15:17:17.1+00": "2026-11-17 15:17:17.100000+00:00", "2026-11-17 15:17:17.1": "2026-11-17 15:17:17.100000", "2026-11-17 15:17:17+02": "2026-11-17 15:17:17+02:00", "2026-11-17": "2026-11-17"}
	for value, want := range tests {
		if got := postgresPaidAt(value); got != want {
			t.Fatalf("%s -> %s, want %s", value, got, want)
		}
	}
	if _, _, ok := sourceTime("invalid"); ok {
		t.Fatal("invalid timestamp accepted")
	}
	day, _, _ := sourceTime("2026-11-17")
	if day.Location() != time.UTC {
		t.Fatal("naive date not UTC")
	}
}

func TestDiscoveryResumesWithinEmptySQLiteTimestamps(t *testing.T) {
	f := newCommerceFixture(t)
	sourceExec(t, f.merchant, `INSERT INTO orders(id,canceled_at) VALUES(1,''),(2,''),(3,'2026-01-01');
 INSERT INTO payments(id,updated_at) VALUES(1,''),(2,''),(3,'2026-01-01')`)
	for _, anomaly := range []bool{false, true} {
		var after sourceCursor
		for id := int64(1); id <= 3; id++ {
			page, unread, err := f.source.cursorPage(t.Context(), anomaly, after, 1)
			if err != nil || len(page) != 1 || page[0].id != id || (unread != nil) != (id < 3) {
				t.Fatalf("anomaly=%t, after=%+v: page=%v unread=%v err=%v", anomaly, after, page, unread, err)
			}
			after = page[0]
		}
	}
}

func TestUpdatedPaymentCompletesCancellationAfterOrderWasScanned(t *testing.T) {
	f := newCommerceFixture(t)
	f.add(t, 1)
	// The merchant canceled the order while it was still waiting for the
	// gateway to return its trade ID and checkout URL.
	sourceExec(t, f.merchant, "UPDATE payments SET provider_ref=NULL,pay_url=NULL,updated_at='2026-01-01'")
	f.discover(t, 10)
	if sourceCount(t, f.state, "SELECT count(*) FROM cancellations") != 0 {
		t.Fatal("queued an incomplete payment")
	}
	sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='trade1',pay_url='https://pay.example.com/pay/T',updated_at='2026-01-01 00:00:01'")
	sourceExec(t, f.state, "CREATE TRIGGER fail_updated BEFORE INSERT ON cancellations BEGIN SELECT RAISE(ABORT,'test enqueue failure'); END")
	if err := f.source.Discover(t.Context(), f.state, fixtureGateway, 15); err == nil {
		t.Fatal("updated payment was skipped before the next historical audit")
	}
	if got := stateScalar[string](t, f.state, "SELECT updated_at FROM anomaly_discovery"); got != "2026-01-01" {
		t.Fatalf("payment cursor advanced after failed enqueue: %q", got)
	}
	sourceExec(t, f.state, "DROP TRIGGER fail_updated")
	f.discover(t, 16)
	if sourceCount(t, f.state, "SELECT count(*) FROM cancellations WHERE outcome='queued' AND trade_id='trade1'") != 1 {
		t.Fatal("completed cancellation was not queued on the next pass")
	}
}

func TestSourceIdentityRewriteKeepsOneActivePaymentLane(t *testing.T) {
	for _, anomaly := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancellation", true: "anomaly"}[anomaly], func(t *testing.T) {
			f := newCommerceFixture(t)
			f.add(t, 1)
			if anomaly {
				sourceExec(t, f.merchant, "UPDATE payments SET status='success',paid_at='2026-01-01',exception_code='closed_order_payment_succeeded',updated_at='2026-01-02'")
			}
			f.discover(t, 10)
			table := "cancellations"
			if anomaly {
				table = "payment_anomalies"
			}
			sourceExec(t, f.state, "UPDATE "+table+" SET outcome='paid_conflict'")
			sourceExec(t, f.merchant, "UPDATE payments SET provider_ref='new-trade',gateway_order_no='new-order',updated_at='2026-01-03'")
			f.discover(t, 50)
			if sourceCount(t, f.state, "SELECT count(*) FROM "+table) != 1 ||
				sourceCount(t, f.state, "SELECT count(*) FROM "+table+" WHERE trade_id='new-trade' AND order_id='new-order' AND outcome='paid_conflict'") != 1 ||
				sourceCount(t, f.state, "SELECT count(*) FROM superseded_tasks WHERE payment_id=1 AND kind=? AND outcome='paid_conflict'", map[bool]string{false: "cancellation", true: "anomaly"}[anomaly]) != 1 {
				t.Fatal("identity rewrite left a stale active lane or lost its audit")
			}
		})
	}
}
