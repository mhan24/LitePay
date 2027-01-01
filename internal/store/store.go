// Package store owns payment invariants. Every claim, including reference inquiries,
// passes through Process in one SQLite transaction.
package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"litepay/internal/amount"
	"litepay/internal/model"
	"litepay/internal/sqlitefile"
	"litepay/internal/sqlitetime"
)

type Store struct {
	db           *gorm.DB
	roDB         *sql.DB
	roOwn        bool
	roMaxConn    int
	lock         *os.File
	keyMu        sync.RWMutex
	masterKey    []byte
	closed       atomic.Bool
	writeGen     atomic.Uint64
	inWriteTx    atomic.Int64
	cache        readCache
	queryFns     reflect.Value
	baseQueryFns int
}

// normalizeTime writes new timestamps in the local zone used by the gateway.
func normalizeTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.Local()
}

type openMode uint8

const (
	openOrCreate openMode = iota
	openExisting
	openForRotation
)

func Open(path string) (*Store, error) {
	return openStore(path, openOrCreate)
}

// OpenExisting opens a persisted payment database for recovery.
func OpenExisting(path string) (*Store, error) {
	return openStore(path, openExisting)
}

func openStore(path string, mode openMode) (*Store, error) {
	requireExisting := mode != openOrCreate
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("数据库路径不能为空")
	}
	if requireExisting && path == ":memory:" {
		return nil, errors.New("维护操作需要已有的支付数据库文件")
	}
	var lock *os.File
	if path != ":memory:" {
		if !requireExisting {
			if abs, err := filepath.Abs(path); err != nil {
				return nil, err
			} else if err = os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
				return nil, err
			}
		}
		var err error
		if path, err = sqlitefile.ResolvePath(path); err != nil {
			return nil, err
		}
		if err := rejectBackupPath(path); err != nil {
			return nil, err
		}
		lock, err = os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600) // #nosec G304 -- Operator-selected local gateway lock.
		if err != nil {
			return nil, err
		}
		info, err := lock.Stat()
		if err == nil {
			err = checkSQLiteFile(info)
		}
		if err != nil {
			return nil, errors.Join(fmt.Errorf("数据库锁文件无效: %w", err), lock.Close())
		}
		if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return nil, errors.Join(errors.New("数据库已有运行实例或恢复任务持有锁"), lock.Close())
		}
	}
	success := false
	defer func() {
		if !success && lock != nil {
			if err := lock.Close(); err != nil {
				slog.Warn("关闭数据库锁文件失败", "err", err)
			}
		}
	}()

	dsn := path
	if path != ":memory:" {
		// URI escaping keeps filename characters such as ?, # and % out of DSN options.
		uri := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
		if err := checkStoreIdentity(uri, requireExisting); err != nil {
			return nil, err
		}
		// SQLite inherits the database mode when it creates WAL and shared-memory files.
		// Secure any journals left by a previous process before reopening them.
		for _, suffix := range sqlitefile.Suffixes {
			flags := os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
			if suffix == "" && !requireExisting {
				flags |= os.O_CREATE
			}
			f, err := os.OpenFile(path+suffix, flags, 0600) // #nosec G304 -- Database files are selected by local startup configuration.
			if suffix != "" && errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			info, err := f.Stat()
			if err == nil {
				err = checkSQLiteFile(info)
				if err == nil && info.Mode().Perm() != 0600 {
					err = f.Chmod(0600)
				}
			}
			if err = errors.Join(err, f.Close()); err != nil {
				return nil, err
			}
		}
		options := url.Values{"mode": {"rw"}}
		for _, pragma := range []string{"foreign_keys(1)", "busy_timeout(5000)", "secure_delete(1)", "cache_size(-32000)", "temp_store(MEMORY)"} {
			options.Add("_pragma", pragma)
		}
		if mode != openForRotation {
			options.Add("_pragma", "journal_mode(WAL)")
			options.Add("_pragma", "synchronous(NORMAL)")
		}
		uri.RawQuery = options.Encode()
		dsn = uri.String()
	}
	sqlDB, err := sql.Open(sqlite.DriverName, dsn)
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	sqlDB.SetConnMaxLifetime(0)

	st := &Store{lock: lock}
	st.cache.init()
	db, err := gorm.Open(sqlite.Dialector{DriverName: sqlite.DriverName, DSN: dsn, Conn: sqlDB}, &gorm.Config{
		Logger:                 logger.Default.LogMode(logger.Silent),
		SkipDefaultTransaction: true,
	})
	if err != nil {
		return nil, errors.Join(err, sqlDB.Close())
	}
	pool := &trackedConnPool{DB: sqlDB, writeGen: &st.writeGen, inWriteTx: &st.inWriteTx}
	db.ConnPool = pool
	db.Statement.ConnPool = pool
	st.db = db
	st.registerWriteHooks(db)
	if qp := reflect.ValueOf(db.Callback().Query()); qp.IsValid() && qp.Kind() == reflect.Pointer && !qp.IsNil() {
		if f := qp.Elem().FieldByName("fns"); f.IsValid() && f.Kind() == reflect.Slice {
			st.queryFns = f
			st.baseQueryFns = f.Len()
		}
	}
	fail := func(err error) (*Store, error) {
		var roErr error
		if st.roOwn && st.roDB != nil {
			roErr = st.roDB.Close()
		}
		return nil, errors.Join(err, roErr, sqlDB.Close())
	}
	// An in-memory database retains its existing single-connection lifetime.
	// File databases use DSN pragmas so replacement connections get the same safeguards.
	if path == ":memory:" {
		for _, pragma := range []string{"PRAGMA secure_delete=ON", "PRAGMA foreign_keys=ON", "PRAGMA journal_mode=WAL", "PRAGMA busy_timeout=5000", "PRAGMA synchronous=NORMAL", "PRAGMA cache_size=-32000", "PRAGMA temp_store=MEMORY"} {
			if err = db.Exec(pragma).Error; err != nil {
				return fail(err)
			}
		}
	}
	version, err := storeSchemaVersion(sqlDB, requireExisting)
	if err != nil {
		return fail(err)
	}
	if mode == openForRotation {
		// The offline command needs the exclusive lock and identity checks,
		// but must not migrate or repair payment data on the way in.
		success = true
		return st, nil
	}
	if err = runSchemaMigrations(db, version, schemaMigrations); err != nil {
		return fail(err)
	}
	// These are also restart repairs: version gates alone leave missing payment
	// instructions, confirmation work and expiry scheduling unrecoverable.
	if err = db.Transaction(func(tx *gorm.DB) error {
		for _, repair := range []func(*gorm.DB) error{migratePaymentAttempts, backfillConfirmationTasks, initializeExpiryAndSelection, reconcileRefundCallbacks} {
			if err := repair(tx); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fail(err)
	}
	if path == ":memory:" {
		st.roDB = sqlDB
	} else {
		roURI := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
		roOpts := url.Values{"mode": {"ro"}}
		for _, pragma := range []string{"query_only(1)", "busy_timeout(5000)", "cache_size(-32000)", "temp_store(MEMORY)"} {
			roOpts.Add("_pragma", pragma)
		}
		roURI.RawQuery = roOpts.Encode()
		roDB, err := sql.Open(sqlite.DriverName, roURI.String())
		if err != nil {
			return fail(err)
		}
		readers := max(4, runtime.GOMAXPROCS(0))
		roDB.SetMaxOpenConns(readers)
		roDB.SetMaxIdleConns(readers)
		roDB.SetConnMaxLifetime(0)
		st.roDB, st.roOwn, st.roMaxConn = roDB, true, readers
	}
	st.writeGen.Add(1)
	success = true
	return st, nil
}

const (
	minSchemaVersion     = 8
	currentSchemaVersion = 18
)

type schemaMigration struct {
	version int
	apply   func(db *gorm.DB) error
}

func autoMigrateSchema(db *gorm.DB) error {
	if err := db.AutoMigrate(
		&model.Order{}, &model.Slot{}, &model.Transaction{}, &model.Callback{}, &model.NotifyLog{},
		&model.ScanCursor{}, &model.Setting{}, &model.Credential{}, &model.ConfirmationTask{},
		&model.TONScanCheckpoint{}, &model.CallbackRecovery{}, &model.PaymentAttempt{}, &model.SigningKey{},
		&model.PaymentRecovery{}, &model.HistoricalScan{}, &model.IntegrationHealth{}, &model.HistoryCoverage{},
		&model.GatewayRecovery{}, &model.CancellationIntent{}, &model.CancellationReview{}, &model.CancellationReviewAudit{}, &model.CancellationDisputeAudit{},
		&model.DisputeCandidate{},
	); err != nil {
		return err
	}
	// Version 17 also looks up unclaimed receipts while backfilling reviews.
	return db.Exec(`CREATE INDEX IF NOT EXISTS idx_tx_unclaimed_match ON transactions(provider,receiver,currency,units)
		WHERE order_id IS NULL AND state='confirmed'`).Error
}

var schemaMigrations = []schemaMigration{
	// Open backfills confirmation tasks after the version 10 payment attempts exist.
	{version: 9},
	{version: 10, apply: migratePaymentAttempts},
	{version: 11, apply: initializeExpiryAndSelection},
	{
		version: 12,
		apply: func(db *gorm.DB) error {
			if err := db.Model(&model.HistoricalScan{}).Where("automatic = ? AND state = ?", false, "pending").Update("priority", 1).Error; err != nil {
				return err
			}
			return db.Model(&model.HistoricalScan{}).Where("automatic = ? AND state = ?", true, "pending").Updates(map[string]any{"state": "superseded", "last_error": "已由付款窗口分组复核替代"}).Error
		},
	},
	{version: 13, apply: nil},
	{version: 14, apply: initializeRecovery},
	{
		version: 15,
		apply: func(db *gorm.DB) error {
			// Earlier heartbeats did not prove the source discovery cursor was caught up.
			return db.Model(&model.IntegrationHealth{}).Where("name = ?", "dujiao_cancel_sync").Update("healthy", false).Error
		},
	},
	{version: 16, apply: backfillCancellationReviews},
	{version: 17, apply: backfillAdditionalCancellationReviews},
	{version: 18, apply: backfillUncoveredReceipts}, // Allocation rules, timestamp precision and dispute audits.
}

func checkSQLiteFile(info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return errors.New("数据库或日志路径不是普通文件")
	}
	// SQLite journals and the gateway lock are named after the path. Aliases would use independent locks.
	if !sqlitefile.SingleRegular(info) {
		return errors.New("数据库或日志文件不能有多个硬链接")
	}
	return nil
}

// Probe existing payment databases before applying startup permissions or enabling WAL.
func checkStoreIdentity(uri url.URL, requireExisting bool) error {
	// A backup may have been published while the gateway was acquiring its lock.
	if err := rejectBackupPath(uri.Path); err != nil {
		return err
	}
	exists := false
	sideFiles := false
	uri.RawQuery = "mode=ro&immutable=1"
	for _, suffix := range sqlitefile.Suffixes {
		info, err := os.Lstat(uri.Path + suffix)
		if errors.Is(err, os.ErrNotExist) && (suffix != "" || !requireExisting) {
			continue
		}
		if err != nil {
			return err
		}
		if err := checkSQLiteFile(info); err != nil {
			return err
		}
		if suffix == "" {
			exists = true
			continue
		}
		sideFiles = true
		// Read committed WAL pages. SQLite itself must recover a hot rollback journal.
		if suffix == "-journal" && info.Size() > 0 {
			uri.RawQuery = "mode=rw"
		} else {
			uri.RawQuery = "mode=ro"
		}
	}
	if !exists {
		if sideFiles {
			return errors.New("数据库主文件缺失，存在残留日志，请先核对恢复状态")
		}
		return nil
	}
	probe, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	_, err = storeSchemaVersion(probe, requireExisting)
	return errors.Join(err, probe.Close())
}

func rejectBackupPath(path string) error {
	_, err := os.Lstat(path + ".json")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("数据库路径存在备份清单，请先使用 litepay-db restore 恢复到新路径")
}

func storeSchemaVersion(db *sql.DB, requireExisting bool) (int, error) {
	var version, objects, applicationID int
	err := db.QueryRow(`SELECT user_version, (SELECT count(*) FROM sqlite_master WHERE name NOT GLOB 'sqlite_*'), (SELECT application_id FROM pragma_application_id) FROM pragma_user_version`).Scan(&version, &objects, &applicationID)
	if err != nil {
		return 0, err
	}
	if requireExisting && objects == 0 {
		return 0, errors.New("维护操作需要已初始化的支付数据库")
	}
	if version > currentSchemaVersion {
		return 0, fmt.Errorf("数据库版本 %d 高于当前程序支持的最大版本 %d，请升级程序后再启动", version, currentSchemaVersion)
	}
	if objects > 0 && version < minSchemaVersion {
		return 0, errors.New("旧数据库不兼容，请配置一个新的空数据库")
	}
	// user_version is application-defined. Check the payment schema before adding tables.
	if version != 0 || objects != 0 || applicationID != 0 {
		var tables int
		if err := db.QueryRow("SELECT count(*) FROM pragma_table_list WHERE schema='main' AND type='table' AND name COLLATE NOCASE IN ('orders','transactions')").Scan(&tables); err != nil {
			return 0, err
		}
		if tables != 2 {
			return 0, errors.New("数据库缺少 LitePay 订单或流水表")
		}
		if _, err := db.Exec("SELECT o.trade_no, o.out_trade_no, o.origin_units, t.provider, t.event_id FROM orders o, transactions t LIMIT 0"); err != nil {
			return 0, fmt.Errorf("数据库缺少 LitePay 订单或流水字段: %w", err)
		}
		var triggers int
		if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='trigger'").Scan(&triggers); err != nil {
			return 0, err
		}
		if triggers != 0 {
			return 0, errors.New("数据库包含触发器，LitePay 不使用触发器；请检查数据库来源并删除触发器后再启动")
		}
	}
	return version, nil
}

func runSchemaMigrations(db *gorm.DB, version int, steps []schemaMigration) error {
	// Every step runs against the same current models. Install them once in
	// the first step's transaction, then commit each data repair independently.
	if version == 0 {
		steps = []schemaMigration{{version: currentSchemaVersion}}
	}
	schemaReady := false
	for _, step := range steps {
		if version >= step.version {
			continue
		}
		if err := db.Transaction(func(tx *gorm.DB) error {
			if !schemaReady {
				if err := autoMigrateSchema(tx); err != nil {
					return err
				}
			}
			if step.apply != nil {
				if err := step.apply(tx); err != nil {
					return err
				}
			}
			return tx.Exec(fmt.Sprintf("PRAGMA user_version=%d", step.version)).Error
		}); err != nil {
			return err
		}
		version, schemaReady = step.version, true
	}
	if !schemaReady {
		if err := autoMigrateSchema(db); err != nil {
			return err
		}
	}
	for _, idx := range []string{
		"DROP INDEX IF EXISTS idx_callbacks_next_at",
		"DROP INDEX IF EXISTS idx_callbacks_due_day",
		"CREATE INDEX IF NOT EXISTS idx_callbacks_due_stamp ON callbacks(" + callbackDueKey + ",next_at) WHERE " + callbackPendingSQL,
		"CREATE INDEX IF NOT EXISTS idx_callbacks_retry_day ON callbacks(" + callbackDueKey + ") WHERE " + callbackPendingSQL + " AND " + callbackMayExhaust,
		"CREATE INDEX IF NOT EXISTS idx_orders_status_provider ON orders(status, provider) WHERE status='PAID' AND provider<>''",
		"CREATE INDEX IF NOT EXISTS idx_orders_status_id ON orders(status, id DESC)",
		"CREATE INDEX IF NOT EXISTS idx_attempt_window ON payment_attempts(provider,receiver,currency,units,coalesce(julianday(expires_at),1e9))",
		"DROP INDEX IF EXISTS attempt_match",
		"CREATE INDEX IF NOT EXISTS idx_tx_pending ON transactions(provider,event_id) WHERE state='pending'",
		"CREATE INDEX IF NOT EXISTS idx_tx_unmatched_updated ON transactions(updated_at DESC) WHERE order_id IS NULL",
		"CREATE INDEX IF NOT EXISTS idx_tx_unclaimed_state ON transactions(attempt_id) WHERE order_id IS NULL AND state IN ('confirmed','ambiguous')",
	} {
		if err := db.Exec(idx).Error; err != nil {
			return err
		}
	}
	return initializeRecovery(db)
}
func (s *Store) DB() *gorm.DB { return s.db }

func (s *Store) drainReadPool() func() {
	s.cache.clearAll()
	if !s.roOwn || s.roDB == nil {
		return func() {}
	}
	s.roDB.SetMaxIdleConns(0)
	return func() {
		if !s.closed.Load() {
			s.roDB.SetMaxIdleConns(s.roMaxConn)
		}
	}
}

func (s *Store) Close() error {
	s.closed.Store(true)
	s.cache.clearAll()
	var roErr, dbErr, lockErr error
	if s.roOwn && s.roDB != nil {
		roErr = s.roDB.Close()
	}
	if d, e := s.db.DB(); e != nil {
		dbErr = e
	} else {
		dbErr = d.Close()
	}
	if s.lock != nil {
		if err := s.lock.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			lockErr = err
		}
	}
	return errors.Join(roErr, dbErr, lockErr)
}
func (s *Store) Ping(ctx context.Context) error {
	d, e := s.db.DB()
	if e != nil {
		return e
	}
	return d.PingContext(ctx)
}
func (s *Store) HasActivePayments(ctx context.Context) (bool, error) {
	var active bool
	err := s.db.WithContext(ctx).Raw("SELECT EXISTS(SELECT 1 FROM orders WHERE status IN (?,?))", model.Pending, model.Ready).Scan(&active).Error
	return active, err
}

// PinLegacyQuoteRules runs after the saved configuration has been loaded.
// Old instructions already have a fixed amount in payment_attempts.
func (s *Store) PinLegacyQuoteRules(ctx context.Context, rules model.QuoteRules) error {
	if !rules.Valid() {
		return errors.New("无法按当前规则计算应付金额，请联系商户核对")
	}
	return s.db.WithContext(ctx).Exec(`UPDATE orders SET quote_precision=?,quote_step=?,quote_minimum=?,quote_max_offset=?
		WHERE status IN ('PENDING','READY') AND quote_precision=0 AND quote_step=0 AND quote_minimum=0 AND quote_max_offset=0`,
		rules.Precision, rules.Step, rules.Minimum, rules.MaxOffset).Error
}
func txCtx(db *gorm.DB) context.Context {
	if db.Statement != nil && db.Statement.Context != nil {
		return db.Statement.Context
	}
	return context.Background()
}

func (s *Store) Create(ctx context.Context, o model.Order) (*model.Order, error) {
	return s.CreateIfAvailable(ctx, o, nil, false)
}

// CreateIfAvailable permits only retries of terminal orders when no provider can take a payment.
func (s *Store) CreateIfAvailable(ctx context.Context, o model.Order, providerErr error, requireSync bool) (*model.Order, error) {
	return s.createIfAvailable(ctx, o, providerErr, requireSync, nil)
}

// CreateOrderIfAvailable validates the callback address only when the order is
// new or still open. A terminal retry returns its original order even when the
// environment's current callback policy has since become stricter.
func (s *Store) CreateOrderIfAvailable(ctx context.Context, o model.Order, providerErr error, requireSync bool, validateNotifyURL func(string) error) (*model.Order, error) {
	return s.createIfAvailable(ctx, o, providerErr, requireSync, validateNotifyURL)
}

func (s *Store) createIfAvailable(ctx context.Context, o model.Order, providerErr error, requireSync bool, validateNotifyURL func(string) error) (*model.Order, error) {
	if strings.TrimSpace(o.TradeNo) == "" || strings.TrimSpace(o.OutTradeNo) == "" || o.OriginUnits <= 0 || o.ExpiresAt.IsZero() {
		return nil, errors.New("订单缺少必要参数")
	}
	o.ExpiresAt = normalizeTime(o.ExpiresAt)
	err := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		tx := db.Statement.ConnPool
		var hasOld, canceled bool
		var activeKeyID uint
		if err := tx.QueryRowContext(ctx, `SELECT
			EXISTS(SELECT 1 FROM orders WHERE out_trade_no=?),
			EXISTS(SELECT 1 FROM cancellation_intents WHERE out_trade_no=? OR trade_no=?),
			COALESCE((SELECT id FROM signing_keys WHERE retired_at IS NULL ORDER BY id DESC LIMIT 1), 0)`,
			o.OutTradeNo, o.OutTradeNo, o.TradeNo).Scan(&hasOld, &canceled, &activeKeyID); err != nil {
			return err
		}
		if hasOld {
			var b orderScanBuf
			if err := tx.QueryRowContext(ctx, "SELECT "+orderSelectCols+" FROM orders o WHERE out_trade_no=? LIMIT 1", o.OutTradeNo).Scan(b.dests()...); err != nil {
				return mapNoRows(err)
			}
			old := b.finish()
			sameReselect := old.Reselect == o.Reselect
			if o.MerchantReselect != nil {
				if old.MerchantReselect != nil {
					sameReselect = *old.MerchantReselect == *o.MerchantReselect
				} else {
					sameReselect = !old.Reselect || *o.MerchantReselect
				}
			}
			if old.OriginUnits != o.OriginUnits || old.NotifyURL != o.NotifyURL || old.ReturnURL != o.ReturnURL || old.CurrencyLimit != o.CurrencyLimit || !sameReselect || old.Name != o.Name {
				return errors.New("商户订单号已用于不同订单")
			}
			if old.Status != model.Paid && old.Status != model.Canceled && old.Status != model.Expired {
				if err := checkPaymentAdmission(db, requireSync); err != nil {
					return err
				}
				if validateNotifyURL != nil {
					if err := validateNotifyURL(o.NotifyURL); err != nil {
						return err
					}
				}
				if providerErr != nil {
					return providerErr
				}
			}
			o = old
			return nil
		}
		if validateNotifyURL != nil {
			if err := validateNotifyURL(o.NotifyURL); err != nil {
				return err
			}
		}
		if err := checkPaymentAdmission(db, requireSync); err != nil {
			return err
		}
		if providerErr != nil {
			return providerErr
		}
		if canceled {
			return errors.New("商户订单已取消，禁止重新创建")
		}
		// Only new orders use today's precision. An existing trade may have
		// a finer pinned precision and must remain readable on merchant retry.
		if rules := o.QuoteRules; rules.Valid() && o.OriginUnits > amount.MaxMall-amount.Quantum(rules.Precision) {
			return errors.New("amount exceeds the upstream mall interoperable range after rounding to the configured payment precision")
		}
		if o.SigningKeyID == 0 {
			o.SigningKeyID = activeKeyID
		}
		now := time.Now()
		if o.CreatedAt.IsZero() {
			o.CreatedAt = now
		}
		o.UpdatedAt = now
		o.Status = model.Pending
		o.Provider, o.Currency, o.Receiver, o.RateUSD = "", "", "", ""
		o.PayUnits, o.Precision, o.SelectionChanges = 0, 0, 0
		o.SelectedAt, o.PaidAt, o.RateAt, o.LastSelectionAt = nil, nil, nil, nil
		o.NextExpiryCheckAt = time.Time{}
		return tx.QueryRowContext(ctx, `INSERT INTO orders(trade_no,out_trade_no,name,origin_units,rate_usd,rate_at,pay_units,precision,provider,currency,receiver,currency_limit,reselect,merchant_reselect,status,selected_at,expires_at,paid_at,notify_url,return_url,created_at,updated_at,selection_changes,last_selection_at,next_expiry_check_at,signing_key_id,
			quote_precision,quote_step,quote_minimum,quote_max_offset)
			VALUES(?,?,?,?,'',NULL,0,0,'','','',?,?,?,?,NULL,?,NULL,?,?,?,?,0,NULL,?,?,?,?,?,?) RETURNING id`,
			o.TradeNo, o.OutTradeNo, o.Name, o.OriginUnits, o.CurrencyLimit, o.Reselect, o.MerchantReselect,
			o.Status, o.ExpiresAt, o.NotifyURL, o.ReturnURL, o.CreatedAt, o.UpdatedAt, o.NextExpiryCheckAt, o.SigningKeyID,
			o.QuoteRules.Precision, o.QuoteRules.Step, o.QuoteRules.Minimum, o.QuoteRules.MaxOffset,
		).Scan(&o.ID)
	})
	return &o, err
}

// Select reserves integer slots and preserves every previously issued payment instruction.
func (s *Store) Select(ctx context.Context, no, provider, currency, receiver string, precision int, step, minUnits int64, maxOffset, grace int) (*model.Order, error) {
	return s.SelectIfAvailable(ctx, no, provider, currency, receiver, precision, step, minUnits, maxOffset, grace, false)
}

func validProvider(p string) bool {
	return p == "binance" || p == "okx" || p == "bybit" || p == "bitget"
}

func validCurrency(c string) bool { return c == "USDT" || c == "USDC" }

func validateAuditText(operator, reason string, maxRunes int, msg string) (string, string, error) {
	operator, reason = strings.TrimSpace(operator), strings.TrimSpace(reason)
	if operator == "" || reason == "" || utf8.RuneCountInString(reason) > maxRunes {
		return "", "", errors.New(msg)
	}
	return operator, reason, nil
}

func (s *Store) SelectIfAvailable(ctx context.Context, no, provider, currency, receiver string, precision int, step, minUnits int64, maxOffset, grace int, requireSync bool) (*model.Order, error) {
	return s.SelectWithPolicy(ctx, no, provider, currency, receiver, precision, step, minUnits, maxOffset, grace,
		SelectionPolicy{RequireSync: requireSync, AllowReselect: true})
}

type SelectionPolicy struct {
	RequireSync   bool
	AllowReselect bool
	// Older clients omit the selection counter.
	ExpectedChanges *int
}

func (s *Store) SelectWithPolicy(ctx context.Context, no, provider, currency, receiver string, precision int, step, minUnits int64, maxOffset, grace int, policy SelectionPolicy) (*model.Order, error) {
	var o model.Order
	if !validProvider(provider) || !validCurrency(currency) {
		return nil, errors.New("此付款平台或币种不可用。请重新选择付款方式")
	}
	if strings.TrimSpace(receiver) == "" {
		return nil, errors.New("尚未设置收款账户，请联系商户")
	}
	if precision < 2 || precision > 6 || step <= 0 || step > amount.Scale || step%amount.Quantum(precision) != 0 || maxOffset < 1 || maxOffset > 900 || minUnits <= 0 {
		return nil, errors.New("无法按当前规则计算应付金额，请联系商户核对")
	}
	err := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if err := checkPaymentAdmission(db, policy.RequireSync); err != nil {
			return err
		}
		var b orderScanBuf
		var attempts int64
		pool := db.Statement.ConnPool
		if err := pool.QueryRowContext(ctx, "SELECT "+orderSelectCols+", (SELECT COUNT(*) FROM payment_attempts WHERE order_id=o.id) FROM orders o WHERE o.trade_no=? LIMIT 1", no).Scan(append(b.dests(), &attempts)...); err != nil {
			return mapNoRows(err)
		}
		o = b.finish()
		now := time.Now()
		if (o.Status != model.Pending && o.Status != model.Ready) || !now.Before(o.ExpiresAt) {
			return errors.New("这笔订单已停止接受付款。请刷新收银台查看订单状态")
		}
		if o.Provider == provider && o.Currency == currency && o.Receiver == receiver {
			if amount.MallCompatible(o.PayUnits) {
				return nil
			}
			return errors.New("应付金额超出可核销范围，请勿转账。请联系商户核对后重新下单")
		}
		// Check the version before either reusing an older instruction or
		// allocating a new amount. An exact retry above remains idempotent.
		if policy.ExpectedChanges != nil && *policy.ExpectedChanges != o.SelectionChanges {
			return ErrSelectionChanged
		}
		// Check both permissions against the same locked order as the allocation.
		// Only the exact same receiver, currency and provider are an idempotent retry.
		if o.Status == model.Ready && (!policy.AllowReselect || !o.Reselect) {
			return errors.New("这笔订单不能更换付款方式。请返回收银台核对已选方式")
		}
		if o.SelectionChanges >= MaxSelectionChanges {
			return ErrSelectionLimit
		}
		if o.LastSelectionAt != nil && now.Sub(*o.LastSelectionAt) < SelectionInterval {
			return ErrSelectionThrottled
		}
		saveSelection := func() error {
			o.Status, o.LastSelectionAt, o.UpdatedAt = model.Ready, &now, now
			o.SelectionChanges++
			if o.NextExpiryCheckAt.IsZero() {
				o.NextExpiryCheckAt = o.ExpiresAt.Add(LateVisibilityWindow)
			}
			_, err := pool.ExecContext(ctx, `UPDATE orders SET rate_usd=?,rate_at=?,provider=?,currency=?,receiver=?,precision=?,pay_units=?,
				selected_at=?,status=?,selection_changes=?,last_selection_at=?,next_expiry_check_at=?,updated_at=? WHERE id=?`,
				o.RateUSD, o.RateAt, o.Provider, o.Currency, o.Receiver, o.Precision, o.PayUnits, o.SelectedAt, o.Status,
				o.SelectionChanges, now, o.NextExpiryCheckAt, now, o.ID)
			return err
		}
		// Returning to any saved instruction reuses its amount and quote; it never allocates again.
		if attempts > 0 {
			var previous checkedAttempt
			const prior = checkedAttemptsSQL + `WHERE order_id=? AND provider=? AND currency=? AND receiver=?` + attemptPreferenceSQL + `,a.id LIMIT 1`
			err := db.Raw(prior, o.ID, provider, currency, receiver).Take(&previous).Error
			if err == nil {
				if !previous.Supported {
					return errors.New("无法核实之前的付款信息。请勿按旧信息转账，请联系商户核对")
				}
				if !amount.MallCompatible(previous.Units) {
					return errors.New("之前的应付金额超出可核销范围。请勿按旧金额转账，请联系商户核对")
				}
				applyAttempt(&o, previous.PaymentAttempt)
				return saveSelection()
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}
		if attempts >= MaxPaymentAttempts {
			return errors.New("这笔订单不能再添加付款方式。请使用已经选过的方式")
		}

		if rules := o.QuoteRules; rules != (model.QuoteRules{}) {
			if !rules.Valid() {
				return errors.New("无法核实这笔订单的金额规则，请联系商户核对")
			}
			precision, step, minUnits, maxOffset = rules.Precision, rules.Step, rules.Minimum, rules.MaxOffset
		}
		q := amount.Quantum(precision)
		base := max(o.OriginUnits, minUnits)
		if base > amount.MaxMall-q {
			return errors.New("应付金额超出可核销范围，请勿转账。请联系商户核对订单金额")
		}
		base = ((base + q - 1) / q) * q
		ceiling := base + step*int64(maxOffset)
		units, actualPrecision, err := allocateSlot(db, o, provider, currency, base, ceiling, step, precision, grace, now)
		if err != nil {
			return err
		}
		o.RateUSD, o.RateAt = "", nil
		o.Provider, o.Currency, o.Receiver = provider, currency, receiver
		o.Precision, o.PayUnits = actualPrecision, units
		o.SelectedAt, o.NextExpiryCheckAt = &now, o.ExpiresAt.Add(LateVisibilityWindow)
		if err := saveSelection(); err != nil {
			return err
		}
		return createAttempt(db, o)
	})
	return &o, err
}
func (s *Store) Cancel(ctx context.Context, no string) error {
	_, err := s.cancelReference(ctx, no, "", false)
	return err
}

// CancelReference accepts either signed identifier and checks agreement when both are supplied.
func (s *Store) CancelReference(ctx context.Context, tradeNo, outTradeNo string) (*model.Order, error) {
	return s.cancelReference(ctx, tradeNo, outTradeNo, true)
}
func (s *Store) cancelReference(ctx context.Context, tradeNo, outTradeNo string, merchant bool) (*model.Order, error) {
	var paidConflict bool
	var o model.Order
	err := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if tradeNo == "" && outTradeNo == "" {
			return errors.New("缺少订单号")
		}
		key, value := "trade_no=?", tradeNo
		if tradeNo == "" {
			key, value = "out_trade_no=?", outTradeNo
		}
		if err := db.First(&o, key, value).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) || !merchant {
				return err
			}
			if tradeNo == "" || outTradeNo == "" {
				// One identifier can replay an existing intent. A new fence requires both.
				return db.Raw("SELECT trade_no,out_trade_no,'CANCELED' status FROM cancellation_intents WHERE "+key, value).Take(&o).Error
			}
			var occupied bool
			pool := db.Statement.ConnPool
			if err := pool.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM orders WHERE out_trade_no=?)", outTradeNo).Scan(&occupied); err != nil {
				return err
			}
			if occupied {
				return errors.New("网关订单号与商户订单号不一致")
			}
			if _, err := pool.ExecContext(ctx, `INSERT INTO cancellation_intents(trade_no,out_trade_no,created_at)
				VALUES(?,?,?) ON CONFLICT DO NOTHING`, tradeNo, outTradeNo, time.Now()); err != nil {
				return err
			}
			var saved bool
			if err := pool.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM cancellation_intents WHERE trade_no=? AND out_trade_no=?)", tradeNo, outTradeNo).Scan(&saved); err != nil {
				return err
			}
			if !saved {
				return errors.New("网关订单号与商户订单号不一致")
			}
			o = model.Order{TradeNo: tradeNo, OutTradeNo: outTradeNo, Status: model.Canceled}
			return nil
		}
		if outTradeNo != "" && o.OutTradeNo != outTradeNo {
			return errors.New("网关订单号与商户订单号不一致")
		}
		if o.Status == model.Canceled {
			return nil
		}
		if o.Status == model.Paid {
			if !merchant {
				return errors.New("已支付订单不能关闭")
			}
			var rows []model.Transaction
			if err := db.Where("order_id=? AND state=?", o.ID, model.Confirmed).Limit(2).Find(&rows).Error; err != nil {
				return err
			}
			if len(rows) != 1 {
				return errors.New("已支付订单缺少唯一到账证据，需人工核对")
			}
			if err := ensureCancellationReview(db, o, rows[0]); err != nil {
				return err
			}
			paidConflict = true
			if err := collectUnclaimedCancellationReceipts(db, o); err != nil {
				return err
			}
			if err := linkDuplicateReferences(db, o.ID, time.Now()); err != nil {
				return err
			}
			return refreshCancellationCallback(db, o.ID)
		}
		if o.Status != model.Pending && o.Status != model.Ready && o.Status != model.Expired {
			return errors.New("订单不能关闭")
		}
		if err := db.Model(&o).Update("status", model.Canceled).Error; err != nil {
			return err
		}
		o.Status = model.Canceled
		if err := db.Model(&model.Slot{}).Where("order_id = ?", o.ID).Update("order_id", nil).Error; err != nil {
			return err
		}
		if err := collectUnclaimedCancellationReceipts(db, o); err != nil {
			return err
		}
		return linkDuplicateReferences(db, o.ID, time.Now())
	})
	if err == nil && paidConflict {
		err = errors.New("已支付订单不能关闭")
	}
	return &o, err
}

func hasDuplicateReference(db *gorm.DB, t *model.Transaction) (bool, error) {
	if t.Reference == "" {
		return false, nil
	}
	var duplicate bool
	err := db.Statement.ConnPool.QueryRowContext(txCtx(db), `SELECT EXISTS(SELECT 1 FROM transactions WHERE provider=? AND reference=? AND event_id<>?)`,
		t.Provider, t.Reference, t.EventID).Scan(&duplicate)
	return duplicate, err
}

// ProcessScan skips only immutable claims. Keep all other evidence in input
// order so pending confirmations, conflicts and cancellation reviews still run.
func (s *Store) ProcessScan(ctx context.Context, rows []model.Transaction) error {
	_, err := s.ProcessScanMatches(ctx, rows)
	return err
}

// ProcessScanMatches returns only newly committed payments. Unfenced scans
// commit per row, so a later failure can still leave earlier matches to report.
func (s *Store) ProcessScanMatches(ctx context.Context, rows []model.Transaction) ([]string, error) {
	if ctx.Value(scanGenerationKey{}) == nil {
		return s.processScan(ctx, rows)
	}
	var matches []string
	err := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if err := checkScanGeneration(ctx, db.Statement.ConnPool); err != nil {
			return err
		}
		var err error
		matches, err = (&Store{db: db}).processScan(ctx, rows)
		return err
	})
	if err != nil {
		return nil, err
	}
	return matches, nil
}

func (s *Store) processScan(ctx context.Context, rows []model.Transaction) ([]string, error) {
	var matches []string
	// A fenced scan or history page already rolls back in full on any error.
	// Avoid a savepoint for each row. Cancellation-only scans still use their
	// own savepoints to discard individual out-of-scope observations.
	if _, inTx := s.db.Statement.ConnPool.(gorm.TxCommitter); inTx {
		s = &Store{db: s.db.Session(&gorm.Session{DisableNestedTransaction: true})}
	}
	for batch := range slices.Chunk(rows, 256) {
		claimed, err := s.claimedEvents(ctx, batch)
		if err != nil {
			return matches, err
		}
		for i := range batch {
			t := &batch[i]
			if t.Provider == batch[0].Provider && claimed[t.EventID] {
				if err := validateEvidence(t); err != nil {
					return matches, err
				}
				continue
			}
			_, trade, err := s.process(ctx, *t, "", 0)
			if err != nil {
				return matches, err
			}
			if trade != "" {
				matches = append(matches, trade)
			}
		}
	}
	return matches, nil
}

func (s *Store) claimedEvents(ctx context.Context, batch []model.Transaction) (map[string]bool, error) {
	args := make([]any, len(batch)+1)
	args[0] = batch[0].Provider
	for i := range batch {
		args[i+1] = batch[i].EventID
	}
	query := `SELECT t.event_id FROM transactions t CROSS JOIN orders o ON o.id=t.order_id
		WHERE t.provider=? AND t.event_id IN (?` + strings.Repeat(",?", len(batch)-1) + `)
		AND t.state='confirmed' AND o.status='PAID'`
	rows, err := s.db.Statement.ConnPool.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var claimed map[string]bool
	var id string
	for rows.Next() {
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if claimed == nil {
			claimed = make(map[string]bool, len(batch))
		}
		claimed[id] = true
	}
	return claimed, rows.Err()
}

func validateEvidence(t *model.Transaction) error {
	if t.SecondPrecision && (t.Provider != "bybit" || t.OccurredAt.Nanosecond() != 0) {
		return errors.New("交易时间精度无效")
	}
	switch t.State {
	case model.Confirmed, model.Unconfirmed, model.Ambiguous, model.Rejected:
	default:
		return errors.New("交易状态无效")
	}
	if t.EventID == "" || !validProvider(t.Provider) || t.OccurredAt.IsZero() {
		return errors.New("交易缺少可靠身份或时间")
	}
	return nil
}

// Process records evidence and atomically consumes a unique provider event.
// expectedTrade is a restriction, never a hint that can override ownership.
func (s *Store) Process(ctx context.Context, t model.Transaction, expectedTrade string) (string, error) {
	result, _, err := s.process(ctx, t, expectedTrade, 0)
	return result, err
}

func (s *Store) process(ctx context.Context, t model.Transaction, expectedTrade string, cancellationOrder uint) (string, string, error) {
	if err := validateEvidence(&t); err != nil {
		return "invalid_evidence", "", err
	}
	t.OccurredAt = normalizeTime(t.OccurredAt)
	var paidTrade string
	result := "unmatched"
	err := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var old model.Transaction
		e := db.Raw("SELECT * FROM transactions WHERE provider=? AND event_id=?", t.Provider, t.EventID).Take(&old).Error
		if e == nil {
			if old.OrderID != nil {
				var trade string
				if err := db.Statement.ConnPool.QueryRowContext(ctx, "SELECT trade_no FROM orders WHERE id=?", *old.OrderID).Scan(&trade); err != nil {
					return mapNoRows(err)
				}
				result = "already_claimed"
				if expectedTrade != "" && trade != expectedTrade {
					result = "other_order"
				}
				return nil
			}
			reviewed, err := hasCancellationReview(db, &t)
			if err != nil {
				return err
			}
			if reviewed {
				result = cmp.Or(old.Reason, old.State)
				return nil
			}
			if old.State == model.Ambiguous {
				result = old.State
				return nil
			}
			if old.State == model.Rejected {
				// A repeated failure or a stale pending page cannot undo a
				// rejection. A later success or dispute needs manual review.
				if t.State == model.Rejected || t.State == model.Unconfirmed {
					result = old.State
					return nil
				}
				// A failed parse may have left no usable matching key. Complete
				// it from a consistent correction for review only. Preserve the
				// original raw amount and never replace an established value.
				if t.State == model.Confirmed && t.Units > 0 && t.Receiver != "" && validCurrency(t.Currency) &&
					old.OccurredAt.Equal(t.OccurredAt) && (old.Receiver == "" || old.Receiver == t.Receiver) &&
					(old.Currency == "" || old.Currency == t.Currency) && (old.Units == 0 || old.Units == t.Units) {
					old.Receiver, old.Currency, old.Units = t.Receiver, t.Currency, t.Units
					old.SecondPrecision = old.SecondPrecision || t.SecondPrecision
				}
			}
			// Compare after filling only missing keys on a rejected observation.
			// Existing task and attempt links are checked in this same transaction
			// by checkCancellationScanScope before any follow-up actions.
			if cancellationOrder != 0 && (old.Receiver != t.Receiver || old.Currency != t.Currency ||
				old.Units != t.Units || !old.OccurredAt.Equal(t.OccurredAt)) {
				return errOutsideCancellationScan
			}
			// A replay of the same instant must not silently narrow a saved
			// second-wide interval to a single point.
			if old.OccurredAt.Equal(t.OccurredAt) {
				t.SecondPrecision = t.SecondPrecision || old.SecondPrecision
			}
			// Bybit and Bitget use the event ID until the exchange supplies a transfer reference.
			pendingReference := old.State == model.Unconfirmed && old.Reference == old.EventID &&
				(old.Provider == "bybit" || old.Provider == "bitget") && t.Reference != ""
			if (old.State == model.Confirmed && t.State != model.Confirmed) ||
				(old.State == model.Rejected && t.State == model.Confirmed) ||
				old.Receiver != t.Receiver || old.Currency != t.Currency || old.Units != t.Units ||
				!old.OccurredAt.Equal(t.OccurredAt) || old.Assets != t.Assets ||
				(old.Reference != "" && t.Reference != old.Reference && !pendingReference) ||
				(old.MasterchainSeqno > 0 && t.MasterchainSeqno != old.MasterchainSeqno) {
				t.State = model.Ambiguous
				t.Reason = "conflicting_evidence"
			}
			t.OrderID, t.AttemptID = nil, old.AttemptID
		} else if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		duplicate, err := hasDuplicateReference(db, &t)
		if err != nil {
			return err
		}
		if duplicate {
			t.State = model.Ambiguous
			t.Reason = "duplicate_reference"
		}
		now := time.Now()
		if expectedTrade != "" && t.State == model.Confirmed && t.Units > 0 && t.Receiver != "" && validCurrency(t.Currency) {
			_, matchedOrder, matchReason, matchErr := matchAttemptAt(db, t, false, now)
			if matchErr != nil {
				return matchErr
			}
			if matchReason == "" && matchedOrder.TradeNo != expectedTrade {
				result = "other_order"
				return nil
			}
		}
		if e != nil {
			t.OrderID, t.AttemptID = nil, nil
		}
		if e == nil {
			if t.State == model.Ambiguous {
				// A late confirmed receipt can still identify the instruction for refund review.
				if old.AttemptID == nil && old.State == model.Confirmed {
					a, _, _, err := matchAttemptAt(db, old, true, now)
					if err != nil {
						return err
					}
					if a.ID != 0 {
						old.AttemptID = &a.ID
					}
				}
				old.State, old.Reason = t.State, t.Reason
				t = old
			}
			e = db.Save(&t).Error
		} else {
			// A new receipt has no owner or attempt until matching succeeds.
			t.UpdatedAt = now
			_, e = db.Statement.ConnPool.ExecContext(ctx, `INSERT INTO transactions
				(provider,event_id,reference,receiver,currency,units,occurred_at,second_precision,
				 state,reason,raw_amount,assets,masterchain_seqno,logical_time,updated_at)
				VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, t.Provider, t.EventID, t.Reference, t.Receiver,
				t.Currency, t.Units, t.OccurredAt, t.SecondPrecision, t.State, t.Reason, t.RawAmount,
				t.Assets, t.MasterchainSeqno, t.LogicalTime, now)
		}
		if e != nil {
			return e
		}
		if cancellationOrder != 0 {
			// The event itself can support (or invalidate) a recovered
			// instruction. Check the resulting candidates before any actions.
			if err := checkCancellationScanScope(db, t, cancellationOrder); err != nil {
				return err
			}
		}
		if old.EventID != "" && (t.State == model.Ambiguous || t.State == model.Rejected) {
			if err := handleUnsupportedSelections(db, &t, cancellationOrder); err != nil {
				return err
			}
		}
		finish := func(reason string) error {
			result = reason
			_, err := db.Statement.ConnPool.ExecContext(ctx, "UPDATE transactions SET reason=?,updated_at=? WHERE provider=? AND event_id=?", reason, time.Now(), t.Provider, t.EventID)
			return err
		}
		if t.State == model.Unconfirmed {
			result = t.State
			if old.State == model.Unconfirmed && !old.SecondPrecision && t.SecondPrecision {
				if err := repairPendingSecondLinks(db, now, t.EventID); err != nil {
					return err
				}
			}
			return ensureConfirmationTasks(db, &t)
		}
		if t.State == model.Ambiguous {
			result = t.State
			owners, err := saveSharedDisputeCandidates(db, t.Provider, t.EventID)
			if err != nil {
				return err
			}
			// A single established instruction keeps its pending task link.
			// Overlapping candidates must not inherit whichever one matched
			// before the conflict became visible, even when the receipt keeps
			// its original attempt as evidence.
			if len(owners) > 1 {
				if err := detachSharedDisputeTask(db, t.Provider, t.EventID, now); err != nil {
					return err
				}
			}
			return flagDisputedConfirmation(db, t, now)
		}
		if t.State == model.Rejected {
			result = t.State
			if err := clearDisputeCandidates(db, t.Provider, t.EventID); err != nil {
				return err
			}
			return resolveConfirmation(db, t.Provider, t.EventID)
		}
		if _, err := db.Statement.ConnPool.ExecContext(ctx, `UPDATE confirmation_tasks SET updated_at=?,state=CASE
			WHEN litepay_instant(deadline)<=litepay_instant(?) THEN 'manual_review'
			ELSE 'resolved' END WHERE provider=? AND event_id=? AND state='pending'`, now, now, t.Provider, t.EventID); err != nil {
			return err
		}
		if t.Units <= 0 || t.Receiver == "" || !validCurrency(t.Currency) {
			return finish("invalid_payment")
		}
		attempt, o, reason, err := matchAttemptAt(db, t, false, now)
		if err != nil {
			return err
		}
		if reason != "" {
			if reason == "time_precision" || reason == "unverified_attempt" {
				result = reason
				if err := db.Model(&t).Updates(map[string]any{"state": model.Ambiguous, "reason": reason, "attempt_id": attempt.ID}).Error; err != nil {
					return err
				}
				withholdEvent := &t
				if reason == "unverified_attempt" {
					withholdEvent = &model.Transaction{Provider: attempt.Provider, EventID: attempt.RecoveredFromEvent}
				}
				if err := handleUnsupportedSelections(db, withholdEvent, cancellationOrder); err != nil {
					return err
				}
				orderID, deadline := o.ID, attempt.SettleUntil
				if reason == "unverified_attempt" {
					orderID = attempt.OrderID
					if deadline.IsZero() {
						deadline = t.OccurredAt.Add(ConfirmationWait)
					}
				}
				if err := db.Exec(`INSERT INTO confirmation_tasks(provider,event_id,order_id,occurred_at,deadline,state,updated_at)
					VALUES(?,?,?,?,?,'manual_review',?) ON CONFLICT(provider,event_id) DO UPDATE SET
					order_id=coalesce(confirmation_tasks.order_id,excluded.order_id),state='manual_review',updated_at=excluded.updated_at`,
					t.Provider, t.EventID, orderID, t.OccurredAt, deadline, now).Error; err != nil {
					return err
				}
				return db.Exec(`UPDATE callbacks SET state='merchant_review' WHERE order_id=? AND state='canceled_refunded'
					AND delivered_at IS NULL`, orderID).Error
			}
			if reason == "multiple_orders" {
				result = reason
				if err := db.Model(&t).Updates(map[string]any{"state": model.Ambiguous, "reason": reason}).Error; err != nil {
					return err
				}
				if err := handleUnsupportedSelections(db, &t, cancellationOrder); err != nil {
					return err
				}
				owners, err := saveSharedDisputeCandidates(db, t.Provider, t.EventID)
				if err != nil {
					return err
				}
				if len(owners) > 1 {
					if err := detachSharedDisputeTask(db, t.Provider, t.EventID, now); err != nil {
						return err
					}
				}
				return saveSharedDispute(db, t, now)
			}
			canceled := reason == "order_closed" && o.Status == model.Canceled
			if !canceled && reason != "additional_payment" {
				return finish(reason)
			}
			result = reason
			if err := db.Model(&t).Updates(map[string]any{"reason": reason, "attempt_id": attempt.ID}).Error; err != nil {
				return err
			}
			var held bool
			if reason == "additional_payment" {
				if err := db.Statement.ConnPool.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM cancellation_reviews WHERE order_id=?)", o.ID).Scan(&held); err != nil {
					return err
				}
			}
			if canceled || held {
				return ensureCancellationReview(db, o, t)
			}
			return nil
		}
		if expectedTrade != "" && o.TradeNo != expectedTrade {
			return finish("other_order")
		}
		result, paidTrade = "paid", o.TradeNo
		state := "queued"
		if !now.Before(o.ExpiresAt) {
			state = "merchant_review"
		}
		return claimPayment(db, o, attempt, t, now, "claimed", state)
	})
	return result, paidTrade, err
}

// Callers validate ownership and resolve confirmation tasks in this transaction.
func claimPayment(db *gorm.DB, o model.Order, a model.PaymentAttempt, t model.Transaction, now time.Time, reason, state string) error {
	applyAttempt(&o, a)
	o.Status, o.PaidAt = model.Paid, &now
	if err := db.Save(&o).Error; err != nil {
		return err
	}
	if err := db.Model(&t).Updates(map[string]any{"order_id": o.ID, "attempt_id": a.ID, "reason": reason}).Error; err != nil {
		return err
	}
	if err := db.Model(&model.Slot{}).Where("order_id = ?", o.ID).Update("order_id", nil).Error; err != nil {
		return err
	}
	return db.Create(&model.Callback{OrderID: o.ID, SigningKeyID: o.SigningKeyID, NextAt: now, State: state}).Error
}

// IdleReconcileInterval keeps recording late/canceled-order deposits without creating claims.
const IdleReconcileInterval = time.Minute

func (s *Store) ScanDue(ctx context.Context, provider string) (bool, error) {
	return s.ScanDueForReceiver(ctx, provider, "")
}

// ScanDueForReceiver keeps idle reconciliation active, but only a receipt
// visible to the configured account can trigger a faster confirmation scan.
func (s *Store) ScanDueForReceiver(ctx context.Context, provider, receiver string) (bool, error) {
	cursor, err := s.Cursor(ctx, provider)
	if err != nil {
		return false, err
	}
	if age := time.Since(cursor.LastSuccess); age < 0 || age >= IdleReconcileInterval {
		return true, nil
	}
	var due bool
	err = s.queryRow(ctx, `SELECT EXISTS(
		SELECT 1`+readyProviderSQL+`
		UNION ALL
		SELECT 1`+pendingReceiptsSQL+`
	)`, provider, provider, time.Now(), receiver, receiver).Scan(&due)
	return due, err
}

// ConfirmationWait is independent of the checkout's default validity. Linked tasks live until
// the actual merchant payment window ends plus this bound; unlinked evidence gets the same bound.
const ConfirmationWait = 48 * time.Hour

// A definitive rejection or an audited disposition can arrive after expiry
// moved the task to manual review. Only settle the exact provider event.
func resolveConfirmation(db *gorm.DB, provider, eventID string) error {
	return db.Exec(`UPDATE confirmation_tasks SET state='resolved',updated_at=?
		WHERE provider=? AND event_id=? AND state IN ('pending','manual_review')`, time.Now(), provider, eventID).Error
}

// A final exchange response can still be disputed during order matching.
// Retain the original task, order link and deadline for the operator.
func flagDisputedConfirmation(db *gorm.DB, t model.Transaction, now time.Time) error {
	// A duplicate-reference receipt can arrive without ever being pending.
	// Keep an explicit manual-review task so the evidence stays actionable.
	var owner *uint
	var owners []uint
	var err error
	// Ambiguous evidence keeps every frozen candidate as its review scope.
	// Other conflict paths keep an explicit attempt or a unique owner.
	if t.Reason == "multiple_orders" {
		err = db.Model(&model.DisputeCandidate{}).
			Where("provider=? AND event_id=?", t.Provider, t.EventID).
			Order("order_id").Pluck("order_id", &owners).Error
	} else {
		owners, err = sharedDisputeCandidateOrders(db, t.Provider, t.EventID)
	}
	if err != nil {
		return err
	}
	if len(owners) > 1 {
		// A shared dispute has no owner. Its task and callbacks follow every
		// frozen candidate even if the receipt retains an original attempt link.
	} else if t.AttemptID != nil {
		var orderID uint
		if err := db.Statement.ConnPool.QueryRowContext(txCtx(db),
			"SELECT order_id FROM payment_attempts WHERE id=?", *t.AttemptID).Scan(&orderID); err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		} else {
			owner = &orderID
		}
	} else {
		if len(owners) == 1 {
			owner = &owners[0]
		} else if len(owners) == 0 && t.Reason == "duplicate_reference" {
			owners, err = duplicateReferenceReviewOrders(db, &t)
			if err != nil {
				return err
			}
			if len(owners) == 1 {
				owner = &owners[0]
			}
		}
	}
	if err := db.Exec(`INSERT INTO confirmation_tasks(provider,event_id,order_id,occurred_at,deadline,state,updated_at)
		VALUES(?,?,?,?,?,'manual_review',?) ON CONFLICT(provider,event_id) DO NOTHING`,
		t.Provider, t.EventID, owner, t.OccurredAt, t.OccurredAt.Add(ConfirmationWait), now).Error; err != nil {
		return err
	}
	if owner != nil {
		if err := db.Exec(`UPDATE confirmation_tasks SET order_id=?,updated_at=?
			WHERE provider=? AND event_id=? AND order_id IS NULL`,
			*owner, now, t.Provider, t.EventID).Error; err != nil {
			return err
		}
	}
	res := db.Exec(`UPDATE confirmation_tasks SET state='manual_review',updated_at=?
		WHERE provider=? AND event_id=? AND state IN ('pending','resolved')`, now, t.Provider, t.EventID)
	if res.Error != nil {
		return res.Error
	}
	// The mismatched member of a duplicate pair may have been processed
	// first. Revisit only that reference now that a review owner is known.
	if owner != nil && t.Reason == "duplicate_reference" && t.Reference != "" {
		if err := linkDuplicateReferenceTasks(db, *owner, now, &t); err != nil {
			return err
		}
	}
	// A new dispute may invalidate an earlier, complete cancellation audit.
	return db.Exec(`UPDATE callbacks SET state='merchant_review' WHERE state='canceled_refunded' AND delivered_at IS NULL
		AND order_id IN (SELECT order_id FROM confirmation_tasks WHERE provider=? AND event_id=? AND order_id IS NOT NULL
			UNION SELECT order_id FROM dispute_candidates WHERE provider=? AND event_id=?)`,
		t.Provider, t.EventID, t.Provider, t.EventID).Error
}

// Live observations and restart repairs share the same deadline and matching
// rules. A receipt without a candidate needs no order or instruction lookup.
func ensureConfirmationTasks(db *gorm.DB, event *model.Transaction) error {
	var rows []struct {
		model.Transaction
		Candidate bool
	}
	q := db.Table("transactions t").Select(`t.provider,t.event_id,t.occurred_at,t.second_precision,t.receiver,t.currency,t.units,
		EXISTS(SELECT 1 FROM payment_attempts a WHERE ` + receiptMatchSQL + `) AS candidate`).
		Where(`t.state='pending' AND NOT EXISTS (SELECT 1 FROM confirmation_tasks q WHERE q.provider=t.provider AND q.event_id=t.event_id)`)
	if event != nil {
		q = q.Where("t.provider=? AND t.event_id=?", event.Provider, event.EventID)
	}
	if err := q.Find(&rows).Error; err != nil || len(rows) == 0 {
		return err
	}
	tasks := make([]model.ConfirmationTask, len(rows))
	for i, t := range rows {
		task := model.ConfirmationTask{Provider: t.Provider, EventID: t.EventID, OccurredAt: t.OccurredAt, Deadline: t.OccurredAt.Add(ConfirmationWait), State: "pending"}
		if t.Candidate {
			a, o, reason, err := matchAttempt(db, t.Transaction, true)
			if err != nil {
				return err
			}
			if reason == "" {
				task.OrderID, task.Deadline = &o.ID, a.SettleUntil
			}
		}
		if !time.Now().Before(task.Deadline) {
			task.State = "manual_review"
		}
		tasks[i] = task
	}
	return db.CreateInBatches(&tasks, 128).Error
}

func reopenDisputedConfirmations(db *gorm.DB, now time.Time) error {
	// Earlier releases resolved pending confirmations before checking for
	// conflicting evidence or overlapping order windows.
	return db.Exec(`UPDATE confirmation_tasks AS q SET state='manual_review',updated_at=?
		FROM transactions t WHERE t.provider=q.provider AND t.event_id=q.event_id
		AND t.state='ambiguous' AND t.order_id IS NULL AND q.state IN ('pending','resolved')
		AND NOT EXISTS (SELECT 1 FROM cancellation_dispute_audits d JOIN gateway_recoveries g ON g.id=1
			LEFT JOIN payment_attempts p ON p.id=d.attempt_id AND p.order_id=d.order_id
			WHERE (p.id IS NOT NULL OR (d.attempt_id=0 AND (q.order_id=d.order_id OR EXISTS (
				SELECT 1 FROM dispute_candidates dc WHERE dc.provider=d.provider AND dc.event_id=d.event_id AND dc.order_id=d.order_id))))
			AND (q.order_id IS NULL OR q.order_id=d.order_id) AND `+currentDisputeSQL+`)`, now).Error
}

// When a pending observation widens to a whole second, its existing link
// must still have one supported owner covering that full second. At startup
// undo only links identifiable as the older overlap-only repair.
func repairPendingSecondLinks(db *gorm.DB, now time.Time, eventID string) error {
	query := `SELECT q.provider,q.event_id,t.occurred_at,q.deadline
		FROM confirmation_tasks q JOIN transactions t ON t.provider=q.provider AND t.event_id=q.event_id
		JOIN payment_attempts a ON ` + receiptMatchSQL + `
		WHERE q.provider='bybit' AND q.state='pending' AND q.order_id IS NOT NULL
			AND t.state='pending' AND t.second_precision=1 AND t.order_id IS NULL`
	var args []any
	if eventID != "" {
		query += ` AND q.event_id=? GROUP BY q.provider,q.event_id
			HAVING MAX(a.order_id=q.order_id AND ` + supportedCoverageSQL + `)=0
				OR MAX(a.order_id<>q.order_id AND ` + supportedAttemptSQL + `)=1`
		args = []any{eventID}
	} else {
		query += ` GROUP BY q.provider,q.event_id
			HAVING MIN(a.order_id)=q.order_id AND MAX(a.order_id)=q.order_id
				AND MIN(litepay_instant(a.settle_until))=litepay_instant(q.deadline)
				AND MAX(litepay_instant(a.settle_until))=litepay_instant(q.deadline)
				AND MAX(` + supportedAttemptSQL + `)=1 AND MAX(` + supportedCoverageSQL + `)=0`
	}
	var tasks []model.ConfirmationTask
	if err := db.Raw(query, args...).Find(&tasks).Error; err != nil {
		return err
	}
	for _, task := range tasks {
		deadline := task.OccurredAt.Add(ConfirmationWait)
		if task.Deadline.Before(deadline) {
			deadline = task.Deadline
		}
		if err := db.Exec(`UPDATE confirmation_tasks SET order_id=NULL,deadline=?,updated_at=?,
			state=CASE WHEN ? THEN 'pending' ELSE 'manual_review' END WHERE provider=? AND event_id=?`,
			deadline, now, now.Before(deadline), task.Provider, task.EventID).Error; err != nil {
			return err
		}
	}
	return nil
}

func backfillConfirmationTasks(db *gorm.DB) error {
	now := time.Now()
	if err := repairPendingSecondLinks(db, now, ""); err != nil {
		return err
	}
	if err := repairPartialSecondLinks(db, now); err != nil {
		return err
	}
	if err := db.Exec(`DELETE FROM dispute_candidates WHERE NOT EXISTS (
		SELECT 1 FROM transactions t WHERE t.provider=dispute_candidates.provider
		AND t.event_id=dispute_candidates.event_id
		AND t.state='ambiguous' AND t.order_id IS NULL)`).Error; err != nil {
		return err
	}
	if err := reopenDisputedConfirmations(db, now); err != nil {
		return err
	}
	if err := linkDuplicateReferences(db, 0, now); err != nil {
		return err
	}
	// Expired tasks previously stayed open after a rejection or an audited
	// refund. Never infer a refund from a stale generation or missing receipt.
	if err := db.Exec(`UPDATE confirmation_tasks AS q SET state='resolved',updated_at=?
		WHERE q.state='manual_review' AND (
			EXISTS (SELECT 1 FROM transactions t WHERE t.provider=q.provider AND t.event_id=q.event_id AND t.state='rejected')
			OR EXISTS (SELECT 1 FROM cancellation_reviews r CROSS JOIN gateway_recoveries g
						WHERE r.provider=q.provider AND r.event_id=q.event_id AND g.id=1 AND `+currentCancellationReviewSQL+`))`, now).Error; err != nil {
		return err
	}
	// Earlier version 8 upgrades created unlinked tasks before restoring the
	// instructions. Repair still-pending tasks only when ownership and the
	// settlement deadline agree across every matching instruction.
	if err := db.Exec(`WITH matches AS (
		SELECT q.provider,q.event_id,MIN(a.order_id) order_id,MIN(a.settle_until) deadline
		FROM confirmation_tasks q JOIN transactions t ON t.provider=q.provider AND t.event_id=q.event_id
		JOIN payment_attempts a ON `+receiptMatchSQL+`
		JOIN orders o ON o.id=a.order_id
		WHERE q.state='pending' AND q.order_id IS NULL AND litepay_instant(q.deadline)>litepay_instant(?) AND t.state=?
		GROUP BY q.provider,q.event_id
		HAVING MIN(a.order_id)=MAX(a.order_id) AND MIN(litepay_instant(a.settle_until))=MAX(litepay_instant(a.settle_until))
			AND MAX(`+supportedCoverageSQL+`)=1 AND MIN(litepay_instant(a.settle_until))>=litepay_instant(q.deadline) AND MIN(o.status)=?
	) UPDATE confirmation_tasks AS q SET order_id=m.order_id,deadline=m.deadline,updated_at=?
		FROM matches m WHERE q.provider=m.provider AND q.event_id=m.event_id`, now, model.Unconfirmed, model.Ready, now).Error; err != nil {
		return err
	}
	return ensureConfirmationTasks(db, nil)
}

// Use the original SQLite key for pagination. Re-encoding a restored time
// can change its offset or fractional precision and skip the next window.
// Paginate by the parsed instant rather than raw text order, then use the
// original key only as a stable tie-break within the same instant.
type PendingTime struct {
	time.Time
	Key string
}

const pendingReceiptsSQL = ` FROM confirmation_tasks INDEXED BY idx_confirmation_pending_time
 WHERE provider=? AND state='pending' AND litepay_instant(deadline)>litepay_instant(?)
 AND EXISTS (SELECT 1 FROM transactions t WHERE t.provider=confirmation_tasks.provider
 AND t.event_id=confirmation_tasks.event_id AND t.state='pending' AND (?='' OR t.receiver=?))`
const pendingTimesSQL = `SELECT occurred_at,CAST(occurred_at AS TEXT)` + pendingReceiptsSQL
const pendingTimeOrder = ` GROUP BY provider,occurred_at
 ORDER BY litepay_instant(occurred_at),occurred_at LIMIT ?`

func (s *Store) PendingTimes(ctx context.Context, provider, after string, limit int) ([]PendingTime, error) {
	return s.PendingTimesForReceiver(ctx, provider, "", after, limit)
}

// PendingTimesForReceiver filters before grouping or paging. Old accounts'
// receipts stay on file for expiry, inspection, or a switch back to that UID.
func (s *Store) PendingTimesForReceiver(ctx context.Context, provider, receiver, after string, limit int) ([]PendingTime, error) {
	if limit <= 0 {
		return nil, nil
	}
	query, args := pendingTimesSQL, []any{provider, time.Now(), receiver, receiver}
	if after != "" {
		var afterTime sqlitetime.Time
		if err := afterTime.Scan(after); err != nil {
			return nil, err
		}
		query += " AND (litepay_instant(occurred_at)>litepay_instant(?) OR (litepay_instant(occurred_at)=litepay_instant(?) AND occurred_at>?))"
		args = append(args, after, after, after)
	}
	rows, err := s.queryRows(ctx, query+pendingTimeOrder, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var times []PendingTime
	for rows.Next() {
		var at sqlitetime.Time
		var key string
		if err := rows.Scan(&at, &key); err != nil {
			return nil, err
		}
		times = append(times, PendingTime{at.Time, key})
	}
	return times, rows.Err()
}

// PendingResult records the outcome of the unconfirmed-deposit recheck. It never touches
// ScannedUntil, so a failing recheck stays visible in the dashboard without making the regular
// scan or the expiry decision look broken.
func (s *Store) PendingResult(ctx context.Context, provider string, recheckErr error) error {
	if strings.TrimSpace(provider) == "" {
		return errors.New("收款平台不能为空")
	}
	var message string
	if recheckErr != nil {
		message = recheckErr.Error()
	}
	_, err := s.db.Statement.ConnPool.ExecContext(ctx, `INSERT INTO scan_cursors(provider,pending_at,pending_error)
		VALUES(?,?,?) ON CONFLICT(provider) DO UPDATE SET pending_at=excluded.pending_at,pending_error=excluded.pending_error`,
		provider, time.Now(), message)
	return err
}

// Older callbacks have no recorded limit until their first reservation.
const callbackAttemptLimitSQL = "COALESCE(NULLIF(attempt_limit, 0), attempt_base + ?)"

// The partial index searches undelivered work at millisecond precision. Old
// Go-formatted timestamps sort first and are checked by their exact instant.
const callbackDueKey = "coalesce(julianday(next_at),-1)"
const callbackPendingSQL = "delivered_at IS NULL AND state NOT IN ('exhausted','merchant_review','canceled_refunded')"
const callbackDueTimeSQL = callbackPendingSQL + " AND " + callbackDueKey + `<=julianday(?)
	AND litepay_instant(next_at)<=litepay_instant(?)
	AND (state<>'in_flight' OR litepay_instant(lease_until)<=litepay_instant(?))`
const callbackUnheldSQL = `NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=callbacks.order_id)`
const callbackDueSQL = callbackDueTimeSQL + " AND " + callbackUnheldSQL

// A legacy callback can exhaust its budget only after at least one attempt.
// The partial index skips untried work regardless of the configured limit.
const callbackMayExhaust = "attempts >= COALESCE(NULLIF(attempt_limit,0),attempt_base+1)"
const callbackExhaustedSQL = callbackMayExhaust + " AND attempts >= " + callbackAttemptLimitSQL + " AND " + callbackDueSQL
const dueRetriesSQL = "SELECT EXISTS(SELECT 1 FROM callbacks INDEXED BY idx_callbacks_retry_day WHERE " +
	callbackPendingSQL + " AND " + callbackMayExhaust + " AND " + callbackDueKey + "<=julianday(?))"
const expireCallbacksSQL = `UPDATE callbacks INDEXED BY idx_callbacks_retry_day SET state='exhausted',lease_until=?,updated_at=? WHERE ` + callbackExhaustedSQL

const eligibleCallbackSQL = ` FROM callbacks INDEXED BY idx_callbacks_due_stamp WHERE ` + callbackDueSQL +
	" AND attempts < " + callbackAttemptLimitSQL + " AND EXISTS(SELECT 1 FROM orders WHERE id=callbacks.order_id AND status='PAID')"

const callbackColumns = `SELECT order_id,signing_key_id,attempt_base,attempt_limit,attempts,recoveries,COALESCE(last_error,'') AS last_error`

// The index breaks identical timestamps by order ID. Only distinct timestamp
// strings in the same millisecond can disagree with exact chronological order.
// Earlier strings in this bucket have already failed the eligibility checks.
const firstCallbackSQL = callbackColumns + `, EXISTS(
	SELECT 1 FROM callbacks AS later INDEXED BY idx_callbacks_due_stamp WHERE ` + callbackPendingSQL + `
	AND ` + callbackDueKey + `=coalesce(julianday(callbacks.next_at),-1) AND later.next_at>callbacks.next_at) AS mixed
	` + eligibleCallbackSQL + " ORDER BY " + callbackDueKey + ",next_at,order_id LIMIT 1"
const exactCallbackSQL = callbackColumns + ", 0 AS mixed" + eligibleCallbackSQL + " ORDER BY " + callbackDueKey + ",litepay_instant(next_at),order_id LIMIT 1"

const callbackLeaseFence = "order_id=? AND attempts=? AND delivered_at IS NULL AND state='in_flight' AND litepay_instant(lease_until)=litepay_instant(?)"

func (s *Store) ReserveCallback(ctx context.Context, maxAttempts, timeout int) (*model.Callback, *model.Order, error) {
	// Idle pollers should not acquire the writer or invalidate cached reports.
	// Check the index again on every poll so future retries wake without a write.
	if s.useFastRead() {
		const probe = "SELECT 1 FROM callbacks INDEXED BY idx_callbacks_due_stamp WHERE " + callbackDueTimeSQL +
			" AND (state='in_flight' OR " + callbackUnheldSQL + ") LIMIT 1"
		var one int
		now := time.Now()
		if err := s.queryRow(ctx, probe, now, now, now).Scan(&one); err != nil {
			return nil, nil, mapNoRows(err)
		}
	}
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	if timeout <= 0 {
		timeout = 10
	}
	var task model.Callback
	var o model.Order
	err := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		now, tx := time.Now(), db.Statement.ConnPool
		var retryDue bool
		if err := tx.QueryRowContext(ctx, dueRetriesSQL, now).Scan(&retryDue); err != nil {
			return err
		}
		var expired int64
		if retryDue {
			result := db.Exec(expireCallbacksSQL, time.Time{}, now, maxAttempts, now, now, now)
			if result.Error != nil {
				return result.Error
			}
			expired = result.RowsAffected
		}
		var mixed bool
		read := func(query string) error {
			if !s.useFastRead() {
				var row struct {
					model.Callback
					Mixed bool
				}
				err := db.Raw(query, now, now, now, maxAttempts).Take(&row).Error
				task, mixed = row.Callback, row.Mixed
				return err
			}
			return mapNoRows(tx.QueryRowContext(ctx, query, now, now, now, maxAttempts).Scan(
				&task.OrderID, &task.SigningKeyID, &task.AttemptBase, &task.AttemptLimit,
				&task.Attempts, &task.Recoveries, &task.LastError, &mixed))
		}
		err := read(firstCallbackSQL)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// A due lease can be held for cancellation instead of retryable.
			// Commit only genuine transitions, leaving idle report caches intact.
			held := holdExpiredCallbacks(db, now)
			if held.Error != nil {
				return held.Error
			}
			if expired > 0 || held.RowsAffected > 0 {
				return nil
			}
		}
		if err != nil {
			return err
		}
		if mixed {
			if err := read(exactCallbackSQL); err != nil {
				return err
			}
		}
		if s.useFastRead() {
			var b orderScanBuf
			if err := tx.QueryRowContext(ctx, "SELECT "+orderSelectCols+" FROM orders o WHERE o.id=?", task.OrderID).Scan(b.dests()...); err != nil {
				return mapNoRows(err)
			}
			o = b.finish()
		} else if err := db.First(&o, "id=?", task.OrderID).Error; err != nil {
			return err
		}
		task.Attempts++
		if task.AttemptLimit == 0 {
			task.AttemptLimit = task.AttemptBase + maxAttempts
		}
		task.State, task.UpdatedAt = "in_flight", now
		task.LeaseUntil = now.Add(time.Duration(timeout+5) * time.Second)
		task.NextAt = task.LeaseUntil
		_, err = tx.ExecContext(ctx, `UPDATE callbacks SET state=?,updated_at=?,next_at=?,lease_until=?,
			attempts=?,attempt_limit=? WHERE order_id=?`, task.State, now, task.NextAt, task.LeaseUntil, task.Attempts, task.AttemptLimit, task.OrderID)
		return err
	})
	if err == nil && task.State == "" {
		err = gorm.ErrRecordNotFound
	}
	return &task, &o, err
}

// ReleaseCallbackAt releases the matching lease without consuming the merchant retry budget.
func (s *Store) ReleaseCallbackAt(ctx context.Context, task model.Callback, nextAt time.Time) error {
	return releaseCallbackAt(s.db.WithContext(ctx), task, nextAt).Error
}

func releaseCallbackAt(db *gorm.DB, task model.Callback, nextAt time.Time) *gorm.DB {
	return db.Model(&model.Callback{}).Where(callbackLeaseFence, task.OrderID, task.Attempts, task.LeaseUntil).
		Where("attempts > attempt_base").Updates(map[string]any{
		"attempts": task.Attempts - 1, "next_at": normalizeTime(nextAt), "lease_until": time.Time{},
		"state": gorm.Expr("CASE WHEN EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=callbacks.order_id) THEN 'merchant_review' ELSE 'queued' END"),
	})
}

// InterruptCallback returns the retry slot on shutdown. The merchant may
// already have received the request, so record the uncertainty with the lease.
func (s *Store) InterruptCallback(ctx context.Context, task model.Callback, status int) error {
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		r := releaseCallbackAt(db, task, time.Now())
		if r.Error != nil || r.RowsAffected == 0 {
			return r.Error
		}
		return insertNotifyLog(db, task, status, false, "callback_interrupted")
	})
}

func (s *Store) FinishCallback(ctx context.Context, task model.Callback, status int, ok bool, message string, delay time.Duration) error {
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		now := time.Now()
		r, err := db.Statement.ConnPool.ExecContext(ctx, `UPDATE callbacks SET last_error=?,next_at=?,lease_until=?,updated_at=?,
			delivered_at=CASE WHEN ? THEN ? END,
			state=CASE WHEN ? THEN 'delivered'
				WHEN EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=callbacks.order_id) THEN 'merchant_review'
				WHEN ? THEN 'exhausted' ELSE 'queued' END WHERE `+callbackLeaseFence,
			message, now.Add(delay), time.Time{}, now, ok, now, ok, task.AttemptLimit > 0 && task.Attempts >= task.AttemptLimit,
			task.OrderID, task.Attempts, task.LeaseUntil)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n == 0 {
			return err
		}
		return insertNotifyLog(db, task, status, ok, message)
	})
}

func insertNotifyLog(db *gorm.DB, task model.Callback, status int, ok bool, message string) error {
	_, err := db.Statement.ConnPool.ExecContext(txCtx(db), `INSERT INTO notify_logs
		(order_id,attempt,status_code,success,error,created_at) VALUES(?,?,?,?,?,?)`,
		task.OrderID, task.Attempts, status, ok, message, time.Now())
	return err
}

func (s *Store) ScanResult(ctx context.Context, provider string, end time.Time, scanErr error) error {
	if strings.TrimSpace(provider) == "" {
		return errors.New("收款平台不能为空")
	}
	if scanErr != nil {
		_, err := s.db.Statement.ConnPool.ExecContext(ctx, `INSERT INTO scan_cursors(provider,last_error) VALUES(?,?)
			ON CONFLICT(provider) DO UPDATE SET last_error=excluded.last_error`, provider, scanErr.Error())
		return err
	}
	// Sample the clock after acquiring the writer. A scan that completed while
	// we waited may already have advanced coverage beyond our start time.
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if err := checkScanGeneration(ctx, db.Statement.ConnPool); err != nil {
			return err
		}
		now := time.Now()
		if end.IsZero() || end.After(now) {
			return errors.New("扫描结束时间无效")
		}
		// Keep newer coverage unless it lies beyond the current clock after a rollback.
		_, err := db.Statement.ConnPool.ExecContext(ctx, `INSERT INTO scan_cursors(provider,scanned_until,last_success,last_error)
		VALUES(?,?,?,'') ON CONFLICT(provider) DO UPDATE SET last_success=excluded.last_success,last_error='',
		scanned_until=CASE WHEN litepay_instant(scanned_until) BETWEEN litepay_instant(excluded.scanned_until)
			AND litepay_instant(excluded.last_success) THEN scanned_until ELSE excluded.scanned_until END`,
			provider, normalizeTime(end), now)
		return err
	})
}

// ProviderStat records completed collection outcomes per provider, excluding expired and canceled orders.
type ProviderStat struct {
	Paid   int64
	Failed int64
}
