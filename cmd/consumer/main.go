// Command consumer applies Kafka view events to PostgreSQL (VIEW_PIPELINE=kafka).
package main

import (
	"context"
	"expvar"
	"highload-counters/internal/bootstrap"
	"highload-counters/internal/worker/consumer"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	if err := run(); err != nil {
		slog.Error("consumer failed", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := bootstrap.NewConfig()
	if err != nil {
		return err
	}
	deps, err := bootstrap.NewDeps(cfg)
	if err != nil {
		return err
	}
	defer deps.Close()
	reader := consumer.NewReader(cfg.KafkaBrokers, cfg.KafkaTopic, cfg.KafkaGroup)
	// Closing the reader leaves the group, so partitions move to other replicas.
	defer reader.Close()
	deps.Consumer.Reader = reader
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"status":"ok"}`)) })
	mux.Handle("GET /debug/vars", expvar.Handler())
	go func() { _ = http.ListenAndServe(cfg.HTTPAddr, mux) }()
	slog.Info("starting kafka consumer", "topic", cfg.KafkaTopic, "group", cfg.KafkaGroup)
	return deps.Consumer.Run(ctx)
}
