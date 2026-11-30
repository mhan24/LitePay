package paymentdb

// Each statement counts payment records violating a schema invariant. The
// version range is inclusive; a zero upper bound includes the latest schema.
var invariants = []struct {
	min, max int
	query    string
}{
	{8, 0, `SELECT count(*) FROM orders WHERE (status IN ('PENDING','READY','PAID','EXPIRED','CANCELED')) IS NOT TRUE`},
	{8, 0, `SELECT count(*) FROM transactions WHERE (state IN ('confirmed','pending','ambiguous','rejected')) IS NOT TRUE`},
	{8, 0, `SELECT count(*) FROM orders o WHERE o.status='PAID' AND ((SELECT count(*) FROM transactions t WHERE t.order_id=o.id AND t.state='confirmed')<>1 OR (SELECT count(*) FROM callbacks c WHERE c.order_id=o.id)<>1)`},
	{8, 0, `SELECT count(*) FROM transactions t WHERE t.order_id IS NOT NULL AND NOT EXISTS (
    SELECT 1 FROM orders o WHERE o.id=t.order_id AND o.status='PAID' AND t.state='confirmed'
    AND t.event_id<>'' AND t.receiver<>'' AND typeof(t.units)='integer' AND t.units>0 AND t.provider=o.provider
    AND typeof(o.pay_units)='integer'
    AND t.receiver=o.receiver AND t.currency=o.currency AND t.units=o.pay_units
    AND litepay_instant(t.occurred_at) BETWEEN litepay_instant(o.selected_at) AND litepay_instant(o.expires_at))`},
	{8, 0, `SELECT count(*) FROM callbacks c LEFT JOIN orders o ON o.id=c.order_id WHERE o.status IS NOT 'PAID'`},
	{8, 9, `SELECT count(*) FROM slots s WHERE s.order_id IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM orders o WHERE o.id=s.order_id AND o.status='READY' AND s.provider=o.provider AND s.currency=o.currency
        AND typeof(s.units)='integer' AND typeof(o.pay_units)='integer' AND s.units>0 AND s.units=o.pay_units)`},
	{9, 0, `SELECT count(*) FROM confirmation_tasks q LEFT JOIN transactions t ON t.provider=q.provider AND t.event_id=q.event_id
        WHERE t.event_id IS NULL OR (q.state IN ('pending','resolved','manual_review')) IS NOT TRUE OR litepay_instant(q.deadline) IS NULL
        OR (q.order_id IS NOT NULL AND NOT EXISTS(SELECT 1 FROM orders o WHERE o.id=q.order_id))
        OR (q.state='pending' AND t.state='pending' AND (litepay_instant(q.occurred_at)=litepay_instant(t.occurred_at)) IS NOT TRUE)`},
	{9, 0, `SELECT count(*) FROM ton_scan_checkpoints WHERE active=1 AND ((receiver<>'') IS NOT TRUE OR (litepay_instant("from")<=litepay_instant("to")) IS NOT TRUE OR (pages>0 AND (lt<>'' AND hash<>'') IS NOT TRUE))`},
	{9, 0, `SELECT count(*) FROM callbacks WHERE typeof(attempt_base)<>'integer' OR typeof(attempts)<>'integer'
        OR typeof(attempt_limit)<>'integer' OR attempt_limit<0 OR typeof(recoveries)<>'integer' OR attempt_base<0 OR attempts<attempt_base OR recoveries<0`},
	{10, 0, `SELECT count(*) FROM slots s LEFT JOIN orders o ON o.id=s.order_id WHERE s.order_id IS NOT NULL AND (o.status IS NOT 'READY' OR typeof(s.units)<>'integer' OR NOT EXISTS (SELECT 1 FROM payment_attempts a WHERE a.order_id=o.id AND a.provider=s.provider AND a.currency=s.currency AND a.units=s.units))`},
	{10, 0, `SELECT count(*) FROM orders o LEFT JOIN signing_keys k ON k.id=o.signing_key_id WHERE o.signing_key_id<>0 AND k.id IS NULL`},
	{10, 0, `SELECT count(*) FROM callbacks c JOIN orders o ON o.id=c.order_id LEFT JOIN signing_keys k ON k.id=c.signing_key_id WHERE c.signing_key_id IS NOT o.signing_key_id OR (c.signing_key_id<>0 AND k.id IS NULL)`},
	{10, 0, `SELECT count(*) FROM payment_attempts a LEFT JOIN orders o ON o.id=a.order_id WHERE o.id IS NULL OR typeof(a.units)<>'integer' OR (litepay_instant(a.selected_at)<=litepay_instant(a.expires_at) AND litepay_instant(a.expires_at)<=litepay_instant(a.settle_until) AND a.units>0) IS NOT TRUE`},
	{10, 0, `SELECT count(*) FROM transactions t LEFT JOIN payment_attempts a ON a.id=t.attempt_id WHERE t.attempt_id IS NOT NULL AND (a.id IS NULL OR (t.order_id IS NOT NULL AND a.order_id IS NOT t.order_id) OR a.provider IS NOT t.provider OR a.receiver IS NOT t.receiver OR a.currency IS NOT t.currency OR a.units IS NOT t.units OR (litepay_instant(t.occurred_at) BETWEEN litepay_instant(a.selected_at) AND litepay_instant(a.expires_at)) IS NOT TRUE)`},
	{10, 0, `SELECT count(*) FROM payment_recoveries r WHERE NOT has_text(r.operator)
        OR NOT has_text(r.reason) OR NOT EXISTS (
        SELECT 1 FROM transactions t WHERE t.provider=r.provider AND t.event_id=r.event_id
        AND t.order_id=r.order_id AND t.attempt_id=r.attempt_id AND t.reason='manual_reconciled')`},
	{10, 0, `SELECT count(*) FROM transactions t WHERE t.reason='manual_reconciled' AND
        (SELECT count(*) FROM payment_recoveries r WHERE r.order_id=t.order_id
        AND r.provider=t.provider AND r.event_id=t.event_id AND r.attempt_id=t.attempt_id)<>1`},
	{10, 0, `SELECT count(*) FROM historical_scans h LEFT JOIN payment_attempts a ON a.id=h.attempt_id
        WHERE a.id IS NULL OR a.order_id IS NOT h.order_id OR (litepay_instant(h.cursor) BETWEEN litepay_instant(h."from") AND litepay_instant(h."to")) IS NOT TRUE
        OR (h.state IN ('pending','completed','blocked','superseded')) IS NOT TRUE
        OR (h.state='completed' AND litepay_instant(h.cursor)<>litepay_instant(h."to")) OR NOT has_text(h.reason) OR NOT has_text(h.operator)`},
	{11, 0, `SELECT count(*) FROM orders WHERE typeof(selection_changes)<>'integer' OR selection_changes<0
        OR (status='READY' AND (litepay_instant(next_expiry_check_at)>=litepay_instant('0002-01-01')) IS NOT TRUE)`},
	{11, 0, `SELECT count(*) FROM callbacks
        WHERE (state IN ('queued','sending','in_flight','delivered','exhausted','merchant_review','canceled_refunded')) IS NOT TRUE
        OR (delivered_at IS NOT NULL AND NOT litepay_valid_instant(delivered_at))
        OR (state='delivered' AND delivered_at IS NULL)
        OR (delivered_at IS NULL AND state IN ('queued','sending','in_flight') AND NOT litepay_valid_instant(next_at))
        OR (state='in_flight' AND NOT litepay_valid_instant(lease_until)) OR (state IN ('merchant_review','canceled_refunded') AND delivered_at IS NOT NULL)
        OR (state='canceled_refunded' AND (SELECT user_version FROM pragma_user_version)<16)`},
	{12, 0, `SELECT count(*) FROM historical_scans WHERE typeof(chunk_millis)<>'integer' OR chunk_millis<1
        OR typeof(priority)<>'integer' OR priority NOT BETWEEN 0 AND 2`},
	{12, 0, `SELECT count(*) FROM historical_scans h WHERE h.automatic=1 AND h.state IN ('pending','completed')
        AND NOT EXISTS(SELECT 1 FROM payment_attempts a WHERE a.id=h.attempt_id AND a.order_id=h.order_id
        AND a.provider=h.provider AND a.receiver=h.receiver)`},
	{12, 0, `SELECT count(*) FROM historical_scans WHERE automatic=1 AND state='completed'
        AND litepay_instant(required_after)>litepay_instant('0002-01-01') AND (litepay_instant(coverage_after) BETWEEN litepay_instant(required_after) AND litepay_instant(created_at)) IS NOT TRUE`},
	{12, 0, `SELECT count(*) FROM history_coverages c WHERE NOT EXISTS (
        SELECT 1 FROM historical_scans h JOIN payment_attempts a ON a.id=h.attempt_id AND a.order_id=h.order_id
        AND a.provider=h.provider AND a.receiver=h.receiver WHERE h.id=c.scan_id AND h.automatic=1
        AND c.provider=h.provider AND c.receiver=h.receiver AND litepay_instant(c.observed_at)=litepay_instant(h.created_at)
        AND litepay_instant(h."from")<=litepay_instant(c."from") AND litepay_instant(c."from")<litepay_instant(c."to") AND litepay_instant(c."to")<=litepay_instant(h.cursor))`},
	{12, 0, `SELECT count(*) FROM integration_healths WHERE name IS NOT 'dujiao_cancel_sync'
        OR typeof(pending)<>'integer' OR pending<0 OR typeof(failures)<>'integer' OR failures<0
        OR typeof(conflicts)<>'integer' OR conflicts<0 OR typeof(reported_at)<>'integer' OR reported_at<0`},
	{13, 0, `SELECT count(*) FROM scan_cursors WHERE typeof(historical_turn)<>'integer' OR historical_turn NOT BETWEEN 0 AND 7`},
	{14, 0, `SELECT (count(*) <> 1) FROM gateway_recoveries WHERE id=1`},
	{14, 0, `SELECT count(*) FROM gateway_recoveries WHERE id<>1 OR length(COALESCE(generation,''))<>32 OR generation GLOB '*[^0-9a-f]*' OR (acknowledged IN (0,1)) IS NOT TRUE`},
	{14, 0, `SELECT count(*) FROM integration_healths WHERE typeof(missing)<>'integer' OR missing<0`},
	{14, 0, `SELECT count(*) FROM cancellation_intents i WHERE NOT has_text(i.trade_no) OR NOT has_text(i.out_trade_no)
        OR EXISTS(SELECT 1 FROM orders o WHERE o.trade_no=i.trade_no OR o.out_trade_no=i.out_trade_no)`},
	{15, 0, `SELECT count(*) FROM integration_healths WHERE typeof(discovery_pending)<>'integer' OR discovery_pending NOT IN (0,1)
        OR typeof(discovery_lag_seconds)<>'integer' OR discovery_lag_seconds<0`},
	{16, 0, `SELECT count(*) FROM callbacks c WHERE c.state='canceled_refunded' AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=c.order_id AND r.state='refund_recorded')`},
	{16, 0, `SELECT count(*) FROM cancellation_reviews r LEFT JOIN orders o ON o.id=r.order_id
        LEFT JOIN transactions t ON t.provider=r.provider AND t.event_id=r.event_id LEFT JOIN payment_attempts a ON a.id=t.attempt_id
        WHERE (o.status IN ('CANCELED','PAID')) IS NOT TRUE OR t.state IS NOT 'confirmed' OR (t.units>0) IS NOT TRUE
        OR (t.order_id IS NOT NULL AND t.order_id IS NOT r.order_id) OR (t.order_id IS NULL AND a.order_id IS NOT r.order_id)
        OR (r.state IN ('open','refund_recorded')) IS NOT TRUE`},
	{16, 0, `SELECT count(*) FROM cancellation_reviews r WHERE r.state='refund_recorded' AND (
        NOT has_text(r.refund_reference) OR NOT has_text(r.operator)
        OR NOT has_text(r.reason) OR NOT litepay_valid_instant(r.resolved_at)
        OR length(COALESCE(r.review_generation,''))<>32 OR r.review_generation GLOB '*[^0-9a-f]*'
        OR NOT EXISTS(SELECT 1 FROM cancellation_review_audits a WHERE a.review_id=r.id
        AND a.generation=r.review_generation AND a.refund_reference=r.refund_reference
        AND a.operator=r.operator AND a.reason=r.reason))`},
	{16, 0, `SELECT count(*) FROM cancellation_review_audits a LEFT JOIN cancellation_reviews r ON r.id=a.review_id
        WHERE r.id IS NULL OR NOT has_text(a.operator) OR NOT has_text(a.reason)
        OR NOT has_text(a.refund_reference) OR length(COALESCE(a.generation,''))<>32
        OR a.generation GLOB '*[^0-9a-f]*'`},
	{17, 0, `SELECT count(*) FROM callbacks c WHERE c.state='canceled_refunded' AND EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=c.order_id AND r.state<>'refund_recorded')`},
	{17, 0, `SELECT count(*) FROM callbacks c WHERE c.state='canceled_refunded' AND EXISTS(SELECT 1 FROM transactions t JOIN payment_attempts p ON p.id=t.attempt_id WHERE p.order_id=c.order_id AND t.order_id IS NULL AND t.state IN ('confirmed','ambiguous') AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=c.order_id AND r.provider=t.provider AND r.event_id=t.event_id))`},
}
