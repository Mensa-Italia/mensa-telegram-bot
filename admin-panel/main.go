// Command admin-panel serves the Mensa bot's web admin panel.
//
// It is a SEPARATE service from the bot: its own module, binary, image and container. It
// imports nothing from mensa-bot-refactor, so neither can break the other's build, and a
// crash or a bad deploy of one leaves the other running. They share only:
//   - Postgres: the panel READS the bot's tables and keeps its own in the admin_panel schema;
//   - the bot token: the panel only calls sendMessage, never getUpdates (that is the bot's).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/botlogs"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/broadcast"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/config"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/store"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/tg"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/trends"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/web"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "-healthcheck" {
		os.Exit(runHealthcheck())
	}
	if len(os.Args) > 1 && os.Args[1] == "-logrelay" {
		if err := runLogRelay(); err != nil {
			slog.Error("log relay stopped", "error", err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		slog.Error("admin panel stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	if err := config.ExpandFileSecrets(); err != nil {
		return fmt.Errorf("resolving file secrets: %w", err)
	}
	level := slog.LevelInfo
	if os.Getenv("LOG_LEVEL") == "debug" {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	st, err := store.Open(ctx, cfg.DSN)
	if err != nil {
		return fmt.Errorf("opening the database: %w", err)
	}
	defer st.Close()

	var sender tg.Sender
	if cfg.BotToken != "" {
		sender = tg.New(cfg.BotToken)
	}
	if cfg.DevLogLinks {
		log.Warn("DEV_LOG_LINKS is on: sign-in links are logged, not sent. Never use this in production.")
		if sender == nil {
			log.Warn("no BOT_TOKEN: broadcasts and test sends are only logged")
			sender = tg.LogSender{Log: log.Info, Delay: 20 * time.Millisecond}
		}
	}

	worker := (&broadcast.Worker{Pool: st.Pool, Sender: sender, PerSecond: cfg.BroadcastPerSecond, Log: log}).Init()
	go worker.Run(ctx)
	go trends.Run(ctx, st.Pool, log)

	srv := &web.Server{
		Store: st, Sender: sender, Admins: cfg.Admins, PublicURL: cfg.PublicURL,
		DevLogLinks: cfg.DevLogLinks, Broadcaster: worker, Log: log,
	}
	if cfg.LogRelayURL != "" {
		srv.Logs = &botlogs.Client{BaseURL: cfg.LogRelayURL}
	}

	httpSrv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Info("admin panel listening", "addr", cfg.HTTPAddr, "public_url", cfg.PublicURL, "admins", len(cfg.Admins))
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	return httpSrv.Shutdown(shutdownCtx)
}
