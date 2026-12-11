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

	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/logrelay"
)

// runLogRelay is the `-logrelay` mode: the separate container that holds the Docker socket
// and streams the bot's logs, and nothing else, to the panel.
func runLogRelay() error {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	r := &logrelay.Relay{
		Socket:    envOr("DOCKER_SOCKET", "/var/run/docker.sock"),
		Service:   os.Getenv("LOG_RELAY_SERVICE"),
		Container: os.Getenv("LOG_RELAY_CONTAINER"),
		Log:       log,
	}
	if r.Service == "" && r.Container == "" {
		return fmt.Errorf("set LOG_RELAY_SERVICE (the bot's Swarm service, e.g. mensa-telegram-bot_mensa-bot)")
	}
	// The image sets HTTP_ADDR=:8081 for the panel: the relay's deployment must set
	// HTTP_ADDR=:8082 (so the image's -healthcheck probes the right port too).
	addr := envOr("HTTP_ADDR", ":8082")
	if addr == ":8081" {
		return fmt.Errorf("HTTP_ADDR is :8081, the panel's port: set HTTP_ADDR=:8082 for the log relay")
	}
	srv := &http.Server{Addr: addr, Handler: r.Handler(), ReadHeaderTimeout: 5 * time.Second}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	go func() {
		<-ctx.Done()
		sctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		srv.Shutdown(sctx)
	}()
	log.Info("log relay listening", "addr", addr, "service", r.Service, "container", r.Container)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
