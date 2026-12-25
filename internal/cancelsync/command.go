package cancelsync

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"
)

func systemdNotify(message string) {
	address := os.Getenv("NOTIFY_SOCKET")
	if address == "" {
		return
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: address, Net: "unixgram"})
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	_, _ = conn.Write([]byte(message))
}

type options struct {
	database, state, gateway, reviewMissing, reviewConflict, reason string
	once, report, rescan                                            bool
}

func parseOptions(args []string, stderr io.Writer) (options, error) {
	var opt options
	fs := flag.NewFlagSet("litepay-cancel-sync", flag.ContinueOnError)
	fs.SetOutput(stderr)
	envName := fs.String("database-url-env", "", "environment variable containing the PostgreSQL connection URL")
	fs.StringVar(&opt.database, "database", "", "merchant SQLite database")
	fs.StringVar(&opt.state, "state", "", "persistent cancellation journal")
	fs.StringVar(&opt.gateway, "gateway", "", "gateway HTTPS origin")
	fs.StringVar(&opt.reviewMissing, "review-missing", "", "trade ID of a missing order to review")
	fs.StringVar(&opt.reviewConflict, "review-conflict", "", "trade ID of a paid conflict to review")
	fs.StringVar(&opt.reason, "reason", "", "factual review reason")
	fs.BoolVar(&opt.once, "once", false, "run one synchronization cycle")
	fs.BoolVar(&opt.report, "report-health", false, "send signed health reports")
	fs.BoolVar(&opt.rescan, "rescan-history", false, "restart bounded historical discovery")
	if err := fs.Parse(args); err != nil {
		return opt, err
	}
	used := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { used[f.Name] = true })
	if fs.NArg() != 0 || used["database"] == used["database-url-env"] {
		return opt, errors.New("specify one database source")
	}
	if used["database-url-env"] {
		opt.database = os.Getenv(*envName)
	}
	pg := isPostgresURL(opt.database)
	if strings.TrimSpace(opt.database) == "" || pg != used["database-url-env"] {
		return opt, errors.New("use --database for SQLite or --database-url-env for a PostgreSQL URL")
	}
	if strings.TrimSpace(opt.state) == "" || opt.state == ":memory:" || strings.HasPrefix(opt.state, "file:") {
		return opt, errors.New("state requires a persistent filesystem path")
	}
	if used["review-missing"] && used["review-conflict"] {
		return opt, errors.New("choose a single review operation")
	}
	if used["review-missing"] || used["review-conflict"] {
		if err := reviewInputs(opt.reviewMissing+opt.reviewConflict, strings.TrimSpace(opt.reason)); err != nil {
			return opt, err
		}
	}
	origin, err := parseGatewayOrigin(opt.gateway)
	if err != nil || origin.scheme != "https" || origin.port != "" {
		return opt, errors.New("gateway must be an HTTPS origin")
	}
	opt.gateway = origin.String()
	if !pg {
		if err := checkSeparateFiles(opt.database, opt.state); err != nil {
			return opt, err
		}
	}
	return opt, nil
}

func Command(ctx context.Context, args []string, stderr io.Writer) int {
	opt, err := parseOptions(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	db, err := OpenJournal(ctx, opt.state)
	if err != nil {
		fmt.Fprintln(stderr, "open cancellation journal:", err)
		return 1
	}
	defer db.Close()
	opt.gateway, err = journalGateway(ctx, db, opt.gateway)
	if err != nil {
		fmt.Fprintln(stderr, "resolve gateway in cancellation journal:", err)
		return 1
	}
	if opt.rescan {
		if err := resetDiscovery(ctx, db, opt.gateway); err != nil {
			fmt.Fprintln(stderr, "could not reset discovery")
			return 1
		}
	}
	if opt.reviewMissing != "" || opt.reviewConflict != "" {
		src, err := OpenSource(ctx, opt.database)
		if err == nil {
			defer src.Close()
			r := NewRunner(src, db, opt.gateway, nil)
			if opt.reviewMissing != "" {
				err = r.ReviewMissing(ctx, opt.reviewMissing, opt.reason)
			} else {
				err = r.ReviewConflict(ctx, opt.reviewConflict, opt.reason)
			}
		}
		if err != nil {
			fmt.Fprintln(stderr, "review failed; verify merchant cancellation, gateway recovery generation and refund evidence")
			return 1
		}
		return 0
	}
	systemdNotify("READY=1")
	for ctx.Err() == nil {
		success, err := opt.cycle(ctx, db)
		// The service is responsive even when upstream access fails. The
		// separate signed report and last_success still require a healthy sync.
		systemdNotify("WATCHDOG=1")
		if err != nil && ctx.Err() == nil {
			fmt.Fprintln(stderr, "synchronization failed; check database access and gateway connectivity")
		}
		if opt.once {
			if !success {
				return 1
			}
			return 0
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
	if opt.once {
		return 1
	}
	return 0
}

// Reopen the read-only source on every pass so a merchant database restored by
// replacement is observed without restarting the daemon.
func (o options) cycle(ctx context.Context, db *sql.DB) (bool, error) {
	src, err := OpenSource(ctx, o.database)
	if err != nil {
		_, writeErr := db.ExecContext(ctx, `INSERT INTO health(id,last_attempt,last_success) VALUES(1,?,0) ON CONFLICT(id) DO UPDATE SET last_attempt=excluded.last_attempt`, seconds(time.Now()))
		return false, errors.Join(err, writeErr)
	}
	defer src.Close()
	if os.Getenv("NOTIFY_SOCKET") != "" {
		// A large discovery pass can span the service's 45 s watchdog.
		// Feed it on actual progress, never from an independent timer
		// that could conceal a stuck database call.
		last := time.Now()
		src.onQuery = func() {
			if time.Since(last) >= 10*time.Second {
				systemdNotify("WATCHDOG=1")
				last = time.Now()
			}
		}
	}
	return NewRunner(src, db, o.gateway, nil).Cycle(ctx, o.report)
}
