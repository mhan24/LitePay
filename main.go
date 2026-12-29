// LitePay: a BEpusdt gateway for exchange payments.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"litepay/internal/config"
	"litepay/internal/notify"
	"litepay/internal/server"
	"litepay/internal/settings"
	"litepay/internal/store"
	"litepay/internal/worker"
)

func main() {
	if err := run(); err != nil {
		slog.Error("LitePay 停止", "error", err)
		os.Exit(failureExitCode(err))
	}
}

func failureExitCode(err error) int {
	if errors.Is(err, store.ErrRotationCleanupPending) {
		return 3
	}
	return 1
}

func run() error {
	cfgPath := flag.String("config", "config.yaml", "启动配置路径")
	recoverReason := flag.String("recover-reason", "", "手工恢复数据库后填写原因，生成新的取消核对代际")
	rotateFrom := flag.String("rotate-master-key-from", "", "离线轮换主密钥：旧密钥文件；新密钥通过正常配置提供，成功后退出")
	if err := flag.CommandLine.Parse(os.Args[1:]); err != nil {
		return err
	}
	if flag.NArg() != 0 {
		return errors.New("命令只接受命名选项，请检查 -config 和维护参数")
	}
	var emptyFlag string
	flag.Visit(func(f *flag.Flag) {
		if strings.TrimSpace(f.Value.String()) == "" {
			emptyFlag = f.Name
		}
	})
	if emptyFlag != "" {
		return errors.New("-" + emptyFlag + " 不能为空")
	}
	if strings.TrimSpace(*rotateFrom) != "" && strings.TrimSpace(*recoverReason) != "" {
		return errors.New("-rotate-master-key-from 与 -recover-reason 不能同时使用")
	}
	// SQLite and configuration files created by this process are private by default.
	syscall.Umask(0077)
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	level := slog.LevelInfo
	switch strings.ToLower(strings.TrimSpace(cfg.LogLevel)) {
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level})))
	if strings.TrimSpace(*rotateFrom) != "" {
		oldKey, err := store.LoadMasterKeyFromFile(strings.TrimSpace(*rotateFrom), cfg.Server.Production)
		if err != nil {
			return err
		}
		newKey, err := store.ResolveMasterKey(cfg.Server.MasterKeyFile, cfg.Server.Production)
		if err != nil {
			return err
		}
		if err := store.RotateDatabaseMasterKey(context.Background(), cfg.Database.Path, oldKey, newKey); err != nil {
			return err
		}
		slog.Info("主密钥轮换成功，请使用新密钥启动服务")
		return nil
	}
	openDatabase := store.Open
	if strings.TrimSpace(*recoverReason) != "" {
		openDatabase = store.OpenExisting
	}
	st, err := openDatabase(cfg.Database.Path)
	if err != nil {
		return err
	}
	defer st.Close()
	if strings.TrimSpace(*recoverReason) != "" {
		if err = st.BeginRecovery(context.Background(), strings.TrimSpace(*recoverReason)); err != nil {
			return err
		}
	}
	mgr := settings.New(cfg, st)
	if err = mgr.Load(context.Background()); err != nil {
		return err
	}
	tg := notify.NewTelegram()
	poller := worker.NewPoller(mgr, st)
	poller.SetAlertHook(func(key, text string) {
		tg.SendAlert(mgr.Get(), key, 15*time.Minute, text)
	})
	notifier := worker.NewNotifier(mgr, st)
	notifier.SetAlertHook(func(key, text string) {
		tg.SendAlert(mgr.Get(), key, 5*time.Minute, text)
	})
	engine, err := server.New(mgr, st, poller)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.Server.Addr)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.Info("LitePay 已监听", "addr", ln.Addr().String())
	var workers sync.WaitGroup
	for _, runFn := range []func(context.Context){poller.Run, notifier.Run} {
		workers.Go(func() { runFn(ctx) })
	}
	srv := &http.Server{Addr: cfg.Server.Addr, Handler: engine, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 45 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 64 << 10}
	failures := make(chan error, 1)
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		err := srv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			failures <- err
		}
		stop()
	}()
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = srv.Shutdown(shutdown)
	if err != nil {
		_ = srv.Close()
	}
	<-serverDone
	workers.Wait()
	select {
	case failure := <-failures:
		return failure
	default:
		return err
	}
}
