// pairly-fit worker — drains supabase_outbox and dispatches events to Supabase.
//
// Architecture: separate binary from cmd/api. The API only ENQUEUES outbox rows
// inside its business transactions; this binary CLAIMS + DISPATCHES + MARKS
// (sent / retry / dead) via FOR UPDATE SKIP LOCKED so multiple replicas can run
// safely. SIGINT / SIGTERM cancel the drain ctx for a graceful shutdown.
package main

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"

	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/outbox"
	"github.com/pairly/fit-backend/internal/platform/db"
	"github.com/pairly/fit-backend/internal/platform/logger"
	"github.com/pairly/fit-backend/internal/supabase"
)

func main() {
	if err := godotenv.Load(); err != nil {
		log.Println("no .env file found, reading environment variables directly")
	}

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	slogger := logger.New(cfg.Log.Level, cfg.App.Env)
	slog.SetDefault(slogger)
	slogger = slogger.With("component", "outbox-worker")

	database, err := db.New(cfg.DB.URL, slogger)
	if err != nil {
		slogger.Error("connect to database", "error", err)
		os.Exit(1)
	}

	supaClient := supabase.New(cfg.Supabase.URL, cfg.Supabase.ServiceRoleKey)

	outboxRepo := outbox.NewPGRepository(database)
	registry := outbox.NewRegistry(slogger)
	registry.Register("user.upsert", outbox.NewUserUpsertHandler(supaClient))
	registry.Register("user.delete", outbox.NewUserDeleteHandler(supaClient))
	registry.Register("conversation.create.dm", outbox.NewConversationCreateDMHandler(supaClient))
	registry.Register("conversation.archive", outbox.NewConversationArchiveHandler(supaClient))
	registry.Register("conversation.create.coach_dm", outbox.NewConversationCreateCoachDMHandler(supaClient))

	outboxSvc := outbox.NewService(
		outboxRepo,
		database,
		registry,
		slogger,
		cfg.Outbox.PollInterval,
		cfg.Outbox.BatchSize,
		cfg.Outbox.MaxAttempts,
	)

	// Signal-aware ctx: cancelled on SIGINT/SIGTERM so Run can drain its current
	// batch then exit cleanly.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Tiny /healthz so docker-compose healthchecks can probe the worker.
	// Reports pending + dead counts for at-a-glance ops.
	healthSrv := startHealthServer(outboxRepo, slogger)

	slogger.Info("outbox worker starting",
		"poll_interval", cfg.Outbox.PollInterval,
		"batch_size", cfg.Outbox.BatchSize,
		"max_attempts", cfg.Outbox.MaxAttempts,
	)

	if err := outboxSvc.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		slogger.Error("outbox worker exited with error", "error", err)
		_ = healthSrv.Shutdown(context.Background())
		os.Exit(1)
	}

	slogger.Info("outbox worker shutting down (signal received)")

	// Give the health server 2s to flush in-flight probes.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = healthSrv.Shutdown(shutdownCtx)
}

// startHealthServer spins up a minimal HTTP server on :9090 that responds to
// /healthz with pending+dead row counts. Returned server can be Shutdown by
// the caller on graceful exit.
func startHealthServer(repo *outbox.PGRepository, log *slog.Logger) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		pending, _ := repo.CountByStatus(r.Context(), outbox.StatusPending)
		dead, _ := repo.CountByStatus(r.Context(), outbox.StatusDead)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","pending":` + intToString(pending) + `,"dead":` + intToString(dead) + `}`))
	})

	srv := &http.Server{
		Addr:              ":9090",
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Warn("health server stopped", "error", err)
		}
	}()

	return srv
}

func intToString(n int64) string {
	if n == 0 {
		return "0"
	}
	// strconv.FormatInt would pull in another import; this is tiny.
	neg := n < 0
	if neg {
		n = -n
	}
	buf := [20]byte{}
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
