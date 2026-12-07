// Package store owns payment invariants. Every claim, including reference inquiries,
// passes through Process in one SQLite transaction.
package store

import (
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
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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
	stmts        readStmts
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

func Open(path string) (*Store, error) {
	return openStore(path, false)
}

// OpenExisting opens a persisted payment database for recovery or key rotation.
func OpenExisting(path string) (*Store, error) {
	return openStore(path, true)
}

func openStore(path string, requireExisting bool) (*Store, error) {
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
		for _, pragma := range []string{"foreign_keys(1)", "busy_timeout(5000)", "secure_delete(1)", "journal_mode(WAL)", "synchronous(NORMAL)", "cache_size(-32000)", "temp_store(MEMORY)"} {
			options.Add("_pragma", pragma)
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
		PrepareStmt:            true,
		PrepareStmtMaxSize:     512,
		PrepareStmtTTL:         time.Hour * 24 * 365 * 10, // Match GORM's noEvictionTTL to avoid its leaked background janitor goroutine.
		SkipDefaultTransaction: true,
	})
	if err != nil {
		return nil, errors.Join(err, sqlDB.Close())
	}
	pool := &trackedConnPool{ConnPool: db.ConnPool, sqlDB: sqlDB, writeGen: &st.writeGen, inWriteTx: &st.inWriteTx}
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
		st.stmts.closeAll()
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
	if err = runSchemaMigrations(db, version, schemaMigrations); err != nil {
		return fail(err)
	}
	// These are also restart repairs: version gates alone leave missing payment
	// instructions, confirmation work and expiry scheduling unrecoverable.
	if err = db.Transaction(func(tx *gorm.DB) error {
		for _, repair := range []func(*gorm.DB) error{migratePaymentAttempts, backfillConfirmationTasks, initializeExpiryAndSelection} {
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
	currentSchemaVersion = 17
)

type schemaMigration struct {
	version int
	apply   func(db *gorm.DB) error
}

func autoMigrateSchema(db *gorm.DB) error {
	return db.AutoMigrate(
		&model.Order{}, &model.Slot{}, &model.Transaction{}, &model.Callback{}, &model.NotifyLog{},
		&model.ScanCursor{}, &model.Setting{}, &model.Credential{}, &model.ConfirmationTask{},
		&model.TONScanCheckpoint{}, &model.CallbackRecovery{}, &model.PaymentAttempt{}, &model.SigningKey{},
		&model.PaymentRecovery{}, &model.HistoricalScan{}, &model.IntegrationHealth{}, &model.HistoryCoverage{},
		&model.GatewayRecovery{}, &model.CancellationIntent{}, &model.CancellationReview{}, &model.CancellationReviewAudit{},
	)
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
	}
	return version, nil
}

func runSchemaMigrations(db *gorm.DB, version int, steps []schemaMigration) error {
	if version == 0 {
		if err := db.Transaction(func(tx *gorm.DB) error {
			if err := autoMigrateSchema(tx); err != nil {
				return err
			}
			return tx.Exec(fmt.Sprintf("PRAGMA user_version=%d", currentSchemaVersion)).Error
		}); err != nil {
			return err
		}
	} else {
		for _, step := range steps {
			if version >= step.version {
				continue
			}
			if err := db.Transaction(func(tx *gorm.DB) error {
				if err := autoMigrateSchema(tx); err != nil {
					return err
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
			version = step.version
		}
		if err := autoMigrateSchema(db); err != nil {
			return err
		}
	}
	// Every due-time query targets undelivered callbacks. The partial index above
	// replaces the old index that kept every successful delivery in the hot queue.
	if err := db.Exec("DROP INDEX IF EXISTS idx_callbacks_next_at").Error; err != nil {
		return err
	}
	if err := db.Exec("CREATE INDEX IF NOT EXISTS idx_callbacks_due_day ON callbacks(" + callbackDueKey + ") WHERE " + callbackPendingSQL).Error; err != nil {
		return err
	}
	for _, idx := range []string{
		"CREATE INDEX IF NOT EXISTS idx_orders_status_provider ON orders(status, provider) WHERE status='PAID' AND provider<>''",
		"CREATE INDEX IF NOT EXISTS idx_orders_status_id ON orders(status, id DESC)",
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
	s.stmts.closeAll()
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
	s.stmts.closeAll()
	s.cache.clearAll()
	if p, ok := s.db.ConnPool.(*trackedConnPool); ok {
		if ps, ok := p.ConnPool.(*gorm.PreparedStmtDB); ok {
			ps.Close()
		}
	}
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
func txCtx(db *gorm.DB) context.Context {
	if db.Statement != nil && db.Statement.Context != nil {
		return db.Statement.Context
	}
	return context.Background()
}

func (s *Store) withWriteTx(ctx context.Context, fn func(tx gorm.ConnPool) error) (err error) {
	tx, err := s.db.ConnPool.(*trackedConnPool).BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if r := recover(); r != nil {
			_ = tx.(gorm.TxCommitter).Rollback()
			panic(r)
		}
	}()
	if err = fn(tx); err != nil {
		_ = tx.(gorm.TxCommitter).Rollback()
		return err
	}
	return tx.(gorm.TxCommitter).Commit()
}

func (s *Store) Create(ctx context.Context, o model.Order) (*model.Order, error) {
	return s.CreateIfAvailable(ctx, o, nil, false)
}

// CreateIfAvailable permits only retries of terminal orders when no provider can take a payment.
func (s *Store) CreateIfAvailable(ctx context.Context, o model.Order, providerErr error, requireSync bool) (*model.Order, error) {
	if strings.TrimSpace(o.TradeNo) == "" || strings.TrimSpace(o.OutTradeNo) == "" || o.OriginUnits <= 0 || o.ExpiresAt.IsZero() {
		return nil, errors.New("订单缺少必要参数")
	}
	o.ExpiresAt = normalizeTime(o.ExpiresAt)
	err := s.withWriteTx(ctx, func(tx gorm.ConnPool) error {
		if err := checkPaymentAdmissionPool(ctx, tx, requireSync); err != nil {
			return err
		}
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
			if err := tx.QueryRowContext(ctx, "SELECT "+orderSelectCols+" FROM orders WHERE out_trade_no=? LIMIT 1", o.OutTradeNo).Scan(b.dests()...); err != nil {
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
			if providerErr != nil && old.Status != model.Paid && old.Status != model.Canceled && old.Status != model.Expired {
				return providerErr
			}
			o = old
			return nil
		}
		if providerErr != nil {
			return providerErr
		}
		if canceled {
			return errors.New("商户订单已取消，禁止重新创建")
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
		return tx.QueryRowContext(ctx, `INSERT INTO orders(trade_no,out_trade_no,name,origin_units,rate_usd,rate_at,pay_units,precision,provider,currency,receiver,currency_limit,reselect,merchant_reselect,status,selected_at,expires_at,paid_at,notify_url,return_url,created_at,updated_at,selection_changes,last_selection_at,next_expiry_check_at,signing_key_id)
			VALUES(?,?,?,?,'',NULL,0,0,'','','',?,?,?,?,NULL,?,NULL,?,?,?,?,0,NULL,?,?) RETURNING id`,
			o.TradeNo, o.OutTradeNo, o.Name, o.OriginUnits, o.CurrencyLimit, o.Reselect, o.MerchantReselect,
			o.Status, o.ExpiresAt, o.NotifyURL, o.ReturnURL, o.CreatedAt, o.UpdatedAt, o.NextExpiryCheckAt, o.SigningKeyID,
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
		if err := checkPaymentAdmission(db, requireSync); err != nil {
			return err
		}
		var b orderScanBuf
		var attempts int64
		pool := db.Statement.ConnPool
		if err := pool.QueryRowContext(ctx, "SELECT "+orderSelectColsO+", (SELECT COUNT(*) FROM payment_attempts WHERE order_id=o.id) FROM orders o WHERE o.trade_no=? LIMIT 1", no).Scan(append(b.dests(), &attempts)...); err != nil {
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
		if o.Status == model.Ready && !o.Reselect {
			return errors.New("这笔订单不能更换付款方式。请返回收银台核对已选方式")
		}
		if o.SelectionChanges >= MaxSelectionChanges {
			return ErrSelectionLimit
		}
		if o.LastSelectionAt != nil && now.Sub(*o.LastSelectionAt) < SelectionInterval {
			return ErrSelectionThrottled
		}
		// Returning to any saved instruction reuses its amount and quote; it never allocates again.
		if attempts > 0 {
			var previous checkedAttempt
			err := checkedAttempts(db).Where("order_id = ? AND provider = ? AND currency = ? AND receiver = ?", o.ID, provider, currency, receiver).Order("a.id").Take(&previous).Error
			if err == nil {
				if !previous.Supported {
					return errors.New("无法核实之前的付款信息。请勿按旧信息转账，请联系商户核对")
				}
				if !amount.MallCompatible(previous.Units) {
					return errors.New("之前的应付金额超出可核销范围。请勿按旧金额转账，请联系商户核对")
				}
				applyAttempt(&o, previous.PaymentAttempt)
				o.Status = model.Ready
				if o.NextExpiryCheckAt.IsZero() {
					o.NextExpiryCheckAt = o.ExpiresAt.Add(LateVisibilityWindow)
				}
				o.SelectionChanges++
				o.LastSelectionAt = &now
				return db.Save(&o).Error
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}
		if attempts >= MaxPaymentAttempts {
			return errors.New("这笔订单不能再添加付款方式。请使用已经选过的方式")
		}

		q := amount.Quantum(precision)
		base := max(o.OriginUnits, minUnits)
		if base >= amount.MaxMall {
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
		o.SelectedAt, o.Status = &now, model.Ready
		o.SelectionChanges++
		o.LastSelectionAt = &now
		o.NextExpiryCheckAt = o.ExpiresAt.Add(LateVisibilityWindow)
		o.UpdatedAt = now
		if _, err = pool.ExecContext(ctx, `UPDATE orders SET rate_usd='',rate_at=NULL,provider=?,currency=?,receiver=?,precision=?,pay_units=?,selected_at=?,status=?,selection_changes=?,last_selection_at=?,next_expiry_check_at=?,updated_at=? WHERE id=?`,
			o.Provider, o.Currency, o.Receiver, o.Precision, o.PayUnits, now, o.Status, o.SelectionChanges, now, o.NextExpiryCheckAt, now, o.ID); err != nil {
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
		q := db
		if tradeNo != "" {
			q = q.Where("trade_no = ?", tradeNo)
		} else {
			q = q.Where("out_trade_no = ?", outTradeNo)
		}
		if err := q.First(&o).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) || !merchant {
				return err
			}
			if tradeNo == "" || outTradeNo == "" {
				// One identifier can replay an existing intent. A new fence requires both.
				var saved model.CancellationIntent
				if err := db.Where(&model.CancellationIntent{TradeNo: tradeNo, OutTradeNo: outTradeNo}).First(&saved).Error; err != nil {
					return err
				}
				o = model.Order{TradeNo: saved.TradeNo, OutTradeNo: saved.OutTradeNo, Status: model.Canceled}
				return nil
			}
			var occupied int64
			if e := db.Model(&model.Order{}).Where("trade_no=? OR out_trade_no=?", tradeNo, outTradeNo).Count(&occupied).Error; e != nil {
				return e
			}
			if occupied > 0 {
				return errors.New("网关订单号与商户订单号不一致")
			}
			intent := model.CancellationIntent{TradeNo: tradeNo, OutTradeNo: outTradeNo, CreatedAt: time.Now()}
			if e := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&intent).Error; e != nil {
				return e
			}
			var saved model.CancellationIntent
			if e := db.First(&saved, "out_trade_no=? OR trade_no=?", outTradeNo, tradeNo).Error; e != nil {
				return e
			}
			if saved.TradeNo != tradeNo || saved.OutTradeNo != outTradeNo {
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
			if err := collectCancellationReviews(db, o, rows[0]); err != nil {
				return err
			}
			paidConflict = true
			return nil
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
		return collectUnclaimedCancellationReceipts(db, o)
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
	err := db.Raw(`SELECT EXISTS(SELECT 1 FROM transactions WHERE provider=? AND reference=? AND event_id<>?)`,
		t.Provider, t.Reference, t.EventID).Scan(&duplicate).Error
	return duplicate, err
}

// Process records evidence and atomically consumes a unique provider event.
// expectedTrade is a restriction, never a hint that can override ownership.
func (s *Store) Process(ctx context.Context, t model.Transaction, expectedTrade string) (string, error) {
	switch t.State {
	case model.Confirmed, model.Unconfirmed, model.Ambiguous, model.Rejected:
	default:
		return "invalid_evidence", errors.New("交易状态无效")
	}
	if t.EventID == "" || (t.Provider != "binance" && t.Provider != "okx" && t.Provider != "bybit" && t.Provider != "bitget") || t.OccurredAt.IsZero() {
		return "invalid_evidence", errors.New("交易缺少可靠身份或时间")
	}
	t.OccurredAt = normalizeTime(t.OccurredAt)
	result := "unmatched"
	err := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var old model.Transaction
		e := db.Where("provider = ? AND event_id = ?", t.Provider, t.EventID).First(&old).Error
		if e == nil {
			if old.OrderID != nil {
				var o model.Order
				if e = db.First(&o, *old.OrderID).Error; e != nil {
					return e
				}
				result = "already_claimed"
				if expectedTrade != "" && o.TradeNo != expectedTrade {
					result = "other_order"
				}
				return nil
			}
			var reviewed int64
			if err := db.Model(&model.CancellationReview{}).Where("provider = ? AND event_id = ?", t.Provider, t.EventID).Count(&reviewed).Error; err != nil {
				return err
			}
			if reviewed > 0 {
				result = old.Reason
				if result == "" {
					result = old.State
				}
				return nil
			}
			if old.State == model.Ambiguous || old.State == model.Rejected {
				result = old.State
				return nil
			}
			// Bybit and Bitget use the event ID until the exchange supplies a transfer reference.
			pendingReference := old.State == model.Unconfirmed && old.Reference == old.EventID &&
				(old.Provider == "bybit" || old.Provider == "bitget") && t.Reference != ""
			if (old.State == model.Confirmed && t.State != model.Confirmed) ||
				old.Receiver != t.Receiver || old.Currency != t.Currency || old.Units != t.Units ||
				!old.OccurredAt.Equal(t.OccurredAt) || old.Assets != t.Assets ||
				(old.Reference != "" && t.Reference != old.Reference && !pendingReference) ||
				(old.MasterchainSeqno > 0 && t.MasterchainSeqno != old.MasterchainSeqno) {
				t.State = model.Ambiguous
				t.Reason = "conflicting_evidence"
			}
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
		if expectedTrade != "" && t.State == model.Confirmed && t.Units > 0 && t.Receiver != "" && (t.Currency == "USDT" || t.Currency == "USDC") {
			_, matchedOrder, matchReason, matchErr := matchAttemptAt(db, t, false, now)
			if matchErr != nil {
				return matchErr
			}
			if matchReason == "" && matchedOrder.TradeNo != expectedTrade {
				result = "other_order"
				return nil
			}
		}
		t.OrderID = nil
		t.AttemptID = nil
		if e == nil {
			t.AttemptID = old.AttemptID
			if t.State == model.Ambiguous && (old.State == model.Confirmed || old.AttemptID != nil) {
				// A late confirmed receipt can still identify the instruction for refund review.
				if old.AttemptID == nil {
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
		}
		if e = db.Save(&t).Error; e != nil {
			return e
		}
		if old.EventID != "" && (t.State == model.Ambiguous || t.State == model.Rejected) {
			if err := withholdUnsupportedSelections(db, &t); err != nil {
				return err
			}
		}
		finish := func(reason string) error { result = reason; return db.Model(&t).Update("reason", reason).Error }
		if t.State == model.Unconfirmed {
			if err := ensureConfirmationTask(db, t); err != nil {
				return err
			}
		} else {
			nextState := any("resolved")
			if t.State == model.Confirmed || t.State == model.Ambiguous {
				nextState = gorm.Expr("CASE WHEN litepay_instant(deadline) <= litepay_instant(?) THEN 'manual_review' ELSE 'resolved' END", now)
			}
			if err := db.Model(&model.ConfirmationTask{}).Where("provider = ? AND event_id = ? AND state = ?", t.Provider, t.EventID, "pending").Update("state", nextState).Error; err != nil {
				return err
			}
		}
		if t.State != model.Confirmed {
			result = t.State
			return nil
		}
		if t.Units <= 0 || t.Receiver == "" || (t.Currency != "USDT" && t.Currency != "USDC") {
			return finish("invalid_payment")
		}
		attempt, o, reason, err := matchAttemptAt(db, t, false, now)
		if err != nil {
			return err
		}
		if reason != "" {
			if reason == "additional_payment" || reason == "order_closed" && o.Status == model.Canceled {
				if err := db.Model(&t).Update("attempt_id", attempt.ID).Error; err != nil {
					return err
				}
			}
			var cancellationHeld int64
			if reason == "additional_payment" {
				if err := db.Model(&model.CancellationReview{}).Where("order_id=?", o.ID).Count(&cancellationHeld).Error; err != nil {
					return err
				}
			}
			if reason == "order_closed" && o.Status == model.Canceled || reason == "additional_payment" && cancellationHeld > 0 {
				if err := ensureCancellationReview(db, o, t); err != nil {
					return err
				}
			}
			if reason == "multiple_orders" {
				if err := db.Model(&t).Update("state", model.Ambiguous).Error; err != nil {
					return err
				}
			}
			return finish(reason)
		}
		if expectedTrade != "" && o.TradeNo != expectedTrade {
			return finish("other_order")
		}
		applyAttempt(&o, attempt)
		o.Status = model.Paid
		o.PaidAt = &now
		if e = db.Save(&o).Error; e != nil {
			return e
		}
		if e = db.Model(&t).Updates(map[string]any{"order_id": o.ID, "attempt_id": attempt.ID, "reason": "claimed"}).Error; e != nil {
			return e
		}
		if e = db.Model(&model.Slot{}).Where("order_id = ?", o.ID).Update("order_id", nil).Error; e != nil {
			return e
		}
		result = "paid"
		state := "queued"
		if !now.Before(o.ExpiresAt) {
			state = "merchant_review"
		}
		return db.Create(&model.Callback{OrderID: o.ID, SigningKeyID: o.SigningKeyID, NextAt: now, State: state}).Error
	})
	return result, err
}

// IdleReconcileInterval keeps recording late/canceled-order deposits without creating claims.
const IdleReconcileInterval = time.Minute

func (s *Store) ScanDue(ctx context.Context, provider string) (bool, error) {
	cursor, err := s.Cursor(ctx, provider)
	if err != nil {
		return false, err
	}
	if age := time.Since(cursor.LastSuccess); age < 0 || age >= IdleReconcileInterval {
		return true, nil
	}
	var due bool
	err = s.db.WithContext(ctx).Raw(`SELECT EXISTS(
		SELECT 1 FROM orders o `+settlementAttemptJoin+` WHERE o.status=? AND a.provider=?
		UNION ALL
		SELECT 1 FROM confirmation_tasks WHERE provider=? AND state='pending' AND litepay_instant(deadline)>litepay_instant(?)
	)`, model.Ready, provider, provider, time.Now()).Scan(&due).Error
	return due, err
}

// ConfirmationWait is independent of the checkout's default validity. Linked tasks live until
// the actual merchant payment window ends plus this bound; unlinked evidence gets the same bound.
const ConfirmationWait = 48 * time.Hour

func ensureConfirmationTask(db *gorm.DB, t model.Transaction) error {
	var old model.ConfirmationTask
	if err := db.Select("event_id").Where("provider = ? AND event_id = ?", t.Provider, t.EventID).Take(&old).Error; err == nil {
		return nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	q := model.ConfirmationTask{Provider: t.Provider, EventID: t.EventID, OccurredAt: t.OccurredAt, Deadline: t.OccurredAt.Add(ConfirmationWait), State: "pending"}
	a, o, reason, err := matchAttempt(db, t, true)
	if err != nil {
		return err
	}
	if reason == "" {
		q.OrderID = &o.ID
		q.Deadline = a.SettleUntil
	}
	if !time.Now().Before(q.Deadline) {
		q.State = "manual_review"
	}
	return db.Create(&q).Error
}

func backfillConfirmationTasks(db *gorm.DB) error {
	// Earlier version 8 upgrades created unlinked tasks before restoring the
	// instructions. Repair still-pending tasks only when ownership and the
	// settlement deadline agree across every matching instruction.
	now := time.Now()
	if err := db.Exec(`WITH matches AS (
		SELECT q.provider,q.event_id,MIN(a.order_id) order_id,MIN(a.settle_until) deadline
		FROM confirmation_tasks q JOIN transactions t ON t.provider=q.provider AND t.event_id=q.event_id
		JOIN payment_attempts a ON a.provider=t.provider AND a.receiver=t.receiver AND a.currency=t.currency
			AND a.units=t.units AND `+receiptInAttemptSQL+`
		JOIN orders o ON o.id=a.order_id
		WHERE q.state='pending' AND q.order_id IS NULL AND litepay_instant(q.deadline)>litepay_instant(?) AND t.state=?
		GROUP BY q.provider,q.event_id
		HAVING MIN(a.order_id)=MAX(a.order_id) AND MIN(litepay_instant(a.settle_until))=MAX(litepay_instant(a.settle_until))
			AND MAX(`+supportedAttemptSQL+`)=1 AND MIN(litepay_instant(a.settle_until))>=litepay_instant(q.deadline) AND MIN(o.status)=?
	) UPDATE confirmation_tasks AS q SET order_id=m.order_id,deadline=m.deadline
		FROM matches m WHERE q.provider=m.provider AND q.event_id=m.event_id`, now, model.Unconfirmed, model.Ready).Error; err != nil {
		return err
	}
	var rows []model.Transaction
	if err := db.Where("state = ? AND NOT EXISTS (SELECT 1 FROM confirmation_tasks q WHERE q.provider = transactions.provider AND q.event_id = transactions.event_id)", model.Unconfirmed).Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		if err := ensureConfirmationTask(db, row); err != nil {
			return err
		}
	}
	return nil
}

const pendingTimesSQL = `SELECT DISTINCT occurred_at FROM confirmation_tasks
 WHERE provider=? AND state='pending' AND litepay_instant(deadline)>litepay_instant(?)
 AND EXISTS (SELECT 1 FROM transactions t WHERE t.provider=confirmation_tasks.provider AND t.event_id=confirmation_tasks.event_id AND t.state=?)
 ORDER BY occurred_at LIMIT ? OFFSET ?`

func (s *Store) PendingTimes(ctx context.Context, provider string, offset, limit int) ([]time.Time, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := s.db.WithContext(ctx).Raw(pendingTimesSQL, provider, time.Now(), model.Unconfirmed, limit, max(offset, 0)).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var times []time.Time
	for rows.Next() {
		var at sqlitetime.Time
		if err := rows.Scan(&at); err != nil {
			return nil, err
		}
		times = append(times, at.Time)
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
	pendingErr := ""
	if recheckErr != nil {
		pendingErr = fmt.Sprint(recheckErr)
	}
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.ScanCursor{Provider: provider}).Error; err != nil {
			return err
		}
		return db.Model(&model.ScanCursor{}).Where("provider = ?", provider).Updates(map[string]any{
			"pending_at":    time.Now(),
			"pending_error": pendingErr,
		}).Error
	})
}

// Older callbacks have no recorded limit until their first reservation.
const callbackAttemptLimitSQL = "COALESCE(NULLIF(attempt_limit, 0), attempt_base + ?)"

// The partial index searches undelivered work at millisecond precision. Old
// Go-formatted timestamps sort first and are checked by their exact instant.
const callbackDueKey = "coalesce(julianday(next_at),-1)"
const callbackPendingSQL = "delivered_at IS NULL AND state NOT IN ('exhausted','merchant_review','canceled_refunded')"
const callbackDueSQL = callbackPendingSQL + " AND " + callbackDueKey + `<=julianday(?)
	AND litepay_instant(next_at)<=litepay_instant(?)
	AND (state<>'in_flight' OR litepay_instant(lease_until)<=litepay_instant(?))
	AND NOT EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=callbacks.order_id)`

// Check the budget before decoding timestamps for a backlog of untried callbacks.
const callbackExhaustedSQL = "attempts >= " + callbackAttemptLimitSQL + " AND " + callbackDueSQL

const callbackLeaseFence = "order_id=? AND attempts=? AND delivered_at IS NULL AND state='in_flight' AND litepay_instant(lease_until)=litepay_instant(?)"

func (s *Store) ReserveCallback(ctx context.Context, maxAttempts, timeout int) (*model.Callback, *model.Order, error) {
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	if timeout <= 0 {
		timeout = 10
	}
	var task model.Callback
	var o model.Order
	missing := false
	err := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		now := time.Now()
		if err := db.Model(&model.Callback{}).Where(callbackExhaustedSQL, maxAttempts, now, now, now).Updates(map[string]any{"state": "exhausted", "lease_until": time.Time{}}).Error; err != nil {
			return err
		}
		// Only paid orders are notified. Filtering here keeps a task whose order is not paid
		// from blocking the queue: it would never become deliverable and every reservation
		// would return the same row again.
		paid := db.Model(&model.Order{}).Select("1").Where("id = callbacks.order_id AND status = ?", model.Paid)
		due := db.Model(&model.Callback{}).Where(callbackDueSQL, now, now, now)
		// The due query checks the old timestamps and the reservation replaces both.
		if e := due.Omit("NextAt", "LeaseUntil").Where("attempts < "+callbackAttemptLimitSQL+" AND EXISTS (?)", maxAttempts, paid).Order(callbackDueKey + ",litepay_instant(next_at)").First(&task).Error; e != nil {
			if errors.Is(e, gorm.ErrRecordNotFound) {
				missing = true
				return nil
			}
			return e
		}
		if e := db.First(&o, task.OrderID).Error; e != nil {
			return e
		}
		task.Attempts++
		task.NextAt = now.Add(time.Duration(timeout+5) * time.Second)
		task.LeaseUntil = task.NextAt
		task.State = "in_flight"
		if task.AttemptLimit == 0 {
			task.AttemptLimit = task.AttemptBase + maxAttempts
		}
		return db.Save(&task).Error
	})
	if err == nil && missing {
		err = gorm.ErrRecordNotFound
	}
	return &task, &o, err
}

// ReleaseCallbackAt releases the matching lease without consuming the merchant retry budget.
func (s *Store) ReleaseCallbackAt(ctx context.Context, task model.Callback, nextAt time.Time) error {
	return s.db.WithContext(ctx).Model(&model.Callback{}).Where(callbackLeaseFence, task.OrderID, task.Attempts, task.LeaseUntil).Where("attempts > attempt_base").Updates(map[string]any{"attempts": max(task.Attempts-1, 0), "next_at": normalizeTime(nextAt), "lease_until": time.Time{}, "state": gorm.Expr("CASE WHEN EXISTS(SELECT 1 FROM cancellation_reviews r WHERE r.order_id=callbacks.order_id) THEN 'merchant_review' ELSE 'queued' END")}).Error
}

func (s *Store) FinishCallback(ctx context.Context, task model.Callback, status int, ok bool, message string, delay time.Duration) error {
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		now := time.Now()
		state := "queued"
		if !ok && task.Attempts >= task.AttemptLimit && task.AttemptLimit > 0 {
			state = "exhausted"
		}
		var holds int64
		if err := db.Model(&model.CancellationReview{}).Where("order_id=?", task.OrderID).Count(&holds).Error; err != nil {
			return err
		}
		if holds > 0 {
			state = "merchant_review"
		}
		updates := map[string]any{"last_error": message, "next_at": now.Add(delay), "lease_until": time.Time{}, "state": state}
		if ok {
			updates["delivered_at"] = now
			updates["state"] = "delivered"
		}
		r := db.Model(&model.Callback{}).Where(callbackLeaseFence, task.OrderID, task.Attempts, task.LeaseUntil).Updates(updates)
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected == 0 {
			return nil
		}
		return db.Create(&model.NotifyLog{OrderID: task.OrderID, Attempt: task.Attempts, StatusCode: status, Success: ok, Error: message}).Error
	})
}
func (s *Store) ScanResult(ctx context.Context, provider string, end time.Time, scanErr error) error {
	if strings.TrimSpace(provider) == "" {
		return errors.New("收款平台不能为空")
	}
	end = normalizeTime(end)
	return s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.ScanCursor{Provider: provider}).Error; err != nil {
			return err
		}
		if scanErr != nil {
			return db.Model(&model.ScanCursor{}).Where("provider = ?", provider).Update("last_error", fmt.Sprint(scanErr)).Error
		}
		now := time.Now()
		if end.IsZero() || end.After(now) {
			return errors.New("扫描结束时间无效")
		}
		var c model.ScanCursor
		if err := db.First(&c, "provider = ?", provider).Error; err != nil {
			return err
		}
		updates := map[string]any{
			"last_success": now,
			"last_error":   "",
		}
		if end.After(c.ScannedUntil) || c.ScannedUntil.After(now) {
			updates["scanned_until"] = end
		}
		return db.Model(&model.ScanCursor{}).Where("provider = ?", provider).Updates(updates).Error
	})
}

// ProviderStat records completed collection outcomes per provider, excluding expired and canceled orders.
type ProviderStat struct {
	Paid   int64
	Failed int64
}
