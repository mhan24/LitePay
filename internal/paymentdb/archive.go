package paymentdb

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

var journals = []string{"-wal", "-shm", "-journal"}
var databaseFiles = []string{"", ".json", "-wal", "-shm", "-journal"}

func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func requireUnused(path string, suffixes []string) error {
	for _, s := range suffixes {
		found, err := exists(path + s)
		if err != nil {
			return err
		}
		if found {
			return fmt.Errorf("destination database or side files already exist: %w", os.ErrExist)
		}
	}
	return nil
}

func destination(source, out string) (string, error) {
	path, err := filepath.Abs(out)
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	dir, err := canonical(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	path = filepath.Join(dir, filepath.Base(path))
	for _, suffix := range []string{"", ".json", "-wal", "-shm", "-journal", ".lock"} {
		if path == source+suffix {
			return "", problem("destination overlaps source database or side files")
		}
	}
	return path, nil
}

// Operator-selected database and manifest paths must never block on a FIFO.
func openRegular(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // #nosec G304 -- operator specifies local paths.
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = problem("expected a regular database or manifest file")
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

func syncPath(path string) error {
	f, err := openRegular(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

type cancelReader struct {
	ctx  context.Context
	file *os.File
}

func (r cancelReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.file.Read(p)
}

func fileDigest(ctx context.Context, path string) (string, error) {
	f, err := openRegular(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, cancelReader{ctx, f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func readManifest(source string) ([]byte, error) {
	f, err := openRegular(source + ".json")
	if errors.Is(err, os.ErrNotExist) {
		return nil, problem("backup manifest is required")
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// Historical manifests contain a checksum and at most a few dozen counters.
	const maxManifest = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, maxManifest+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxManifest {
		return nil, problem("backup manifest exceeds 1 MiB")
	}
	var fields map[string]json.RawMessage
	var digest string
	if json.Unmarshal(data, &fields) != nil || json.Unmarshal(fields["sha256"], &digest) != nil || len(digest) != sha256.Size*2 {
		return nil, problem("invalid backup manifest")
	}
	sum, err := hex.DecodeString(digest)
	if err != nil {
		return nil, problem("invalid backup checksum")
	}
	return sum, nil
}

// Reject live pages which were not covered by the archive's manifest.
func checkArchiveJournals(source string) error {
	for _, s := range []string{"-wal", "-journal"} {
		f, err := os.Lstat(source + s)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !f.Mode().IsRegular() || f.Size() != 0 {
			return problem("backup has SQLite side files outside its manifest")
		}
	}
	return nil
}

func copyArchive(ctx context.Context, src, dst string) error {
	want, err := readManifest(src)
	if err != nil {
		return err
	}
	if err = checkArchiveJournals(src); err != nil {
		return err
	}
	from, err := openRegular(src)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600) // #nosec G304 -- file is inside our private staging directory.
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(to, h), cancelReader{ctx, from})
	if err = errors.Join(err, to.Close()); err != nil {
		return err
	}
	if err = checkArchiveJournals(src); err != nil {
		return err
	}
	if !bytes.Equal(h.Sum(nil), want) {
		return problem("backup checksum mismatch")
	}
	return normalizeJournal(ctx, dst)
}

func Check(ctx context.Context, path string) (Result, error) {
	source, err := canonical(path)
	if err != nil {
		return Result{}, err
	}
	archived, err := exists(source + ".json")
	if err != nil {
		return Result{}, err
	}
	if !archived {
		return validate(ctx, source)
	}
	dir, err := os.MkdirTemp("", "litepay-backup-check-")
	if err != nil {
		return Result{}, err
	}
	defer os.RemoveAll(dir)
	staged := filepath.Join(dir, "backup.db")
	if err = copyArchive(ctx, source, staged); err != nil {
		return Result{}, err
	}
	return validate(ctx, staged)
}

func prepareTarget(path, output string) (string, string, error) {
	source, err := canonical(path)
	if err != nil {
		return "", "", err
	}
	target, err := destination(source, output)
	return source, target, err
}

func Snapshot(ctx context.Context, path, output string) (Result, error) {
	source, target, err := prepareTarget(path, output)
	if err != nil {
		return Result{}, err
	}
	if err = requireUnused(target, databaseFiles); err != nil {
		return Result{}, err
	}
	dir, err := os.MkdirTemp(filepath.Dir(target), ".litepay-backup-")
	if err != nil {
		return Result{}, err
	}
	defer os.RemoveAll(dir)
	staged := filepath.Join(dir, "backup.db")
	archived, err := exists(source + ".json")
	if err != nil {
		return Result{}, err
	}
	if archived {
		err = copyArchive(ctx, source, staged)
	} else {
		var file *os.File
		file, err = os.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600) // #nosec G304 -- file is inside our private staging directory.
		if err == nil {
			err = file.Close()
		}
		if err == nil {
			err = readonly(ctx, source, func(_ *sql.DB, dsn string) error { return onlineCopy(ctx, dsn, uri(staged, "rw", false)) })
		}
		if err == nil {
			err = normalizeJournal(ctx, staged)
		}
	}
	if err != nil {
		return Result{}, err
	}
	result, err := validate(ctx, staged)
	if err != nil {
		return Result{}, err
	}
	result.CreatedAt = time.Now().UTC().Format("2006-01-02T15:04:05.000000-07:00")
	if result.SHA256, err = fileDigest(ctx, staged); err != nil {
		return Result{}, err
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return Result{}, err
	}
	sidecar := filepath.Join(dir, "manifest.json")
	if err = os.WriteFile(sidecar, data, 0600); err != nil {
		return Result{}, err
	}
	if err = syncPath(staged); err != nil {
		return Result{}, err
	}
	if err = syncPath(sidecar); err != nil {
		return Result{}, err
	}
	return result, publish(ctx, staged, sidecar, target)
}

// All tools briefly serialize publication in the destination directory. Linking
// an already synced file is atomic and never overwrites an unrelated writer.
func publish(ctx context.Context, staged, manifest, target string) error {
	dir, err := os.Open(filepath.Dir(target))
	if err != nil {
		return err
	}
	defer dir.Close()
	for {
		err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = requireUnused(target, databaseFiles); err != nil {
		return err
	}
	if manifest != "" {
		if err = os.Link(manifest, target+".json"); err != nil {
			return err
		}
		err = dir.Sync()
		// A gateway that passed its manifest check already holds the target lock.
		// Later startups see the manifest before they can create or open the database.
		if err == nil {
			lock, lockErr := openLock(target, false)
			if lockErr == nil {
				defer lock.Close()
			} else if !errors.Is(lockErr, os.ErrNotExist) {
				err = lockErr
			}
		}
	}
	if err == nil {
		err = requireUnused(target, journals)
	}
	if err == nil {
		err = os.Link(staged, target)
	}
	if err != nil {
		if manifest != "" {
			// An external writer may have replaced the manifest.
			stagedInfo, e1 := os.Stat(manifest)
			liveInfo, e2 := os.Lstat(target + ".json")
			if e1 == nil && e2 == nil && os.SameFile(stagedInfo, liveInfo) {
				err = errors.Join(err, os.Remove(target+".json"), dir.Sync())
			}
		}
		return err
	}
	return dir.Sync()
}

func Restore(ctx context.Context, path, output string) (Result, error) {
	source, target, err := prepareTarget(path, output)
	if err != nil {
		return Result{}, err
	}
	lock, err := openLock(target, true)
	if err != nil {
		return Result{}, err
	}
	defer lock.Close()
	if err = requireUnused(target, databaseFiles); err != nil {
		return Result{}, err
	}
	dir, err := os.MkdirTemp(filepath.Dir(target), ".litepay-restore-")
	if err != nil {
		return Result{}, err
	}
	defer os.RemoveAll(dir)
	staged := filepath.Join(dir, "restored.db")
	if err = copyArchive(ctx, source, staged); err != nil {
		return Result{}, err
	}
	result, err := validate(ctx, staged)
	if err != nil {
		return Result{}, err
	}
	if result.Schema >= 14 {
		restoredAt := time.Now().UTC()
		if err = resetGeneration(ctx, staged, restoredAt); err != nil {
			return Result{}, err
		}
		if result.Schema >= 16 {
			if err = reopenRestoredRefundCallbacks(ctx, staged); err != nil {
				return Result{}, err
			}
		}
		if result, err = validate(ctx, staged); err != nil {
			return Result{}, err
		}
	}
	if err = syncPath(staged); err != nil {
		return Result{}, err
	}
	return result, publish(ctx, staged, "", target)
}

func resetGeneration(ctx context.Context, path string, restoredAt time.Time) error {
	db, err := sql.Open("sqlite", uri(path, "rw", false))
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A trigger on this table could silently keep an acknowledged generation
	// or change payment records while the restore rotates the generation.
	var triggers int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='trigger' AND tbl_name='gateway_recoveries' COLLATE NOCASE").Scan(&triggers); err != nil {
		return err
	}
	if triggers != 0 {
		return problem("cannot rotate recovery generation with triggers on gateway_recoveries")
	}
	var old string
	if err = tx.QueryRowContext(ctx, "SELECT generation FROM gateway_recoveries WHERE id=1").Scan(&old); err != nil {
		return err
	}
	generation := old
	for generation == old {
		var raw [16]byte
		if _, err = rand.Read(raw[:]); err != nil {
			return err
		}
		generation = hex.EncodeToString(raw[:])
	}
	result, err := tx.ExecContext(ctx, `UPDATE gateway_recoveries
		SET generation=?, acknowledged=0, reason='SQLite backup restore', created_at=?
		WHERE id=1`, generation, restoredAt.Format("2006-01-02 15:04:05.000000-07:00"))
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed != 1 {
		return problem("could not rotate recovery generation")
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// A restore rotates the recovery generation before the gateway first opens.
// Apply the same refund hold as BeginRecovery so the restored file and drill
// report already describe the review state that startup would establish.
func reopenRestoredRefundCallbacks(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", uri(path, "rw", false))
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE callbacks AS c SET state='merchant_review'
		WHERE c.state='canceled_refunded' AND c.delivered_at IS NULL
		AND (EXISTS(SELECT 1 FROM cancellation_reviews r JOIN gateway_recoveries g ON g.id=1
			WHERE r.order_id=c.order_id AND r.state='refund_recorded' AND r.review_generation IS NOT g.generation)
		OR EXISTS(SELECT 1 FROM cancellation_reviews r CROSS JOIN gateway_recoveries g
			WHERE r.order_id=c.order_id AND g.id=1 AND r.state='refund_recorded'
			AND NOT EXISTS(SELECT 1 FROM cancellation_review_audits x
				WHERE x.review_id=r.id AND x.generation=g.generation
				AND x.refund_reference=r.refund_reference AND x.operator=r.operator AND x.reason=r.reason)))`); err != nil {
		return err
	}
	return tx.Commit()
}
