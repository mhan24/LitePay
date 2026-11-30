// litepay-db performs offline integrity checks, online snapshots and restores to new paths.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"litepay/internal/paymentdb"
)

func main() {
	syscall.Umask(0077)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	usage := func() {
		fmt.Fprintln(stderr, "usage: litepay-db {check|drill} --database PATH")
		fmt.Fprintln(stderr, "       litepay-db {backup|restore} --database PATH --output NEW_PATH")
	}
	fs := flag.NewFlagSet("litepay-db", flag.ContinueOnError)
	fs.Usage = usage
	fs.SetOutput(stderr)
	database := fs.String("database", "", "source database or backup archive")
	out := fs.String("output", "", "new backup or restoration path")
	// The historical CLI accepts flags before and after the command.
	err := fs.Parse(args)
	var command string
	if err == nil && fs.NArg() > 0 {
		command = fs.Arg(0)
		err = fs.Parse(fs.Args()[1:])
	}
	if err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	writesOutput := command == "backup" || command == "restore"
	if *database == "" || fs.NArg() != 0 || writesOutput != (*out != "") {
		usage()
		return 2
	}
	var result paymentdb.Result
	switch command {
	case "check":
		result, err = paymentdb.Check(ctx, *database)
	case "backup":
		result, err = paymentdb.Snapshot(ctx, *database, *out)
	case "restore":
		result, err = paymentdb.Restore(ctx, *database, *out)
	case "drill":
		result, err = paymentdb.Drill(ctx, *database)
	default:
		usage()
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "payment database operation failed:", paymentdb.Diagnostic(err))
		return 1
	}
	if err = json.NewEncoder(stdout).Encode(result); err != nil {
		return 1
	}
	return 0
}
