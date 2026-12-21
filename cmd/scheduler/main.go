package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/khoipn21/appointment/internal/httpapi"
	"github.com/khoipn21/appointment/internal/notify"
	"github.com/khoipn21/appointment/internal/scheduler"
)

func main() {
	demo := flag.Bool("demo", false, "enable the public synthetic customer identities")
	listen := flag.String("listen", "127.0.0.1:8080", "HTTP listen address")
	mailpit := flag.String("mailpit", "127.0.0.1:1025", "local Mailpit SMTP address")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if !*demo {
		logger.Error("this scheduler requires -demo; do not use real customer data")
		os.Exit(1)
	}
	if err := run(*listen, *mailpit, logger); err != nil {
		logger.Error(err.Error())
		os.Exit(1)
	}
}

func run(listen, mailpit string, logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return errors.New("invalid DATABASE_URL")
	}
	cfg.MaxConns = 12
	cfg.ConnConfig.ConnectTimeout = 3 * time.Second
	cfg.PingTimeout = time.Second
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return errors.New("cannot create database pool")
	}
	defer pool.Close()
	startup, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = pool.Ping(startup)
	cancel()
	if err != nil {
		return errors.New("cannot connect to the scheduler database")
	}

	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return errors.New("cannot open HTTP listener")
	}
	server := &http.Server{
		Handler:           httpapi.New(scheduler.New(pool), pool, logger),
		ErrorLog:          log.New(httpErrorLog{logger}, "", 0),
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    16 << 10,
	}
	logger.Info("demo scheduler listening", "address", listener.Addr().String())
	var tasks sync.WaitGroup
	tasks.Go(func() { notify.Run(ctx, pool, mailpit, logger) })
	var serveErr error
	tasks.Go(func() {
		serveErr = server.Serve(listener)
		stop() // An unexpected listener failure must also stop the worker.
	})

	<-ctx.Done()
	// Give active requests their own drain window, independent of worker cancellation.
	drain, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	drainErr := server.Shutdown(drain)
	if drainErr != nil {
		if err := server.Close(); err != nil {
			logger.Error("failed to close HTTP listener")
		}
	}
	tasks.Wait()
	if !errors.Is(serveErr, http.ErrServerClosed) {
		return errors.New("HTTP server stopped unexpectedly")
	}
	if drainErr != nil {
		return errors.New("HTTP shutdown required a forced close")
	}
	logger.Info("demo scheduler stopped")
	return nil
}

// net/http diagnostics can contain client addresses and handler panic values.
type httpErrorLog struct{ logger *slog.Logger }

func (w httpErrorLog) Write(p []byte) (int, error) {
	w.logger.Error("HTTP server error")
	return len(p), nil
}
