package cancelsync

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// A disposable, loopback PostgreSQL database can run the same contract as SQLite.
func TestPostgresSourceContract(t *testing.T) {
	dsn := os.Getenv("LITEPAY_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set LITEPAY_TEST_POSTGRES_DSN for a local PostgreSQL integration test")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgresql" && u.Scheme != "postgres") || !net.ParseIP(u.Hostname()).IsLoopback() {
		t.Fatal("a loopback PostgreSQL test URL is required")
	}
	for k := range u.Query() {
		if k != "sslmode" {
			t.Fatal("unexpected test connection option")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal("could not open local PostgreSQL test connection")
	}
	defer admin.Close()
	schema := "litepay_cancel_test_" + strings.ToLower(rand.Text())
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := admin.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	q := u.Query()
	q.Set("search_path", schema)
	q.Set("TimeZone", "UTC")
	u.RawQuery = q.Encode()
	merchant, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal("test merchant connection failed")
	}
	defer merchant.Close()
	sourceExec(t, merchant, strings.NewReplacer("config_json TEXT", "config_json JSONB", "TIMESTAMP", "TIMESTAMPTZ").Replace(commerceSchema))
	sourceExec(t, merchant, `INSERT INTO orders(id,status,canceled_at) VALUES(1,'canceled','2026-11-17 15:17:17.1Z'),(2,'canceled','2026-11-17 15:17:17.1Z'),(3,'canceled','2026-11-17 15:17:17.1Z');
INSERT INTO payments(id,order_id,channel_id,provider_type,status,paid_at,provider_ref,gateway_order_no,pay_url,exception_code,updated_at) VALUES
 (1,1,1,'bepusdt','expired',NULL,'trade1','order1','https://pay.example.com/pay',NULL,'2026-11-17 15:17:17.1Z'),
 (2,2,1,'bepusdt','success','2026-11-17 15:17:17.1Z','trade2','order2','https://pay.example.com/pay','closed_order_payment_succeeded','2026-11-17 15:17:17.1Z'),
 (3,3,1,'bepusdt','expired',NULL,NULL,NULL,NULL,NULL,NULL)`)
	q.Set("default_transaction_read_only", "off")
	q.Set("Default_Transaction_Read_Only", "off")
	q.Del("search_path")
	q.Set("options", "-c search_path="+schema+" -c default_transaction_read_only=off")
	q.Set("transaction_read_only", "off")
	u.RawQuery = q.Encode()
	source, err := OpenSource(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	if source.Kind() != "postgresql" {
		t.Fatal("source kind")
	}
	var mode string
	if err = source.db.QueryRowContext(ctx, "SHOW transaction_read_only").Scan(&mode); err != nil || mode != "on" {
		t.Fatalf("source read-only mode %q: %v", mode, err)
	}
	if _, err = source.db.ExecContext(ctx, "UPDATE orders SET status='paid'"); err == nil {
		t.Fatal("source permits writes")
	}
	for i := 1; i <= 2; i++ {
		trade, order := "trade1", "order1"
		if i == 2 {
			trade, order = "trade2", "order2"
		}
		if token, found, err := source.Lookup(ctx, fixtureGateway, int64(i), trade, order, i == 2); err != nil || !found || token != "private" {
			t.Fatalf("typed SQL lookup %d found=%t err=%v", i, found, err)
		}
	}
	if token, err := source.GatewayToken(ctx, fixtureGateway); err != nil || token != "private" {
		t.Fatal("jsonb merchant token", err)
	}
	// Resume at the timestamp format written by psycopg/Python before the migration.
	page, unread, err := source.cursorPage(ctx, false, sourceCursor{"2026-11-17 15:17:17.100000+00:00", 1}, 1)
	if err != nil || len(page) != 1 || page[0].id != 2 || unread == nil || unread.id != 3 {
		t.Fatalf("old PG cursor: %v %v %v", page, unread, err)
	}
	state, err := OpenJournal(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	if err = source.Discover(ctx, state, fixtureGateway, 100); err != nil {
		t.Fatal(err)
	}
	if sourceCount(t, state, "SELECT count(*) FROM cancellations") != 1 || sourceCount(t, state, "SELECT count(*) FROM payment_anomalies WHERE paid_at='2026-11-17 15:17:17.100000+00:00'") != 1 {
		t.Fatal("discovery or legacy anomaly identity mismatch")
	}
	// The ordinary payment becomes complete at the same timestamp as the
	// previous anomaly. The ID tie-breaker must pick it up before the next audit.
	sourceExec(t, merchant, `UPDATE payments SET provider_ref='trade3', gateway_order_no='order3',
		pay_url='https://pay.example.com/pay', updated_at='2026-11-17 15:17:17.1Z' WHERE id=3`)
	if err := source.Discover(ctx, state, fixtureGateway, 105); err != nil {
		t.Fatal(err)
	}
	if sourceCount(t, state, "SELECT count(*) FROM cancellations WHERE payment_id=3 AND trade_id='trade3' AND outcome='queued'") != 1 {
		t.Fatal("late gateway identifiers not picked up by PostgreSQL update cursor")
	}

	runner, gateway := newBridge(t, &commerceFixture{source: source, state: state})
	gateway.now = 110
	gateway.onCall = func(path string, body map[string]any) {
		if path == "cancel-transaction" && body["trade_id"] == "trade1" {
			gateway.onCall = nil
			sourceExec(t, merchant, `UPDATE payments SET status='success',paid_at='2026-11-17 15:18:00Z',
				exception_code='closed_order_payment_succeeded',updated_at='2026-11-17 15:18:00Z' WHERE id=1`)
		}
	}
	expectCycle(t, runner, true, false)
	if sourceCount(t, state, "SELECT count(*) FROM payment_anomalies WHERE outcome='awaiting_funds'") != 2 || gateway.reports[0]["pending"] != "2" {
		t.Fatal("PostgreSQL receipt posted during cancellation was missing from the same heartbeat")
	}
	checkDiscoveryLastSecond(t, &commerceFixture{merchant: merchant, source: source, state: state})
	checkDiscoveryForwardInterval(t, &commerceFixture{merchant: merchant, source: source, state: state}, true)
}
