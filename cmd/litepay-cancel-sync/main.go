// Command litepay-cancel-sync reconciles merchant cancellations with LitePay.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"litepay/internal/cancelsync"
)

func main() {
	syscall.Umask(0077)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cancelsync.Command(ctx, os.Args[1:], os.Stderr)
	stop()
	os.Exit(code)
}
