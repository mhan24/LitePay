package cancelsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	_ "github.com/glebarez/go-sqlite"
	_ "github.com/lib/pq"
	"litepay/internal/httpx"
	"litepay/internal/sqlitefile"
)

// Source is the read-only merchant database. Retry and discovery state belong to a separate SQLite database.
type Source struct {
	db       *sql.DB
	postgres bool
	onQuery  func()
}

func isPostgresURL(database string) bool {
	return strings.HasPrefix(database, "postgres://") || strings.HasPrefix(database, "postgresql://")
}

func OpenSource(ctx context.Context, database string) (*Source, error) {
	postgres := isPostgresURL(database)
	driver, dsn := "sqlite", ""
	if postgres {
		u, err := url.Parse(database)
		if err != nil {
			return nil, errors.New("invalid PostgreSQL source URL")
		}
		query, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			return nil, errors.New("invalid PostgreSQL connection options")
		}
		// PostgreSQL applies startup parameters after options and matches GUC
		// names case-insensitively. Keep one authoritative read-only setting.
		for key := range query {
			if strings.EqualFold(key, "default_transaction_read_only") {
				query.Del(key)
			}
		}
		query.Set("connect_timeout", "5")
		query.Set("default_transaction_read_only", "on")
		u.RawQuery = query.Encode()
		driver, dsn = "postgres", u.String()
	} else {
		if strings.TrimSpace(database) == "" {
			return nil, errors.New("missing SQLite source path")
		}
		path, err := resolveFile(database)
		if err != nil {
			return nil, err
		}
		if err := sqlitefile.CheckLive(path); err != nil {
			return nil, err
		}
		u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}
		dsn = u.String()
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, errors.New("could not open merchant database")
	}
	db.SetMaxOpenConns(1)
	if err = db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, errors.New("could not connect to read-only merchant database")
	}
	return &Source{db: db, postgres: postgres}, nil
}

func (s *Source) Kind() string {
	if s.postgres {
		return "postgresql"
	}
	return "sqlite"
}
func (s *Source) Close() error { return s.db.Close() }

// All templates passed to this helper are SQL constants with '?' parameter markers.
func (s *Source) query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if s.onQuery != nil {
		s.onQuery()
	}
	if s.postgres {
		n := 0
		var b strings.Builder
		for _, c := range query {
			if c == '?' {
				n++
				b.WriteByte('$')
				b.WriteString(strconv.Itoa(n))
			} else {
				b.WriteRune(c)
			}
		}
		query = b.String()
	}
	return s.db.QueryContext(ctx, query, args...)
}

type gatewayOrigin struct{ scheme, host, port string }

func (o gatewayOrigin) String() string {
	host := o.host
	if o.port != "" {
		host = net.JoinHostPort(host, o.port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return (&url.URL{Scheme: o.scheme, Host: host}).String()
}

func originOf(u *url.URL) gatewayOrigin {
	if u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return gatewayOrigin{}
	}
	host := httpx.CanonicalHostname(u.Hostname())
	if host == "" || strings.HasPrefix(u.Host, "[") != strings.Contains(host, ":") {
		return gatewayOrigin{}
	}
	port, ok := httpx.NonDefaultPort(u)
	if !ok {
		return gatewayOrigin{}
	}
	return gatewayOrigin{u.Scheme, host, port}
}

func parseGatewayOrigin(raw string) (gatewayOrigin, error) {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err == nil && u.Path == "" && !strings.ContainsAny(raw, "?#") {
		if origin := originOf(u); origin.host != "" {
			return origin, nil
		}
	}
	return gatewayOrigin{}, errors.New("invalid gateway URL")
}

func channelToken(raw sql.NullString, gateway gatewayOrigin) string {
	// Only exact merchant config keys identify a channel; JSON struct decoding
	// would also accept differently cased keys.
	var fields map[string]json.RawMessage
	var endpoint, token string
	if !raw.Valid || json.Unmarshal([]byte(raw.String), &fields) != nil ||
		json.Unmarshal(fields["gateway_url"], &endpoint) != nil ||
		json.Unmarshal(fields["auth_token"], &token) != nil || strings.TrimSpace(token) == "" {
		return ""
	}
	origin, err := parseGatewayOrigin(endpoint)
	if err != nil || origin != gateway {
		return ""
	}
	return token
}

func (s *Source) GatewayToken(ctx context.Context, gateway string) (string, error) {
	origin, err := parseGatewayOrigin(gateway)
	if err != nil {
		return "", err
	}
	rows, err := s.query(ctx, "SELECT config_json FROM payment_channels WHERE provider_type='bepusdt'")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var token string
	for rows.Next() {
		var raw sql.NullString
		if err := rows.Scan(&raw); err != nil {
			return "", err
		}
		next := channelToken(raw, origin)
		if next == "" {
			continue
		}
		if token != "" && token != next {
			return "", errors.New("one consistent gateway token is required for signed reports")
		}
		token = next
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if token == "" {
		return "", errors.New("one consistent gateway token is required for signed reports")
	}
	return token, nil
}

type sourcePayment struct {
	id, merchantOrderID int64
	trade, order, token string
	code, paidAt        string
}

// Read only canceled unpaid orders. Ordinary cancellation and late successful payment are disjoint.
func (s *Source) payments(ctx context.Context, gateway string, ids []int64, anomaly bool) ([]sourcePayment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	const sourceJoin = " FROM payments p JOIN orders o ON o.id=p.order_id JOIN payment_channels c ON c.id=p.channel_id WHERE o.status='canceled' AND o.paid_at IS NULL AND o.canceled_at IS NOT NULL AND o.deleted_at IS NULL AND p.provider_type='bepusdt' AND c.provider_type='bepusdt' AND p.deleted_at IS NULL AND "
	cols := "SELECT p.id,p.order_id,p.provider_ref,p.gateway_order_no,p.pay_url,c.config_json"
	filter := "p.status IN ('pending','expired','failed') AND p.paid_at IS NULL"
	if anomaly {
		cols += ",p.exception_code,CAST(p.paid_at AS TEXT)"
		filter = "p.status='success' AND p.paid_at IS NOT NULL AND p.exception_code IN ('closed_order_payment_succeeded','superseded_payment_succeeded','duplicate_payment_succeeded','underpaid_payment_succeeded')"
	}
	origin, err := parseGatewayOrigin(gateway)
	if err != nil {
		return nil, err
	}
	args := make([]any, len(ids))
	for i, n := range ids {
		args[i] = n
	}
	rows, err := s.query(ctx, cols+sourceJoin+filter+" AND p.id IN ("+strings.TrimRight(strings.Repeat("?,", len(ids)), ",")+") ORDER BY p.id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []sourcePayment
	for rows.Next() {
		var p sourcePayment
		var trade, order any
		var payURL, channel sql.NullString
		dest := []any{&p.id, &p.merchantOrderID, &trade, &order, &payURL, &channel}
		if anomaly {
			dest = append(dest, &p.code, &p.paidAt)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		p.token = channelToken(channel, origin)
		p.trade, _ = trade.(string)
		p.order, _ = order.(string)
		if p.token == "" || strings.TrimSpace(p.trade) == "" || strings.TrimSpace(p.order) == "" {
			continue
		}
		target, err := url.Parse(payURL.String)
		if err != nil || originOf(target) != origin {
			continue
		}
		if anomaly && s.postgres {
			p.paidAt = postgresPaidAt(p.paidAt)
		}
		result = append(result, p)
	}
	return result, rows.Err()
}

// Legacy psycopg journals store Python's str(datetime), including six digits for a
// nonzero fractional second and a colon in timezone offsets.
func postgresPaidAt(value string) string {
	t, zone, ok := sourceTime(value)
	if !ok || len(value) <= 10 {
		return value
	}
	out := t.Format("2006-01-02 15:04:05")
	if t.Nanosecond() != 0 {
		out += fmt.Sprintf(".%06d", t.Nanosecond()/1000)
	}
	if zone {
		out += t.Format("-07:00")
	}
	return out
}

func sourceTime(value string) (time.Time, bool, bool) {
	v := strings.TrimSpace(value)
	if len(v) > 10 && v[10] == ' ' {
		v = v[:10] + "T" + v[11:]
	}
	if strings.HasSuffix(v, "z") {
		v = v[:len(v)-1] + "Z"
	}
	if len(v) > 10 {
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05-0700", "2006-01-02T15:04:05-07"} {
			if t, err := time.Parse(layout, v); err == nil {
				return t, true, true
			}
		}
	}
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t, false, true
		}
	}
	return time.Time{}, false, false
}

func (s *Source) Lookup(ctx context.Context, gateway string, paymentID int64, tradeID, orderID string, anomaly bool) (string, bool, error) {
	p, found, err := s.lookupPayment(ctx, gateway, paymentID, tradeID, orderID, anomaly)
	return p.token, found, err
}

func (s *Source) lookupPayment(ctx context.Context, gateway string, paymentID int64, tradeID, orderID string, anomaly bool) (sourcePayment, bool, error) {
	ps, err := s.payments(ctx, gateway, []int64{paymentID}, anomaly)
	if err != nil {
		return sourcePayment{}, false, err
	}
	for _, p := range ps {
		if p.trade == tradeID && p.order == orderID {
			return p, true, nil
		}
	}
	return sourcePayment{}, false, nil
}

func (s *Source) lookupPaymentID(ctx context.Context, gateway string, paymentID int64, anomaly bool) (sourcePayment, bool, error) {
	ps, err := s.payments(ctx, gateway, []int64{paymentID}, anomaly)
	if err != nil {
		return sourcePayment{}, false, err
	}
	if len(ps) != 1 {
		return sourcePayment{}, false, nil
	}
	return ps[0], true, nil
}

func (s *Source) ids(ctx context.Context, query string, args ...any) ([]int64, error) {
	rows, err := s.query(ctx, query, args...)
	return queryAll(rows, err, func(r *sql.Rows, n *int64) error { return r.Scan(n) })
}
