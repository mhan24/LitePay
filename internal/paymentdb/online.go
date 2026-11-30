package paymentdb

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"modernc.org/libc"
	sqlite3 "modernc.org/sqlite/lib"
)

// The gateway's pinned SQL driver uses this very SQLite library, but does not
// expose its online backup API. Open our own handles and never inspect driver internals.
func onlineCopy(ctx context.Context, srcURI, dstURI string) (err error) {
	tls := libc.NewTLS()
	defer tls.Close()
	open := func(name string, flags int32) (uintptr, error) {
		str, err := libc.CString(name)
		if err != nil {
			return 0, err
		}
		defer libc.Xfree(tls, str)
		ptr := libc.Xcalloc(tls, 1, strconv.IntSize/8)
		if ptr == 0 {
			return 0, problem("SQLite handle allocation failed")
		}
		defer libc.Xfree(tls, ptr)
		rc := sqlite3.Xsqlite3_open_v2(tls, str, ptr, flags|sqlite3.SQLITE_OPEN_URI, 0)
		db := libc.AtomicLoadPUintptr(ptr)
		if rc != sqlite3.SQLITE_OK {
			if db != 0 {
				sqlite3.Xsqlite3_close_v2(tls, db)
			}
			return 0, problem(fmt.Sprintf("SQLite open failed (%d)", rc))
		}
		return db, nil
	}
	src, err := open(srcURI, sqlite3.SQLITE_OPEN_READONLY)
	if err != nil {
		return err
	}
	defer sqlite3.Xsqlite3_close_v2(tls, src)
	// Keep the same committed WAL snapshot across page batches. Without the
	// read transaction, a busy gateway can restart the backup on every commit.
	begin, err := libc.CString("PRAGMA busy_timeout=20000; BEGIN; PRAGMA schema_version")
	if err != nil {
		return err
	}
	defer libc.Xfree(tls, begin)
	if rc := sqlite3.Xsqlite3_exec(tls, src, begin, 0, 0, 0); rc != sqlite3.SQLITE_OK {
		return problem(fmt.Sprintf("SQLite backup read transaction failed (%d)", rc))
	}
	dst, err := open(dstURI, sqlite3.SQLITE_OPEN_READWRITE)
	if err != nil {
		return err
	}
	defer sqlite3.Xsqlite3_close_v2(tls, dst)
	name, err := libc.CString("main")
	if err != nil {
		return err
	}
	defer libc.Xfree(tls, name)
	backup := sqlite3.Xsqlite3_backup_init(tls, dst, name, src, name)
	if backup == 0 {
		return problem(fmt.Sprintf("SQLite backup initialization failed (%d)", sqlite3.Xsqlite3_errcode(tls, dst)))
	}
	defer func() {
		if rc := sqlite3.Xsqlite3_backup_finish(tls, backup); err == nil && rc != sqlite3.SQLITE_OK {
			err = problem(fmt.Sprintf("SQLite backup finalization failed (%d)", rc))
		}
	}()
	for {
		if err = ctx.Err(); err != nil {
			return err
		}
		switch rc := sqlite3.Xsqlite3_backup_step(tls, backup, 256); rc {
		case sqlite3.SQLITE_DONE:
			return nil
		case sqlite3.SQLITE_OK:
		case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(10 * time.Millisecond):
			}
		default:
			return problem(fmt.Sprintf("SQLite backup step failed (%d)", rc))
		}
	}
}
