// @title           Review Service API
// @version         1.0
// @description     API for appraisal data entry and report delivery
// @host            localhost:8084
// @BasePath        /
// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description Type "Bearer" followed by a space and your token

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/MicahParks/keyfunc/v3"
	_ "github.com/appraisal-crm/review-service/api"
	"github.com/appraisal-crm/review-service/config"
	"github.com/appraisal-crm/review-service/internal/dedup"
	"github.com/appraisal-crm/review-service/internal/handler"
	"github.com/appraisal-crm/review-service/internal/kafka"
	"github.com/appraisal-crm/review-service/internal/outbox"
	"github.com/appraisal-crm/review-service/internal/repository"
	"github.com/appraisal-crm/review-service/internal/service"
	"github.com/appraisal-crm/review-service/internal/storage"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

func main() {
	// Structured JSON logs on stdout.
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	cfg := config.Load()

	db, err := pgxpool.New(context.Background(), cfg.DatabaseURL)
	if err != nil {
		slog.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer db.Close()

	if err := db.Ping(context.Background()); err != nil {
		slog.Error("database is not reachable", "error", err)
		os.Exit(1)
	}
	slog.Info("connected to database")

	// JWKS keys for JWT validation are fetched (and refreshed) from Keycloak.
	jwks, err := keyfunc.NewDefault([]string{cfg.JWKSUrl})
	if err != nil {
		slog.Error("failed to initialize JWKS", "error", err)
		os.Exit(1)
	}
	slog.Info("JWKS initialized", "url", cfg.JWKSUrl)

	// Redis backs the consumer's event_id dedup.
	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr, Password: cfg.RedisPassword})
	defer rdb.Close()
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		slog.Error("redis is not reachable", "error", err)
		os.Exit(1)
	}
	slog.Info("connected to redis")

	// Wire the dependency chain: repo + storage → service → router.
	store, err := storage.New(context.Background(), cfg.S3Endpoint, cfg.S3PublicEndpoint, cfg.S3Region, cfg.S3Bucket)
	if err != nil {
		slog.Error("failed to configure object storage", "error", err)
		os.Exit(1)
	}
	repo := repository.NewPostgresRepository(db)
	svc := service.NewAppraisalService(repo, store)
	router := handler.NewRouter(svc, jwks, strings.Split(cfg.AllowedOrigins, ","), cfg.RequestServiceURL)

	addr := fmt.Sprintf(":%s", cfg.ServerPort)
	srv := &http.Server{
		Addr:              addr,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Outbox relay: publishes report.ready events written by the service.
	producer := outbox.NewProducer(strings.Split(cfg.KafkaBrokers, ","))
	defer producer.Close()
	relay := outbox.NewRelay(db, producer, cfg.OutboxPollInterval)
	relayDone := make(chan struct{})
	go func() {
		relay.Run(ctx)
		close(relayDone)
	}()
	slog.Info("outbox relay started", "interval", cfg.OutboxPollInterval)

	// Kafka consumer: turns request.status_changed (appraisal) into appraisals.
	deduper := dedup.New(rdb, cfg.DedupTTL)
	consumer := kafka.NewConsumer(strings.Split(cfg.KafkaBrokers, ","), cfg.KafkaConsumerGroup, cfg.KafkaRequestTopic, deduper, svc)
	consumerDone := make(chan struct{})
	go func() {
		if err := consumer.Run(ctx); err != nil {
			slog.Error("kafka consumer stopped", "error", err)
		}
		close(consumerDone)
	}()
	slog.Info("kafka consumer started", "topic", cfg.KafkaRequestTopic, "group", cfg.KafkaConsumerGroup)

	router.Get("/ready", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		for _, reader := range []*kafka.Consumer{consumer} {
			if reader.Degraded() {
				http.Error(w, "event consumer is retrying", http.StatusServiceUnavailable)
				return
			}
		}
		if db.Ping(ctx) != nil || rdb.Ping(ctx).Err() != nil {
			http.Error(w, "data dependencies unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	errCh := make(chan error, 1)
	go func() {
		slog.Info("starting server", "addr", addr)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		slog.Error("server error", "error", err)
		os.Exit(1)
	case <-ctx.Done():
		slog.Info("shutdown signal received")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			slog.Error("graceful shutdown failed", "error", err)
			os.Exit(1)
		}
		if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server error", "error", err)
			os.Exit(1)
		}
		// ctx is already cancelled, so the background loops are exiting.
		if err := consumer.Close(); err != nil {
			slog.Error("failed to close kafka consumer", "error", err)
		}
		<-consumerDone
		<-relayDone
		slog.Info("outbox relay stopped")
		slog.Info("kafka consumer stopped")
		slog.Info("server stopped")
	}
}
