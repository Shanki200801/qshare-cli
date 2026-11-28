// Command qshare-relay is the rendezvous + fallback relay for qshare.
// It listens for HTTP/WebSocket on $PORT (default 8080).
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/Shanki200801/qshare-cli/internal/relayserver"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	cfg := relayserver.DefaultConfig()
	cfg.Logger = logger
	if v, err := strconv.Atoi(os.Getenv("PROXY_HOPS")); err == nil {
		cfg.ProxyHops = v
	}
	if v, err := strconv.ParseInt(os.Getenv("MAX_RELAY_BYTES"), 10, 64); err == nil {
		cfg.MaxRelayBytes = v
	}
	if v, err := strconv.Atoi(os.Getenv("JOINS_PER_MIN")); err == nil {
		cfg.JoinsPerMin = v // 0 disables
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := relayserver.New(cfg)
	srv.StartJanitor(ctx)
	hs := &http.Server{
		Addr:              ":" + port,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		hs.Shutdown(shutdown)
	}()
	logger.Info("qshare relay listening", "port", port, "proxy_hops", cfg.ProxyHops, "max_relay_bytes", cfg.MaxRelayBytes)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("server failed", "err", err)
		os.Exit(1)
	}
}
