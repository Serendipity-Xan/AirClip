package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"airclip/server/internal/api"
	"airclip/server/internal/config"
	"airclip/server/internal/protocol"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	cfg, err := config.Load(os.Args[1:])
	if err != nil {
		logger.Error("failed to load configuration", "err", err)
		os.Exit(1)
	}

	if cfg.TokenGenerated {
		logger.Warn("AIRCLIP_TOKEN is not set; generated an ephemeral token for this session (set AIRCLIP_TOKEN in production!)",
			"token", cfg.Token)
	}

	srv, err := api.NewServer(cfg, logger)
	if err != nil {
		logger.Error("failed to initialize airclip server", "err", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv.StartCleaner(ctx)

	httpServer := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       120 * time.Second,
		// ReadTimeout and WriteTimeout intentionally left at 0 to support
		// long-lived WebSocket connections and large streaming file relays.
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("airclip-server listening",
			"version", protocol.Version,
			"listen", cfg.Listen,
			"base_path", cfg.BasePath,
			"data_dir", cfg.DataDir,
			"max_offline_file_bytes", cfg.MaxOfflineFileBytes,
			"max_offline_total_bytes", cfg.MaxOfflineTotalBytes,
			"offline_ttl", cfg.OfflineTTL.String(),
		)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			logger.Error("http server error", "err", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("shutdown signal received, draining server...")
		srv.Shutdown()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			logger.Error("graceful shutdown error", "err", err)
		}
		logger.Info("airclip-server stopped cleanly")
	}
}
